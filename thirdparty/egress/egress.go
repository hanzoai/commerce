package egress

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/valyala/fasthttp"
	"zap-proto.io/go/transport"
	zaphttp "zap-proto.io/http"
)

const (
	defaultIAMURL   = "https://hanzo.ai"
	defaultAudience = "hanzo-egress"
	tokenMargin     = 60 * time.Second
)

type clientState struct {
	mu       sync.Mutex
	baseURL  *url.URL
	iamURL   string
	appID    string
	appKey   string
	audience string
	enforce  bool
	static   string

	token   string
	expires time.Time
	iamHTTP *http.Client
	now     func() time.Time
}

var defaultState = newStateFromEnv()

func newStateFromEnv() *clientState {
	st := &clientState{
		iamURL:   strings.TrimRight(firstEnv("EGRESS_IAM_URL", "HANZO_IAM_URL", "IAM_ENDPOINT"), "/"),
		appID:    firstEnv("EGRESS_CLIENT_ID", "IAM_CLIENT_ID"),
		appKey:   firstEnv("EGRESS_CLIENT_SECRET", "IAM_CLIENT_SECRET"),
		audience: firstEnv("EGRESS_AUDIENCE", "HANZO_EGRESS_AUDIENCE"),
		enforce:  envBool("HANZO_EGRESS_ENFORCE", "EGRESS_ENFORCE"),
		static:   firstEnv("EGRESS_TOKEN"),
		iamHTTP:  &http.Client{Timeout: 10 * time.Second},
		now:      time.Now,
	}
	if st.iamURL == "" {
		st.iamURL = defaultIAMURL
	}
	if st.audience == "" {
		st.audience = defaultAudience
	}
	if u, err := parseBaseURL(firstEnv("HANZO_EGRESS_URL", "EGRESS_URL")); err == nil {
		st.baseURL = u
	}
	return st
}

// ResetFromEnv reloads the process-wide egress settings from the environment.
// Intended for tests and dynamic re-initialization.
func ResetFromEnv() {
	defaultState = newStateFromEnv()
}

// Enabled reports whether HANZO_EGRESS_URL (or EGRESS_URL) is configured.
func Enabled() bool {
	defaultState.mu.Lock()
	defer defaultState.mu.Unlock()
	return defaultState.baseURL != nil
}

// Enforced reports whether HANZO_EGRESS_ENFORCE (or EGRESS_ENFORCE) is enabled
// alongside a valid HANZO_EGRESS_URL.
func Enforced() bool {
	defaultState.mu.Lock()
	defer defaultState.mu.Unlock()
	return defaultState.baseURL != nil && defaultState.enforce
}

// RouteBaseURL returns <HANZO_EGRESS_URL>/v1/route/<routeID> when hanzo-egress
// is configured, or ("", false) when disabled.
func RouteBaseURL(routeID string) (string, bool) {
	routeID = strings.Trim(strings.TrimSpace(routeID), "/")
	if routeID == "" {
		return "", false
	}
	defaultState.mu.Lock()
	base := defaultState.baseURL
	defaultState.mu.Unlock()
	if base == nil {
		return "", false
	}
	return strings.TrimRight(base.String(), "/") + "/v1/route/" + routeID, true
}

// HTTPClient returns an *http.Client that injects a fresh Hanzo IAM JWT
// (aud=hanzo-egress) onto requests routed to /v1/route/* and dials zap://
// (canonical, default :9999) endpoints strictly over Pure-PQ mTLS 1.3 ZAP.
func HTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: newRoundTripper(http.DefaultTransport),
	}
}

// ServiceToken returns the IAM access tokens of the service account named by
// IAM_CLIENT_ID and IAM_CLIENT_SECRET, issued for audience.
func ServiceToken(audience string) func(context.Context) (string, error) {
	st := newStateFromEnv()
	st.appID, st.appKey = firstEnv("IAM_CLIENT_ID"), firstEnv("IAM_CLIENT_SECRET")
	st.audience, st.static = audience, ""
	return st.bearer
}

