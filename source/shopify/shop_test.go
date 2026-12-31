// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

// The test double of ./shopifytest behind commerce's own cart, checkout and
// webhook routes.
package shopify_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt"
	"zap-proto.io/zip"

	checkoutApi "hanzo.ai/commerce/api/checkout"
	storeApi "hanzo.ai/commerce/api/store"
	"hanzo.ai/commerce/auth"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
	"hanzo.ai/commerce/source/shopify/shopifytest"
	"hanzo.ai/commerce/util/permission"
)

type shopEnv struct {
	*readOnlyHarness
	org *organization.Organization
	db  *datastore.Datastore
	pub string
	src *hub.StoreSource
	key *rsa.PrivateKey
}

func newShopEnv(t *testing.T, mode string, writes ...string) *shopEnv {
	t.Helper()
	h := newReadOnlyHarness(t, []string{"read_products", "read_inventory", "read_orders"})
	e := &shopEnv{readOnlyHarness: h}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	e.key = key
	enc := base64.RawURLEncoding.EncodeToString
	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "k1", "n": enc(key.N.Bytes()), "e": enc(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	t.Cleanup(jwks.Close)
	if err := iammiddleware.Init(&auth.IAMConfig{
		Issuer: "https://hanzo.ai", ClientID: "hanzo-commerce",
		AcceptedAudiences: []string{roOrg + "-store"}, JwksURI: jwks.URL,
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = iammiddleware.Init(nil) })
	t.Setenv("COMMERCE_EDGE_AUTH", "true")

	e.org, e.pub = newOrg(t, roOrg)
	e.db = datastore.NewNamespaced(e.org.Namespaced(context.Background()))

	prev := storeApi.ShopifyCarts
	storeApi.ShopifyCarts = shopify.NewDriver(h.net.Client())
	t.Cleanup(func() { storeApi.ShopifyCarts = prev })

	h.app = zip.New(zip.Config{DisableStartupMessage: true})
	v1 := h.app.Group("/v1")
	v1.Use(middleware.RequestContext())
	v1.Use(middleware.EdgeAuth())
	v1.Use(iammiddleware.IAMTokenRequired())
	checkoutApi.Route(v1)
	storeApi.RouteCore(v1, middleware.TokenRequired())
	svc := shopify.NewService(shopify.Config{Apps: []shopify.App{{ID: roClientID, Secrets: []string{roClientSecret}}}}, hub.NewEngine(), h.net.Client())
	svc.MountRoutes(v1.Group("/source"))
	h.shop.Webhook = "/v1/source/shopify/webhook"
	h.shop.Send = func(req *http.Request) (*http.Response, error) {
		req.RequestURI = req.URL.Path
		return h.app.Test(req)
	}

	e.src, err = hub.RegisterSource(context.Background(), hub.RegisterInput{
		OrgId: roOrg, Provider: hub.ProviderShopify, Shop: roShop, SyncMode: mode, Currency: "EUR",
		Proven: true, Writes: &writes,
		Credentials: &hub.SourceCredentials{AccessToken: "shpat_token"},
	})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	// The shop's users the tests act as, signed in to Hanzo.
	for _, staff := range []string{"1", "42"} {
		if err := hub.SignInStaff(context.Background(), roShop, roClientID, staff, roOrg, "usr_1", time.Now(), time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func newOrg(t *testing.T, name string) (*organization.Organization, string) {
	t.Helper()
	org := organization.New(datastore.New(context.Background()))
	org.Name, org.Enabled = name, true
	if err := org.Create(); err != nil {
		t.Fatalf("create org: %v", err)
	}
	pub := org.AddToken("storefront", permission.Published)
	if err := org.Update(); err != nil {
		t.Fatalf("update org: %v", err)
	}
	return org, pub
}

// webhook delivers a signed topic to commerce.
func (e *shopEnv) webhook(topic string, payload any) (int, string) {
	e.t.Helper()
	return e.deliver(shopifytest.Delivery{Topic: topic, Payload: payload})
}

func (e *shopEnv) deliver(d shopifytest.Delivery) (int, string) {
	e.t.Helper()
	code, body, err := e.shop.Deliver(d)
	if err != nil {
		e.t.Fatalf("deliver %s: %v", d.Topic, err)
	}
	return code, body
}

func (e *shopEnv) ok(topic string, payload any) {
	e.t.Helper()
	if code, body := e.webhook(topic, payload); code != http.StatusOK {
		e.t.Fatalf("%s = %d: %s", topic, code, body)
	}
}

// sell puts a product of one variant on the shop, has commerce hear of it and
// returns commerce's variant id.
func (e *shopEnv) sell(productID, variantID int, sku string, qty int) string {
	e.t.Helper()
	e.shop.Add(shopifytest.Product{ID: productID, Title: sku, Handle: strings.ToLower(sku), UpdatedAt: "2026-12-01T00:00:00Z",
		Variants: []shopifytest.Variant{{ID: variantID, Title: "M", SKU: sku, Price: "40.00", Stock: qty}}})
	e.ok("products/create", e.shop.ProductPayload(productID))
	return e.variant(sku).Id()
}

func (e *shopEnv) variant(sku string) *variant.Variant {
	e.t.Helper()
	rows := []*variant.Variant{}
	_, _ = e.db.Query("variant").Filter("SKU=", sku).GetAll(&rows)
	if len(rows) != 1 {
		e.t.Fatalf("variants with SKU %s = %d", sku, len(rows))
	}
	v := variant.New(e.db)
	if err := v.GetById(rows[0].Id_); err != nil {
		e.t.Fatal(err)
	}
	return v
}

// local is a commerce variant Shopify has never heard of.
func (e *shopEnv) local(sku string) string {
	e.t.Helper()
	p := product.New(e.db)
	p.Name, p.Slug, p.SKU, p.Price, p.Currency, p.Available = sku, strings.ToLower(sku), sku, 1000, "eur", true
	if err := p.Create(); err != nil {
		e.t.Fatal(err)
	}
	v := variant.New(e.db)
	v.ProductId, v.SKU, v.Name, v.Price, v.Currency, v.Available, v.Inventory = p.Id(), sku, sku, 1000, "eur", true, 9
	if err := v.Create(); err != nil {
		e.t.Fatal(err)
	}
	return v.Id()
}

// buyer is one browser: the storefront key, its cart secret, and a sign-in.
type buyer struct {
	e             *shopEnv
	cart, secret  string
	bearer, email string
}

func (b *buyer) call(method, path, body string) (int, string) {
	b.e.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-publishable-api-key", b.e.pub)
	req.Header.Set("CF-Connecting-IP", "203.0.113.7")
	if b.secret != "" {
		req.Header.Set("X-Cart-Token", b.secret)
	}
	if b.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+b.bearer)
	}
	resp, err := b.e.app.Test(req)
	if err != nil {
		b.e.t.Fatalf("%s %s: %v", method, path, err)
	}
	raw, _ := io.ReadAll(resp.Body)
	if t := resp.Header.Get("X-Cart-Token"); t != "" {
		b.secret = t
	}
	return resp.StatusCode, string(raw)
}

// basket makes a cart holding qty of each variant.
func (e *shopEnv) basket(bearer string, qty int, variants ...string) *buyer {
	e.t.Helper()
	b := &buyer{e: e, bearer: bearer}
	code, body := b.call(http.MethodPost, "/v1/store/carts", `{"email":"buyer@example.ie","currency_code":"eur"}`)
	var r struct {
		Cart struct {
			ID string `json:"id"`
		} `json:"cart"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &r) != nil || r.Cart.ID == "" {
		e.t.Fatalf("create cart = %d: %s", code, body)
	}
	b.cart = r.Cart.ID
	for _, v := range variants {
		code, body = b.call(http.MethodPost, "/v1/store/carts/"+b.cart+"/line-items", fmt.Sprintf(`{"variant_id":%q,"quantity":%d}`, v, qty))
		if code != http.StatusOK {
			e.t.Fatalf("add line = %d: %s", code, body)
		}
	}
	return b
}

func (b *buyer) checkout() (int, string) {
	b.e.t.Helper()
	return b.call(http.MethodPost, "/v1/checkout/sessions", fmt.Sprintf(`{"cartId":%q}`, b.cart))
}

func (b *buyer) order(id string) (int, string) {
	b.e.t.Helper()
	return b.call(http.MethodGet, "/v1/store/orders/"+id, "")
}

// paid is the shop's payload of a paid order of variant, naming cart.
func (e *shopEnv) paid(id int, cartID string, variantID, qty int, updated string) map[string]any {
	at, err := time.Parse(time.RFC3339, updated)
	if err != nil {
		e.t.Fatal(err)
	}
	return e.shop.Payload(shopifytest.Order{ID: id, Cart: cartID, Email: "buyer@example.ie",
		Lines: []shopifytest.Line{{Variant: variantID, Quantity: qty}}, Updated: at})
}

func (e *shopEnv) orders() []*order.Order {
	e.t.Helper()
	rows := []*order.Order{}
	if _, err := order.Query(e.db).GetAll(&rows); err != nil {
		e.t.Fatal(err)
	}
	return rows
}

// signedIn is a storefront shopper's token.
func (e *shopEnv) signedIn(sub string) string {
	e.t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss": "https://hanzo.ai", "aud": []string{roOrg + "-store"}, "sub": sub,
		"email": sub + "@example.ie", "email_verified": true, "owner": "carbon-shoppers",
		"orgs": []map[string]string{{"org": "carbon-shoppers"}},
		"exp":  time.Now().Add(time.Hour).Unix(),
	})
	tok.Header["kid"] = "k1"
	s, err := tok.SignedString(e.key)
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

func jsonBody(v any) ([]byte, error) { return json.Marshal(v) }

func serve(t *testing.T, h http.Handler) string {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s.URL
}
