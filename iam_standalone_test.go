// The standalone server behind a real sign-in: tokens are signed, verified
// against a JWKS and only then become identity.
package commerce

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt"
	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/token"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/util/test/identity"
)

type signedShop struct {
	app *App
	key string
	rsa *rsa.PrivateKey
}

func bootSignedShop(t *testing.T) *signedShop {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding.EncodeToString
	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "k", "use": "sig", "alg": "RS256",
			"n": enc(key.N.Bytes()), "e": enc(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	t.Cleanup(jwks.Close)

	dir := t.TempDir()
	t.Setenv("COMMERCE_EDGE_AUTH", "true")
	t.Setenv("COMMERCED_REQUIRE_IDENTITY", "false")
	t.Cleanup(processor.EnvSeed{"STRIPE_SECRET_KEY": ""}.Apply())
	t.Setenv("COMMERCE_STRIPE_SEED", "false")
	t.Setenv("SQL_URL", "")
	t.Setenv("COMMERCE_DATA_DIR", filepath.Join(dir, "data"))
	t.Setenv("COMMERCE_BASE_URL", "")

	cfg := &Config{DataDir: filepath.Join(dir, "data"), Secret: "test-secret", HTTPAddr: "127.0.0.1:0", QueryTimeout: 30e9}
	cfg.IAM.Enabled = true
	cfg.IAM.Issuer, cfg.IAM.ClientID, cfg.IAM.JwksURI = "https://hanzo.ai", "hanzo-commerce", jwks.URL
	cfg.IAM.AcceptedAudiences = []string{"signedshop-store"}
	app := NewWithConfig(cfg)
	if err := app.Bootstrap(); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	t.Cleanup(func() { _ = app.Shutdown() })

	org := organization.New(datastore.New(context.Background()))
	org.Name, org.Enabled = "signedshop", true
	if err := org.Create(); err != nil {
		t.Fatal(err)
	}
	middleware.SetPublishableKeyResolver(identity.Org)
	t.Cleanup(func() { middleware.SetPublishableKeyResolver(nil) })
	return &signedShop{app, identity.Key("signedshop"), key}
}

func (s *signedShop) sign(t *testing.T, c jwt.MapClaims) string {
	t.Helper()
	c["iss"], c["exp"] = "https://hanzo.ai", time.Now().Add(time.Hour).Unix()
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, c)
	tok.Header["kid"] = "k"
	out, err := tok.SignedString(s.rsa)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// staff is an admin of the given org; shopper signed in at the shop's storefront.
func (s *signedShop) staff(t *testing.T, org string) string {
	return s.sign(t, jwt.MapClaims{"sub": "u-" + org, "aud": "hanzo-commerce", "tokenType": "access-token", "owner": org,
		"orgs": []map[string]string{{"org": org, "role": "admin"}}})
}

func (s *signedShop) shopper(t *testing.T) string {
	return s.sign(t, jwt.MapClaims{"sub": "sub-ann", "aud": "signedshop-store", "tokenType": "access-token",
		"email": "ann@example.ie", "email_verified": true, "owner": "signedshop-shoppers",
		"orgs": []map[string]string{{"org": "signedshop-shoppers"}}})
}

func (s *signedShop) get(t *testing.T, path, bearer string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, strings.NewReader(""))
	req.Header.Set("x-publishable-api-key", s.key)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := s.app.Router.Test(req, zip.TestConfig{Timeout: 30 * time.Second})
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestStandaloneSignInReachesStaffAndShopperRoutes(t *testing.T) {
	s := bootSignedShop(t)
	staff, shopper := s.staff(t, "signedshop"), s.shopper(t)
	for _, c := range []struct {
		who, bearer, path string
		ok                bool
	}{
		{"staff", staff, "/v1/commerce/organization/publicwithdrawableaccounts", true},
		{"shopper", shopper, "/v1/commerce/store/customers/me", true},
		{"shopper", shopper, "/v1/commerce/store/products", true},
		{"shopper", shopper, "/v1/commerce/order", false},
		{"shopper", shopper, "/v1/commerce/c/organization", false},
		{"staff", staff, "/v1/commerce/c/organization", false},
		{"staff", staff, "/v1/commerce/c/user", false},
		{"staff", staff, "/v1/commerce/store/customers/me", false},
		{"nobody", "", "/v1/commerce/order", false},
		{"nobody", "", "/v1/commerce/store/customers/me", false},
	} {
		code, body := s.get(t, c.path, c.bearer)
		refused := code == http.StatusUnauthorized || code == http.StatusForbidden
		if c.ok && code != http.StatusOK {
			t.Errorf("%s GET %s = %d %s, want 200", c.who, c.path, code, body)
		}
		if !c.ok && !refused {
			t.Errorf("%s GET %s = %d %s, want refused", c.who, c.path, code, body)
		}
	}
}

// A sign-in token row belongs to no shop, so no shop's staff may read one.
func TestAnotherShopsTokenRowsCannotBeRead(t *testing.T) {
	s := bootSignedShop(t)
	row := token.New(datastore.New(context.Background()))
	row.Email = "victim@example.ie"
	if err := row.Create(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/commerce/c/token/" + row.Id(), "/v1/commerce/c/token"} {
		if code, body := s.get(t, path, s.staff(t, "signedshop")); code == http.StatusOK || strings.Contains(body, row.Email) {
			t.Errorf("GET %s = %d %s", path, code, body)
		}
	}
}