func (c *clientState) bearer(ctx context.Context) (string, error) {
	c.mu.Lock()
	if c.token != "" && c.now().Add(tokenMargin).Before(c.expires) {
		tok := c.token
		c.mu.Unlock()
		return tok, nil
	}
	iamURL, appID, appKey, aud, staticTok, hc := c.iamURL, c.appID, c.appKey, c.audience, c.static, c.iamHTTP
	c.mu.Unlock()

	if appID == "" || appKey == "" {
		if staticTok != "" {
			return staticTok, nil
		}
		return "", fmt.Errorf("egress: IAM credentials not configured")
	}

	form := url.Values{
		"grant_type": {"client_credentials"},
		"resource":   {aud},
	}
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, iamURL+"/v1/iam/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(appID, appKey)

	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("egress: iam token %s", resp.Status)
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.AccessToken == "" {
		return "", fmt.Errorf("egress: iam token response missing access_token")
	}
	ttl := time.Duration(out.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}

	c.mu.Lock()
	c.token = out.AccessToken
	c.expires = c.now().Add(ttl)
	c.mu.Unlock()
	return out.AccessToken, nil
}

type roundTripper struct {
	base    http.RoundTripper
	once    sync.Once
	pq      http.RoundTripper
	zapOnce sync.Once
	zap     *purePQZAPTransport
}

func newRoundTripper(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &roundTripper{base: base}
}

func (e *roundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, fmt.Errorf("egress: nil request or URL")
	}
	clone := req.Clone(req.Context())
	if strings.Contains(clone.URL.Path, "/v1/route/") {
		tok, err := defaultState.bearer(clone.Context())
		if err != nil {
			return nil, err
		}
		clone.Header.Set("Authorization", "Bearer "+tok)
	}
	if isZAPScheme(clone.URL.Scheme) {
		e.zapOnce.Do(func() {
			e.zap = &purePQZAPTransport{pools: make(map[string]*zaphttp.Transport)}
		})
		return e.zap.RoundTrip(clone)
	}
	if strings.EqualFold(clone.URL.Scheme, "https") {
		e.once.Do(func() {
			if tlsCfg, err := httpTLSConfig(); err == nil && tlsCfg != nil {
				if bt, ok := e.base.(*http.Transport); ok {
					tr := bt.Clone()
					tr.TLSClientConfig = tlsCfg
					e.pq = tr
				} else {
					tr := http.DefaultTransport.(*http.Transport).Clone()
					tr.TLSClientConfig = tlsCfg
					e.pq = tr
				}
			}
		})
		if e.pq != nil {
			return e.pq.RoundTrip(clone)
		}
	}
	return e.base.RoundTrip(clone)
}

func httpTLSConfig() (*tls.Config, error) {
	caFile := firstEnv("EGRESS_TLS_CA", "HANZO_ZAP_TLS_CA")
	certFile := firstEnv("EGRESS_TLS_CERT", "HANZO_ZAP_TLS_CERT")
	keyFile := firstEnv("EGRESS_TLS_KEY", "HANZO_ZAP_TLS_KEY")
	if caFile == "" && certFile == "" && keyFile == "" {
		return nil, nil
	}
	if (certFile == "") != (keyFile == "") {
		return nil, fmt.Errorf("egress: EGRESS_TLS_CERT and EGRESS_TLS_KEY must both be set")
	}
	cfg := &tls.Config{
		MinVersion:       tls.VersionTLS13,
		MaxVersion:       tls.VersionTLS13,
		CurvePreferences: []tls.CurveID{tls.MLKEM1024, tls.X25519MLKEM768},
	}
	if caFile != "" {
		pemBytes, err := os.ReadFile(caFile)
		if err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pemBytes) {
			return nil, fmt.Errorf("egress: parse CA %q: no certificates found", caFile)
		}
		cfg.RootCAs = pool
	}
	if certFile != "" {
		pair, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			return nil, err
		}
		cfg.Certificates = []tls.Certificate{pair}
	}
	return cfg, nil
}

type purePQZAPTransport struct {
	mu    sync.Mutex
	pools map[string]*zaphttp.Transport
}

func (z *purePQZAPTransport) poolFor(addr string) *zaphttp.Transport {
	z.mu.Lock()
	defer z.mu.Unlock()
	if tr, ok := z.pools[addr]; ok {
		return tr
	}
	tr := zaphttp.Dial("tcp", addr)
	tr.SetReadTimeout(0)
	tr.SetDialContext(z.dialPurePQZAP)
	z.pools[addr] = tr
	return tr
}

