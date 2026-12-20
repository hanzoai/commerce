// Package auth provides authentication utilities including IAM OAuth2/OIDC integration.
package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt"
	"hanzo.ai/authz"
	"hanzo.ai/authz/edge"
)

// Standard OAuth2/OIDC errors
var (
	ErrInvalidToken     = errors.New("iam: invalid token")
	ErrTokenExpired     = errors.New("iam: token expired")
	ErrTokenNotYetValid = errors.New("iam: token not yet valid")
	ErrInvalidIssuer    = errors.New("iam: invalid issuer")
	ErrInvalidAudience  = errors.New("iam: invalid audience")
	ErrMissingPublicKey = errors.New("iam: missing public key")
	ErrTokenExchange    = errors.New("iam: token exchange failed")
	ErrUserInfoFetch    = errors.New("iam: failed to fetch user info")
	ErrOIDCDiscovery    = errors.New("iam: OIDC discovery failed")
	ErrInvalidConfig    = errors.New("iam: invalid configuration")
	// ErrRunnerToken is the refusal of a token IAM signed for an organization's CI
	// runner: the Factory's credential, and no session on this API.
	ErrRunnerToken = errors.New("iam: a runner token is not a session")
)

// IAMConfig holds the OAuth2/OIDC configuration for Hanzo IAM (hanzo.ai).
type IAMConfig struct {
	// Issuer is the IAM server URL (e.g., "https://hanzo.ai")
	Issuer string

	// ClientID is the OAuth2 client identifier
	ClientID string

	// ClientSecret is the OAuth2 client secret
	ClientSecret string

	// AcceptedAudiences is a list of additional client IDs to accept when
	// acting as a resource server. Tokens issued for any of these audiences
	// (or for ClientID) will be accepted.
	AcceptedAudiences []string

	// AcceptedIssuers is a list of additional issuer URLs to accept.
	// Useful when the IAM server is reachable under multiple domains
	// (e.g., "https://hanzo.ai", "https://iam.hanzo.ai", and legacy "https://hanzo.id").
	AcceptedIssuers []string

	// JwksURI overrides the JWKS endpoint URL.
	// When set, skips OIDC discovery and fetches JWKS directly from this URL.
	// Useful when the IAM discovery doc returns an HTTPS URL but the internal
	// service is only reachable via HTTP.
	JwksURI string

	// RedirectURL is the callback URL for authorization code flow
	RedirectURL string

	// Scopes to request during authorization (defaults to "openid profile email")
	Scopes []string

	// HTTPClient allows custom HTTP client (for timeouts, proxies, etc.)
	HTTPClient *http.Client
}

// DefaultScopes returns the default OIDC scopes
func DefaultScopes() []string {
	return []string{"openid", "profile", "email"}
}

// IAMClient is an OAuth2/OIDC client for Hanzo IAM.
type IAMClient struct {
	config    *IAMConfig
	discovery *OIDCDiscovery
	keys      *edge.Keys
	mu        sync.RWMutex
}

// OIDCDiscovery holds the OIDC well-known configuration.
type OIDCDiscovery struct {
	Issuer                 string   `json:"issuer"`
	AuthorizationEndpoint  string   `json:"authorization_endpoint"`
	TokenEndpoint          string   `json:"token_endpoint"`
	UserinfoEndpoint       string   `json:"userinfo_endpoint"`
	JwksURI                string   `json:"jwks_uri"`
	IntrospectionEndpoint  string   `json:"introspection_endpoint"`
	RevocationEndpoint     string   `json:"revocation_endpoint"`
	ScopesSupported        []string `json:"scopes_supported"`
	ResponseTypesSupported []string `json:"response_types_supported"`
	GrantTypesSupported    []string `json:"grant_types_supported"`
}

// TokenResponse represents the OAuth2 token response.
type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token,omitempty"`
	IDToken      string `json:"id_token,omitempty"`
	Scope        string `json:"scope,omitempty"`
}

// TokenError represents an OAuth2 error response.
type TokenError struct {
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description,omitempty"`
}

