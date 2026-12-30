// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt"

	"hanzo.ai/commerce/auth"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/util/test/zipclient"
)

// shopperIssuer is the issuer a deployment that names none trusts.
const shopperIssuer = "https://hanzo.ai"

type shopperEnv struct {
	*cartTestEnv
	cl  *zipclient.Client
	key *rsa.PrivateKey
}

// setupShopperEnv runs the store routes behind the real identity edge: tokens
// are signed, verified against a JWKS, and only then become headers.
func setupShopperEnv(t *testing.T) *shopperEnv {
	t.Helper()
	env := setupCartTestEnv(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding.EncodeToString
	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "k1", "n": enc(key.N.Bytes()), "e": enc(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	t.Cleanup(jwks.Close)
	if err := iammiddleware.Init(&auth.IAMConfig{
		Issuer:            shopperIssuer,
		AcceptedIssuers:   []string{"https://lux.id"},
		ClientID:          "hanzo-commerce",
		AcceptedAudiences: []string{"carbon-store", "carbon-store-org-carbon-shoppers", "acme-store", "app-hanzo"},
		JwksURI:           jwks.URL,
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = iammiddleware.Init(nil) })

	t.Setenv("COMMERCE_EDGE_AUTH", "true")
	cl := zipclient.New(env.ctx)
	cl.Use(middleware.EdgeAuth())
	cl.Use(iammiddleware.IAMTokenRequired())
	RouteCore(cl.Router, middleware.TokenRequired())
	return &shopperEnv{env, cl, key}
}

// token signs a Carbon storefront shopper's token, changed as given.
func (e *shopperEnv) token(t *testing.T, change jwt.MapClaims) string {
	t.Helper()
	claims := jwt.MapClaims{
		"iss": shopperIssuer, "aud": []string{"carbon-store"}, "sub": "sub-ann",
		"email": "Ann@Example.ie", "email_verified": true, "owner": "carbon-shoppers",
		"orgs": []map[string]string{{"org": "carbon-shoppers"}},
		"exp":  time.Now().Add(time.Hour).Unix(),
	}
	for k, v := range change {
		claims[k] = v
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	tok.Header["kid"] = "k1"
	s, err := tok.SignedString(e.key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (e *shopperEnv) me(t *testing.T, host, token string) (int, StoreCustomerDTO) {
	t.Helper()
	hdr := map[string]string{}
	if token != "" {
		hdr["Authorization"] = "Bearer " + token
	}
	if host == "carbon.hanzo.app" {
		hdr["x-publishable-api-key"] = e.activePubTok
	}
	w := doJSONReq(e.cl, http.MethodGet, "/store/customers/me", host, "", hdr)
	var r struct {
		Customer StoreCustomerDTO `json:"customer"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &r)
	return w.Code, r.Customer
}

func TestStoreCustomer_TokenCheck(t *testing.T) {
	e := setupShopperEnv(t)

	code, ann := e.me(t, "carbon.hanzo.app", e.token(t, nil))
	if code != http.StatusOK || ann.ID == "" || ann.Email != "ann@example.ie" {
		t.Fatalf("good token: %d %+v", code, ann)
	}
	// The verified host names the store when no publishable key does.
	if code, got := e.me(t, "carbondistrict.ie", e.token(t, nil)); code != http.StatusOK || got.ID != ann.ID {
		t.Fatalf("by host: %d %+v", code, got)
	}

	good := e.token(t, nil)
	for name, tok := range map[string]string{
		"no token":        "",
		"unknown issuer":  e.token(t, jwt.MapClaims{"iss": "https://evil.example"}),
		"wrong issuer":    e.token(t, jwt.MapClaims{"iss": "https://lux.id"}),
		"wrong audience":  e.token(t, jwt.MapClaims{"aud": []string{"app-hanzo"}}),
		"expired":         e.token(t, jwt.MapClaims{"exp": time.Now().Add(-time.Hour).Unix()}),
		"another store":   e.token(t, jwt.MapClaims{"aud": "acme-store", "owner": "acme"}),
		"forged contents": good[:len(good)-6] + "AAAAAA",
	} {
		// A token of another application is a member's, without the scope: 403.
		want := http.StatusUnauthorized
		if name == "wrong audience" {
			want = http.StatusForbidden
		}
		if code, got := e.me(t, "carbon.hanzo.app", tok); code != want || got.ID != "" {
			t.Errorf("%s: got %d %+v, want %d", name, code, got, want)
		}
	}

	// Identity headers a client writes itself are not a sign-in.
	w := doJSONReq(e.cl, http.MethodGet, "/store/customers/me", "carbon.hanzo.app", "",
		map[string]string{"x-publishable-api-key": e.activePubTok, "X-User-Id": "sub-ann", "X-Org-Id": "carbon"})
	if w.Code != http.StatusUnauthorized {
		t.Errorf("spoofed headers: %d %s", w.Code, w.Body.String())
	}
}

func TestStoreCustomer_FindOrCreate(t *testing.T) {
	e := setupShopperEnv(t)
	db := datastore.NewNamespaced(e.carbon.Namespaced(e.ctx))
	held := func(email string) *user.User {
		u := user.New(db)
		u.Email, u.FirstName = email, "Held"
		if err := u.Create(); err != nil {
			t.Fatal(err)
		}
		return u
	}
	bob, cat := held("bob@example.ie"), held("cat@example.ie")
	sign := func(sub, email string, verified bool) string {
		return e.token(t, jwt.MapClaims{"sub": sub, "email": email, "email_verified": verified})
	}
	must := func(host, tok string) StoreCustomerDTO {
		code, got := e.me(t, host, tok)
		if code != http.StatusOK {
			t.Fatalf("me: %d", code)
		}
		return got
	}

	ann := must("carbon.hanzo.app", sign("sub-ann", "ann@example.ie", true))
	// The subject finds its record again, a new address or not.
	if got := must("carbon.hanzo.app", sign("sub-ann", "new@example.ie", true)); got.ID != ann.ID {
		t.Fatalf("same subject, second record: %s != %s", got.ID, ann.ID)
	}
	// A verified address claims the record the shop holds for it.
	if got := must("carbon.hanzo.app", sign("sub-bob", "bob@example.ie", true)); got.ID != bob.Id() || got.FirstName != "Held" {
		t.Fatalf("verified address did not claim its record: %+v", got)
	}
	// An unverified one does not, and nobody takes a claimed record.
	if got := must("carbon.hanzo.app", sign("sub-mallory", "cat@example.ie", false)); got.ID == cat.Id() {
		t.Fatal("unverified address claimed a record")
	}
	if got := must("carbon.hanzo.app", sign("sub-eve", "bob@example.ie", true)); got.ID == bob.Id() {
		t.Fatal("a second subject took a claimed record")
	}
	// The same subject at another shop is that shop's own customer.
	acme := e.token(t, jwt.MapClaims{"aud": "acme-store", "sub": "sub-ann", "owner": "acme"})
	must("acme.hanzo.app", acme)
	n, err := user.Query(datastore.NewNamespaced(e.acme.Namespaced(e.ctx))).Filter("Subject=", "sub-ann").Count()
	if err != nil || n != 1 {
		t.Fatalf("acme records: %d %v", n, err)
	}
	if n, err = user.Query(db).Filter("Subject=", "sub-ann").Count(); err != nil || n != 1 {
		t.Fatalf("carbon records: %d %v", n, err)
	}
}

// An account inside the shop's own org is staff elsewhere, so it is no shopper.
func TestStoreCustomer_AnAccountInTheStaffOrgIsRefused(t *testing.T) {
	e := setupShopperEnv(t)
	tok := e.token(t, jwt.MapClaims{"owner": "carbon", "orgs": []map[string]string{{"org": "carbon"}}})
	if code, got := e.me(t, "carbon.hanzo.app", tok); code != http.StatusUnauthorized || got.ID != "" {
		t.Fatalf("got %d %+v", code, got)
	}
}

// Signing in changes nothing about shopping, and opens nothing of the merchant's.
func TestStoreCustomer_ShopperIsNotTheMerchant(t *testing.T) {
	e := setupShopperEnv(t)
	hdr := map[string]string{
		"Authorization":         "Bearer " + e.token(t, nil),
		"x-publishable-api-key": e.activePubTok,
	}
	cart := doJSONReq(e.cl, http.MethodPost, "/store/carts", "carbon.hanzo.app", `{"email":"ann@example.ie"}`, hdr)
	expectStatus(t, "shopper", "POST /store/carts", cart, http.StatusOK)
	if cart.Header().Get(cartTokenHeader) == "" {
		t.Fatal("a shopper's cart must carry the cart secret a guest's does")
	}
	for _, path := range []string{"/store/current", "/store/access"} {
		w := doJSONReq(e.cl, http.MethodGet, path, "carbon.hanzo.app", "", map[string]string{"Authorization": hdr["Authorization"]})
		if w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
			t.Errorf("%s reached with a shopper's token: %d %s", path, w.Code, w.Body.String())
		}
	}
	for _, path := range []string{"/store/orders/x/tracking"} {
		w := doJSONReq(e.cl, http.MethodPost, path, "carbon.hanzo.app", "{}", map[string]string{"Authorization": hdr["Authorization"]})
		if w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
			t.Errorf("%s reached with a shopper's token: %d %s", path, w.Code, w.Body.String())
		}
	}
}

// The shopper's issuer is the host's IAM: the embedding host names it, and a
// token from any other signs nobody in.
func TestStoreCustomer_TheHostsIssuer(t *testing.T) {
	iammiddleware.SetShopperIssuer("https://lux.id")
	t.Cleanup(func() { iammiddleware.SetShopperIssuer(shopperIssuer) })
	e := setupShopperEnv(t)
	if code, got := e.me(t, "carbon.hanzo.app", e.token(t, jwt.MapClaims{"iss": "https://lux.id"})); code != http.StatusOK || got.ID == "" {
		t.Fatalf("the host's issuer: %d %+v", code, got)
	}
	if code, _ := e.me(t, "carbon.hanzo.app", e.token(t, nil)); code != http.StatusUnauthorized {
		t.Fatalf("another issuer: %d", code)
	}
}

// A shared application's audience names the shopper's own org after the client.
func TestStoreCustomer_ASharedApplication(t *testing.T) {
	e := setupShopperEnv(t)
	shared := jwt.MapClaims{"aud": []string{"carbon-store-org-carbon-shoppers"}}
	if code, got := e.me(t, "carbon.hanzo.app", e.token(t, shared)); code != http.StatusOK || got.ID == "" {
		t.Fatalf("a shared storefront application: %d %+v", code, got)
	}
	shared["owner"], shared["orgs"] = "elsewhere", []map[string]string{{"org": "elsewhere"}}
	if code, _ := e.me(t, "carbon.hanzo.app", e.token(t, shared)); code == http.StatusOK {
		t.Fatalf("an audience naming another org than the shopper's: %d", code)
	}
}