func (z *purePQZAPTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	addr := req.URL.Host
	if addr == "" {
		return nil, fmt.Errorf("egress zap transport: empty host in %q", req.URL.String())
	}

	freq := fasthttp.AcquireRequest()
	defer fasthttp.ReleaseRequest(freq)

	method := req.Method
	if method == "" {
		method = http.MethodGet
	}
	freq.Header.SetMethod(method)
	freq.SetRequestURI(req.URL.RequestURI())
	host := req.Host
	if host == "" {
		host = addr
	}
	freq.Header.SetHost(host)

	for k, vals := range req.Header {
		for i, v := range vals {
			if i == 0 {
				freq.Header.Set(k, v)
			} else {
				freq.Header.Add(k, v)
			}
		}
	}

	if req.Body != nil {
		body, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("egress zap transport: read request body: %w", err)
		}
		freq.SetBodyRaw(body)
	}

	fresp := fasthttp.AcquireResponse()
	if err := z.poolFor(addr).DoContext(req.Context(), freq, fresp); err != nil {
		fasthttp.ReleaseResponse(fresp)
		return nil, err
	}

	hdr := make(http.Header)
	fresp.Header.VisitAll(func(k, v []byte) {
		hdr.Add(string(k), string(v))
	})
	status := fresp.StatusCode()
	body := append([]byte(nil), fresp.Body()...)
	fasthttp.ReleaseResponse(fresp)

	return &http.Response{
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		StatusCode:    status,
		Proto:         "ZAP/1.0",
		ProtoMajor:    1,
		ProtoMinor:    0,
		Header:        hdr,
		ContentLength: int64(len(body)),
		Body:          io.NopCloser(bytes.NewReader(body)),
		Request:       req,
	}, nil
}

func (z *purePQZAPTransport) dialPurePQZAP(ctx context.Context, network, addr string) (net.Conn, error) {
	certFile := pqTLSFile("tls.crt", "EGRESS_TLS_CERT", "HANZO_ZAP_TLS_CERT")
	keyFile := pqTLSFile("tls.key", "EGRESS_TLS_KEY", "HANZO_ZAP_TLS_KEY")
	caFile := pqTLSFile("ca.crt", "EGRESS_TLS_CA", "HANZO_ZAP_TLS_CA")
	if certFile == "" || keyFile == "" || caFile == "" {
		return nil, fmt.Errorf("egress zap transport: Pure-PQ mTLS requires EGRESS_TLS/HANZO_ZAP_TLS cert, key, and CA")
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("egress zap transport: load client keypair: %w", err)
	}
	caPEM, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("egress zap transport: read CA %q: %w", caFile, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("egress zap transport: parse CA %q: no certificates found", caFile)
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	tlsCfg := transport.PurePQTLSConfig(&tls.Config{
		Certificates: []tls.Certificate{cert},
		RootCAs:      pool,
		ServerName:   host,
	})
	dialer := &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second},
		Config:    tlsCfg,
	}
	conn, err := dialer.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	tc, ok := conn.(*tls.Conn)
	if !ok {
		_ = conn.Close()
		return nil, fmt.Errorf("egress zap transport: expected *tls.Conn")
	}
	cs := tc.ConnectionState()
	if err := transport.VerifyPurePQTLSState(&cs); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("egress zap transport: pure-pq verification failed: %w", err)
	}
	return tc, nil
}

func parseBaseURL(raw string) (*url.URL, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, fmt.Errorf("egress: empty URL")
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("egress: invalid URL %q", raw)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "http" && u.Scheme != "https" && !isZAPScheme(u.Scheme) {
		return nil, fmt.Errorf("egress: unsupported scheme %q", u.Scheme)
	}
	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/v1/relay")
	u.RawQuery = ""
	u.Fragment = ""
	return u, nil
}

func isZAPScheme(scheme string) bool {
	switch strings.ToLower(strings.TrimSpace(scheme)) {
	case "zap", "zaps", "zap+pq":
		return true
	default:
		return false
	}
}

func firstEnv(names ...string) string {
	for _, n := range names {
		if v := strings.TrimSpace(os.Getenv(n)); v != "" {
			return v
		}
	}
	return ""
}

func envBool(names ...string) bool {
	v := strings.ToLower(firstEnv(names...))
	return v == "1" || v == "true" || v == "yes"
}

func pqTLSFile(fileName string, envNames ...string) string {
	if v := firstEnv(envNames...); v != "" {
		return v
	}
	if dir := strings.TrimSpace(os.Getenv("HANZO_PQ_TLS_DIR")); dir != "" {
		return filepath.Join(dir, fileName)
	}
	return ""
}