// IAMUserInfo represents the OIDC userinfo response from Hanzo IAM.
type IAMUserInfo struct {
	Sub           string    `json:"sub"`
	Iss           string    `json:"iss,omitempty"`
	Aud           string    `json:"aud,omitempty"`
	Name          string    `json:"preferred_username,omitempty"`
	DisplayName   string    `json:"name,omitempty"`
	Email         string    `json:"email,omitempty"`
	EmailVerified bool      `json:"email_verified,omitempty"`
	Picture       string    `json:"picture,omitempty"`
	Address       string    `json:"address,omitempty"`
	Phone         string    `json:"phone,omitempty"`
	RealName      string    `json:"real_name,omitempty"`
	IsVerified    bool      `json:"is_verified,omitempty"`
	Groups        []string  `json:"groups,omitempty"`
	Roles         FlexRoles `json:"roles,omitempty"`
	Permissions   []string  `json:"permissions,omitempty"`
}

// FlexAudience handles JWT "aud" which can be either a string or array of strings.
type FlexAudience string

func (a *FlexAudience) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		*a = FlexAudience(s)
		return nil
	}
	var arr []string
	if err := json.Unmarshal(data, &arr); err != nil {
		return err
	}
	if len(arr) > 0 {
		*a = FlexAudience(arr[0])
	}
	return nil
}

// FlexRoles handles JWT "roles" which can be either an array of strings
// (e.g. ["admin"]) or an array of role objects (e.g. [{"name":"admin",...}]).
// When role objects are encountered, only the "name" field is kept.
type FlexRoles []string

func (r *FlexRoles) UnmarshalJSON(data []byte) error {
	// Try []string first
	var arr []string
	if err := json.Unmarshal(data, &arr); err == nil {
		*r = arr
		return nil
	}
	// Try []object with "name" field
	var objs []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(data, &objs); err != nil {
		// If neither works, ignore roles silently
		*r = nil
		return nil
	}
	names := make([]string, 0, len(objs))
	for _, o := range objs {
		if o.Name != "" {
			names = append(names, o.Name)
		}
	}
	*r = names
	return nil
}

