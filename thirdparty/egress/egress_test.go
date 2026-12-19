package egress

import (
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/valyala/fasthttp"
	"zap-proto.io/go/transport"
	zaphttp "zap-proto.io/http"
)

func TestEgressRouteBaseURLAndIAMJWT(t *testing.T) {
	t.Cleanup(func() { ResetFromEnv() })

	// Disabled when HANZO_EGRESS_URL is unset.
	t.Setenv("HANZO_EGRESS_URL", "")
	t.Setenv("EGRESS_URL", "")
	t.Setenv("HANZO_EGRESS_ENFORCE", "")
	ResetFromEnv()
	if Enabled() || Enforced() {
		t.Fatal("expected egress disabled when HANZO_EGRESS_URL is unset")
	}

	var iamCalls atomic.Int32
	iamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		iamCalls.Add(1)
		user, pass, ok := r.BasicAuth()
		if !ok || user != "hanzo-cloud" || pass != "secret-1" {
			t.Errorf("iam basic auth = (%q, %q, %v)", user, pass, ok)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "jwt-square-1", "expires_in": 300})
	}))
	defer iamSrv.Close()

	var gotPath, gotAuth, gotVer string
	egressSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotVer = r.Header.Get("Square-Version")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer egressSrv.Close()

	t.Setenv("HANZO_EGRESS_URL", egressSrv.URL)
	t.Setenv("HANZO_EGRESS_ENFORCE", "true")
	t.Setenv("EGRESS_IAM_URL", iamSrv.URL)
	t.Setenv("EGRESS_CLIENT_ID", "hanzo-cloud")
	t.Setenv("EGRESS_CLIENT_SECRET", "secret-1")
	t.Setenv("EGRESS_AUDIENCE", "hanzo-egress")
	ResetFromEnv()

	if !Enabled() || !Enforced() {
		t.Fatal("expected Enabled() && Enforced() = true")
	}
	base, ok := RouteBaseURL("square")
	if !ok || base != egressSrv.URL+"/v1/route/square" {
		t.Fatalf("RouteBaseURL(square) = (%q, %v)", base, ok)
	}

	req, _ := http.NewRequest(http.MethodGet, base+"/v2/locations", nil)
	req.Header.Set("Authorization", "Bearer placeholder-must-be-replaced")
	req.Header.Set("Square-Version", "2024-10-17")

	resp, err := HTTPClient(5 * time.Second).Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if gotPath != "/v1/route/square/v2/locations" {
		t.Fatalf("path = %q, want /v1/route/square/v2/locations", gotPath)
	}
	if gotAuth != "Bearer jwt-square-1" {
		t.Fatalf("Authorization = %q, want Bearer jwt-square-1", gotAuth)
	}
	if gotVer != "2024-10-17" {
		t.Fatalf("Square-Version = %q, want 2024-10-17", gotVer)
	}
	if iamCalls.Load() != 1 {
		t.Fatalf("iamCalls = %d, want 1", iamCalls.Load())
	}
}

func TestEgressPurePQZAPTransport(t *testing.T) {
	t.Cleanup(func() { ResetFromEnv() })

	caKey, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "commerce-pq-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, caKey.Public(), caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})

	mkLeaf := func(cn string, eku x509.ExtKeyUsage) ([]byte, []byte, tls.Certificate) {
		k, err := mldsa.GenerateKey(mldsa.MLDSA65())
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(2),
			Subject:      pkix.Name{CommonName: cn},
			DNSNames:     []string{"localhost"},
			IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{eku},
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, k.Public(), caKey)
		if err != nil {
			t.Fatal(err)
		}
		keyBytes, err := x509.MarshalPKCS8PrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		cPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		kPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyBytes})
		pair, err := tls.X509KeyPair(cPEM, kPEM)
		if err != nil {
			t.Fatal(err)
		}
		return cPEM, kPEM, pair
	}

	_, _, srvPair := mkLeaf("egress-srv", x509.ExtKeyUsageServerAuth)
	cliCert, cliKey, _ := mkLeaf("commerce-cli", x509.ExtKeyUsageClientAuth)

	dir := t.TempDir()
	caPath := filepath.Join(dir, "ca.crt")
	certPath := filepath.Join(dir, "tls.crt")
	keyPath := filepath.Join(dir, "tls.key")
	_ = os.WriteFile(caPath, caPEM, 0o600)
	_ = os.WriteFile(certPath, cliCert, 0o600)
	_ = os.WriteFile(keyPath, cliKey, 0o600)

	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	srvTLS := transport.PurePQTLSConfig(&tls.Config{
		Certificates: []tls.Certificate{srvPair},
		ClientCAs:    pool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	})

	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pqLn := tls.NewListener(rawLn, srvTLS)
	var gotPath, gotAuth string
	zapSrv := &zaphttp.Server{
		Handler: func(ctx *fasthttp.RequestCtx) {
			gotPath = string(ctx.Path())
			gotAuth = string(ctx.Request.Header.Peek("Authorization"))
			ctx.SetContentType("application/json")
			ctx.SetStatusCode(http.StatusOK)
			_, _ = ctx.WriteString(`{"location":{"id":"L1","country":"US","currency":"USD","status":"ACTIVE","capabilities":["CREDIT_CARD_PROCESSING"]}}`)
		},
	}
	go func() { _ = zapSrv.Serve(pqLn) }()
	defer func() {
		_ = zapSrv.Close()
		_ = pqLn.Close()
	}()

	t.Setenv("HANZO_EGRESS_URL", "zap+pq://"+rawLn.Addr().String())
	t.Setenv("HANZO_EGRESS_ENFORCE", "true")
	t.Setenv("EGRESS_TOKEN", "pq-jwt-square")
	t.Setenv("EGRESS_CLIENT_ID", "")
	t.Setenv("EGRESS_CLIENT_SECRET", "")
	t.Setenv("IAM_CLIENT_ID", "")
	t.Setenv("IAM_CLIENT_SECRET", "")
	t.Setenv("HANZO_ZAP_TLS_CERT", certPath)
	t.Setenv("HANZO_ZAP_TLS_KEY", keyPath)
	t.Setenv("HANZO_ZAP_TLS_CA", caPath)
	ResetFromEnv()

	base, ok := RouteBaseURL("square")
	if !ok {
		t.Fatal("RouteBaseURL(square) failed")
	}
	req, _ := http.NewRequest(http.MethodGet, base+"/v2/locations/L1", nil)
	resp, err := HTTPClient(5 * time.Second).Do(req)
	if err != nil {
		t.Fatalf("ZAP request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if gotPath != "/v1/route/square/v2/locations/L1" {
		t.Fatalf("ZAP path = %q", gotPath)
	}
	if gotAuth != "Bearer pq-jwt-square" {
		t.Fatalf("ZAP auth = %q", gotAuth)
	}
}