// IAMClaims represents the JWT claims from Hanzo IAM tokens.
type IAMClaims struct {
	jwt.StandardClaims

	// Override Audience to handle both string and array formats from IAM.
	Audience FlexAudience `json:"aud,omitempty"`

	// User identification
	Owner       string `json:"owner,omitempty"`
	Name        string `json:"name,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
	Avatar      string `json:"avatar,omitempty"`
	Email       string `json:"email,omitempty"`
	Phone       string `json:"phone,omitempty"`

	// Token metadata
	TokenType string `json:"tokenType,omitempty"`
	Nonce     string `json:"nonce,omitempty"`
	Scope     string `json:"scope,omitempty"`
	Azp       string `json:"azp,omitempty"` // Authorized party

	// Authorization
	//
	// IsAdmin is the ORG-level admin bit: an admin of the org the request acts in.
	// It is never platform authority.
	IsAdmin bool `json:"isAdmin,omitempty"`
	// Orgs is the signed membership set, home org first, and Type the subject's
	// class ("application" for a client_credentials program). They are what the
	// one SuperAdmin predicate, authz.Claims.Sudo, is asked of — see Authz.
	Orgs []authz.Membership `json:"orgs,omitempty"`
	Type string             `json:"type,omitempty"`
	// Runner is IAM's signed marker on the token it mints for an organization's CI
	// runner. Such a token names its org with the role admin, the shape of a person
	// who administers it, and the marker is what tells them apart: ValidateToken
	// refuses it, and Authz carries it so that no reader of OrgAdmin takes the
	// runner for the org's administrator.
	Runner *authz.RunnerMark `json:"hanzo_runner,omitempty"`
	// Sudo is the identity edge's SuperAdmin verdict: authz.Claims.Sudo, a PERSON
	// whose own org is the reserved "admin" org, compared verbatim. The edge decides
	// it — cloud's SanitizeIdentity or authz/edge in front of commerce, EdgeAuth at a
	// standalone one — and writes it as X-User-IsAdmin, which every edge strips from
	// client input. NOT a JWT claim, and never decoded from one.
	Sudo        bool      `json:"-"`
	Groups      []string  `json:"groups,omitempty"`
	Roles       FlexRoles `json:"roles,omitempty"`
	Permissions []string  `json:"permissions,omitempty"`

	// User properties (arbitrary key-value pairs from IAM).
	// The "tier" property is used for tiered billing (free/starter/pro/enterprise).
	Properties map[string]string `json:"properties,omitempty"`
}

// Authz is these verified claims as the shape the one SuperAdmin predicate reads.
// The standalone edge (middleware.EdgeAuth) asks it after verifying the token, and
// nothing else does: behind cloud or a gateway the verdict arrives decided.
func (c *IAMClaims) Authz() *authz.Claims {
	if c == nil {
		return nil
	}
	return &authz.Claims{Owner: c.Owner, Orgs: c.Orgs, Type: c.Type, Runner: c.Runner}
}

// IsSuperAdmin reports whether these claims belong to a Hanzo PLATFORM SuperAdmin —
// the ONLY predicate safe to gate cross-org and money-minting actions on. It is the
// edge's verdict (Sudo) and nothing else: no org comparison happens here, so no
// spelling of an org, no `owner` claim (the minting application's org), no machine
// and no org-level admin role can satisfy it. nil-safe.
func (c *IAMClaims) IsSuperAdmin() bool {
	return c != nil && c.Sudo
}

// Tier returns the user's billing tier from the "tier" property.
// Returns an empty string if not set; callers should default to "free".
func (c *IAMClaims) Tier() string {
	if c.Properties == nil {
		return ""
	}
	return c.Properties["tier"]
}

// Valid implements jwt.Claims interface.
func (c *IAMClaims) Valid() error {
	now := time.Now().Unix()

	// Check expiration
	if c.ExpiresAt > 0 && now > c.ExpiresAt {
		return ErrTokenExpired
	}

	// Check not before
	if c.NotBefore > 0 && now < c.NotBefore {
		return ErrTokenNotYetValid
	}

	return nil
}

// NewIAMClient creates a new IAM client with the given configuration.
func NewIAMClient(config *IAMConfig) (*IAMClient, error) {
	if config == nil {
		return nil, ErrInvalidConfig
	}

	if config.Issuer == "" {
		return nil, fmt.Errorf("%w: issuer is required", ErrInvalidConfig)
	}

	if config.ClientID == "" {
		return nil, fmt.Errorf("%w: client_id is required", ErrInvalidConfig)
	}

	// Set defaults
	if len(config.Scopes) == 0 {
		config.Scopes = DefaultScopes()
	}

	if config.HTTPClient == nil {
		config.HTTPClient = &http.Client{
			Timeout: 30 * time.Second,
		}
	}

	// Normalize issuer URL (remove trailing slash)
	config.Issuer = strings.TrimRight(config.Issuer, "/")

	return &IAMClient{
		config: config,
	}, nil
}

// GetAuthorizationURL generates the OAuth2 authorization URL for login.
func (c *IAMClient) GetAuthorizationURL(state string, nonce string) (string, error) {
	discovery, err := c.getDiscovery(context.Background())
	if err != nil {
		// Fallback to constructed URL if discovery fails
		authURL := c.config.Issuer + "/v1/iam/oauth/authorize"
		return c.buildAuthURL(authURL, state, nonce), nil
	}

	return c.buildAuthURL(discovery.AuthorizationEndpoint, state, nonce), nil
}

// buildAuthURL constructs the authorization URL with parameters.
func (c *IAMClient) buildAuthURL(authEndpoint, state, nonce string) string {
	params := url.Values{
		"client_id":     {c.config.ClientID},
		"redirect_uri":  {c.config.RedirectURL},
		"response_type": {"code"},
		"scope":         {strings.Join(c.config.Scopes, " ")},
	}

	if state != "" {
		params.Set("state", state)
	}

	if nonce != "" {
		params.Set("nonce", nonce)
	}

	return authEndpoint + "?" + params.Encode()
}

// ExchangeCode exchanges an authorization code for tokens.
func (c *IAMClient) ExchangeCode(ctx context.Context, code string) (*TokenResponse, error) {
	tokenURL := c.config.Issuer + "/v1/iam/oauth/access_token"

	// Try to use discovered endpoint
	discovery, err := c.getDiscovery(ctx)
	if err == nil && discovery.TokenEndpoint != "" {
		tokenURL = discovery.TokenEndpoint
	}

	data := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {c.config.ClientID},
		"client_secret": {c.config.ClientSecret},
		"code":          {code},
		"redirect_uri":  {c.config.RedirectURL},
	}

	req, err := http.NewRequestWithContext(ctx, "POST", tokenURL, strings.NewReader(data.Encode()))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTokenExchange, err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := c.config.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTokenExchange, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("%w: failed to read response: %v", ErrTokenExchange, err)
	}

	if resp.StatusCode != http.StatusOK {
		var tokenErr TokenError
		if json.Unmarshal(body, &tokenErr) == nil && tokenErr.Error != "" {
			return nil, fmt.Errorf("%w: %s - %s", ErrTokenExchange, tokenErr.Error, tokenErr.ErrorDescription)
		}
		return nil, fmt.Errorf("%w: status %d", ErrTokenExchange, resp.StatusCode)
	}

	var tokenResp TokenResponse
	if err := json.Unmarshal(body, &tokenResp); err != nil {
		return nil, fmt.Errorf("%w: invalid response format: %v", ErrTokenExchange, err)
	}

	// Handle IAM's alternative response format
	if tokenResp.ExpiresIn <= 0 {
		// IAM returns error in access_token field when expires_in is 0 or negative
		return nil, fmt.Errorf("%w: %s", ErrTokenExchange, tokenResp.AccessToken)
	}

	return &tokenResp, nil
}

// RefreshToken exchanges a refresh token for new tokens.
func (c *IAMClient) RefreshToken(ctx context.Context, refreshToken string) (*TokenResponse, error) {
	tokenURL := c.config.Issuer + "/v1/iam/oauth/access_token"

	data := url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {c.config.ClientID},
		"client_secret": {c.config.ClientSecret},
		"refresh_token": {refreshToken},
	}

	req, err := http.NewRequestWithContext(ctx, "POST", tokenURL, strings.NewReader(data.Encode()))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTokenExchange, err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := c.config.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTokenExchange, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("%w: failed to read response: %v", ErrTokenExchange, err)
	}

	if resp.StatusCode != http.StatusOK {
		var tokenErr TokenError
		if json.Unmarshal(body, &tokenErr) == nil && tokenErr.Error != "" {
			return nil, fmt.Errorf("%w: %s - %s", ErrTokenExchange, tokenErr.Error, tokenErr.ErrorDescription)
		}
		return nil, fmt.Errorf("%w: status %d", ErrTokenExchange, resp.StatusCode)
	}

	var tokenResp TokenResponse
	if err := json.Unmarshal(body, &tokenResp); err != nil {
		return nil, fmt.Errorf("%w: invalid response format: %v", ErrTokenExchange, err)
	}

	return &tokenResp, nil
}

// ValidateToken validates a JWT access token and returns the claims.
func (c *IAMClient) ValidateToken(ctx context.Context, tokenString string) (*IAMClaims, error) {
	// Parse without verification first to extract claims and key ID
	token, _, err := new(jwt.Parser).ParseUnverified(tokenString, &IAMClaims{})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}

	claims, ok := token.Claims.(*IAMClaims)
	if !ok {
		return nil, ErrInvalidToken
	}

	// The issuer is the configured one or one of AcceptedIssuers, compared exactly.
	// A token that names no issuer is refused: an absent claim is not a match.
	issuers := c.issuers()
	if !slices.Contains(issuers, claims.Issuer) {
		return nil, fmt.Errorf("%w: expected %s, got %q", ErrInvalidIssuer, c.config.Issuer, claims.Issuer)
	}

	// Validate audience (client ID).
	// Accept tokens issued for ClientID or any of the AcceptedAudiences.
	// This allows Commerce to act as a resource server accepting tokens
	// from multiple IAM client apps (e.g., billing portal, playground).
	aud := string(claims.Audience)
	validAudience := false
	if aud == c.config.ClientID {
		validAudience = true
	}
	if !validAudience && claims.Azp == c.config.ClientID {
		validAudience = true
	}
	if !validAudience {
		for _, accepted := range c.config.AcceptedAudiences {
			if aud == accepted || claims.Azp == accepted {
				validAudience = true
				break
			}
		}
	}
	if !validAudience && aud != "" {
		return nil, fmt.Errorf("%w: token not issued for this client", ErrInvalidAudience)
	}

	// Verify the token against the keys IAM publishes. REQUIRED — fail closed.
	// Commerce serves a directly-exposed edge, not one behind hanzoai/gateway, so
	// it is the boundary: a token whose signature cannot be verified is rejected.
	// The keys are authz's cache (edge.Keys): a kid it does not hold asks IAM
	// again, at most once per ten seconds, and a set older than the bound is not
	// served, so a key IAM removed stops verifying. The key the token names, the
	// signature and the issuer are authz.Verify's.
	//
	// The algorithm is chosen here before any key is looked up: ML-DSA-65 in either
	// spelling, and RS256, the one classical algorithm a live person's token still
	// carries. A token never picks HS256 or none, and no other RS or ES algorithm
	// is admitted, so a token never picks how it is verified.
	var opts []authz.VerifyOption
	switch alg, _ := token.Header["alg"].(string); alg {
	case authz.AlgMLDSA65, retiredAlg:
	case jwt.SigningMethodRS256.Alg():
		opts = append(opts, authz.WithLegacyClassicalCrypto())
	default:
		return nil, fmt.Errorf("%w: unsupported signing method %q", ErrInvalidToken, alg)
	}
	if _, err := authz.Verify(tokenString, c.signingKeys(ctx).Resolve, issuers, opts...); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidToken, err)
	}

	// Validate time claims
	if err := claims.Valid(); err != nil {
		return nil, err
	}

	// The runner's token is refused as an invalid one is, so no reader below it
	// ever sees one.
	if claims.Runner != nil {
		return nil, ErrRunnerToken
	}

	return claims, nil
}

// GetUserInfo fetches user information using an access token.
func (c *IAMClient) GetUserInfo(ctx context.Context, accessToken string) (*IAMUserInfo, error) {
	userinfoURL := c.config.Issuer + "/v1/iam/userinfo"

	// Try to use discovered endpoint
	discovery, err := c.getDiscovery(ctx)
	if err == nil && discovery.UserinfoEndpoint != "" {
		userinfoURL = discovery.UserinfoEndpoint
	}

	req, err := http.NewRequestWithContext(ctx, "GET", userinfoURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUserInfoFetch, err)
	}

	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")

	resp, err := c.config.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUserInfoFetch, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("%w: failed to read response: %v", ErrUserInfoFetch, err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: status %d - %s", ErrUserInfoFetch, resp.StatusCode, string(body))
	}

	var userInfo IAMUserInfo
	if err := json.Unmarshal(body, &userInfo); err != nil {
		return nil, fmt.Errorf("%w: invalid response format: %v", ErrUserInfoFetch, err)
	}

	return &userInfo, nil
}

// IntrospectToken introspects a token to check its validity.
func (c *IAMClient) IntrospectToken(ctx context.Context, token string, tokenTypeHint string) (*IntrospectionResponse, error) {
	introspectURL := c.config.Issuer + "/v1/iam/oauth/introspect"

	// Try to use discovered endpoint
	discovery, err := c.getDiscovery(ctx)
	if err == nil && discovery.IntrospectionEndpoint != "" {
		introspectURL = discovery.IntrospectionEndpoint
	}

	data := url.Values{
		"token": {token},
	}
	if tokenTypeHint != "" {
		data.Set("token_type_hint", tokenTypeHint)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", introspectURL, strings.NewReader(data.Encode()))
	if err != nil {
		return nil, err
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.SetBasicAuth(c.config.ClientID, c.config.ClientSecret)

	resp, err := c.config.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	var introspectionResp IntrospectionResponse
	if err := json.Unmarshal(body, &introspectionResp); err != nil {
		return nil, err
	}

	return &introspectionResp, nil
}

// IntrospectionResponse represents the token introspection response.
type IntrospectionResponse struct {
	Active    bool   `json:"active"`
	Scope     string `json:"scope,omitempty"`
	ClientID  string `json:"client_id,omitempty"`
	Username  string `json:"username,omitempty"`
	TokenType string `json:"token_type,omitempty"`
	Exp       int64  `json:"exp,omitempty"`
	Iat       int64  `json:"iat,omitempty"`
	Nbf       int64  `json:"nbf,omitempty"`
	Sub       string `json:"sub,omitempty"`
	Aud       string `json:"aud,omitempty"`
	Iss       string `json:"iss,omitempty"`
	Jti       string `json:"jti,omitempty"`
}

// RevokeToken revokes an access or refresh token.
func (c *IAMClient) RevokeToken(ctx context.Context, token string, tokenTypeHint string) error {
	revokeURL := c.config.Issuer + "/v1/iam/login/oauth/revoke"

	// Try to use discovered endpoint
	discovery, err := c.getDiscovery(ctx)
	if err == nil && discovery.RevocationEndpoint != "" {
		revokeURL = discovery.RevocationEndpoint
	}

	data := url.Values{
		"token":         {token},
		"client_id":     {c.config.ClientID},
		"client_secret": {c.config.ClientSecret},
	}
	if tokenTypeHint != "" {
		data.Set("token_type_hint", tokenTypeHint)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", revokeURL, strings.NewReader(data.Encode()))
	if err != nil {
		return err
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.config.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	// RFC 7009: 200 OK is success, even for invalid tokens
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("revocation failed: status %d - %s", resp.StatusCode, string(body))
	}

	return nil
}

// getDiscovery fetches the OIDC discovery document.
func (c *IAMClient) getDiscovery(ctx context.Context) (*OIDCDiscovery, error) {
	c.mu.RLock()
	if c.discovery != nil {
		c.mu.RUnlock()
		return c.discovery, nil
	}
	c.mu.RUnlock()

	c.mu.Lock()
	defer c.mu.Unlock()

	// Double-check after acquiring write lock
	if c.discovery != nil {
		return c.discovery, nil
	}

	discoveryURL := c.config.Issuer + "/.well-known/openid-configuration"

	req, err := http.NewRequestWithContext(ctx, "GET", discoveryURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrOIDCDiscovery, err)
	}

	resp, err := c.config.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrOIDCDiscovery, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: status %d", ErrOIDCDiscovery, resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrOIDCDiscovery, err)
	}

	var discovery OIDCDiscovery
	if err := json.Unmarshal(body, &discovery); err != nil {
		return nil, fmt.Errorf("%w: invalid document: %v", ErrOIDCDiscovery, err)
	}

	c.discovery = &discovery
	return c.discovery, nil
}

// issuers are the issuers this client trusts: the configured one and each of
// AcceptedIssuers, without a trailing slash and never empty.
func (c *IAMClient) issuers() []string {
	out := make([]string, 0, 1+len(c.config.AcceptedIssuers))
	for _, iss := range append([]string{c.config.Issuer}, c.config.AcceptedIssuers...) {
		if iss = strings.TrimRight(iss, "/"); iss != "" {
			out = append(out, iss)
		}
	}
	return out
}

// signingKeys is the cache of the keys IAM publishes. The URL is resolved once, in
// this order: the JwksURI override (which avoids a discovery round-trip and the
// HTTPS mismatch when IAM sits behind an internal HTTP-only endpoint), the OIDC
// discovery document's jwks_uri, and IAM's own path under the issuer.
func (c *IAMClient) signingKeys(ctx context.Context) *edge.Keys {
	c.mu.RLock()
	k := c.keys
	c.mu.RUnlock()
	if k != nil {
		return k
	}
	uri := c.config.JwksURI
	if uri == "" {
		uri = c.config.Issuer + "/v1/iam/.well-known/jwks"
		if discovery, err := c.getDiscovery(ctx); err == nil && discovery.JwksURI != "" {
			uri = discovery.JwksURI
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.keys == nil {
		c.keys = edge.NewKeys(uri, 0)
	}
	return c.keys
}

// Convenience functions for common operations

// ValidateToken is a package-level convenience function.
func ValidateToken(ctx context.Context, config *IAMConfig, token string) (*IAMClaims, error) {
	client, err := NewIAMClient(config)
	if err != nil {
		return nil, err
	}
	return client.ValidateToken(ctx, token)
}

// GetUserInfo is a package-level convenience function.
func GetUserInfoFromToken(ctx context.Context, config *IAMConfig, accessToken string) (*IAMUserInfo, error) {
	client, err := NewIAMClient(config)
	if err != nil {
		return nil, err
	}
	return client.GetUserInfo(ctx, accessToken)
}

// GetAuthorizationURL is a package-level convenience function.
func GetAuthorizationURL(config *IAMConfig, state, nonce string) (string, error) {
	client, err := NewIAMClient(config)
	if err != nil {
		return "", err
	}
	return client.GetAuthorizationURL(state, nonce)
}

// ExchangeCode is a package-level convenience function.
func ExchangeCode(ctx context.Context, config *IAMConfig, code string) (*TokenResponse, error) {
	client, err := NewIAMClient(config)
	if err != nil {
		return nil, err
	}
	return client.ExchangeCode(ctx, code)
}
