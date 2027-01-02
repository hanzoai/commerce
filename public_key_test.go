// A shop's publishable key is in every visitor's browser. These tests hold what
// it may reach on the whole standalone server.
package commerce

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/test/identity"
)

type keyedShop struct {
	app *App
	org *organization.Organization
	key string
}

func bootKeyedShop(t *testing.T) *keyedShop {
	t.Helper()
	app := bootTestCommerce(t)
	org := organization.New(datastore.New(context.Background()))
	org.Name, org.Enabled = "keyedshop", true
	if err := org.Create(); err != nil {
		t.Fatal(err)
	}
	middleware.SetPublishableKeyResolver(identity.Org)
	t.Cleanup(func() { middleware.SetPublishableKeyResolver(nil) })
	return &keyedShop{app, org, identity.Key(org.Name)}
}

// call sends one request, with the publishable key or with no credential.
func (s *keyedShop) call(t *testing.T, method, path, body, key string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	// Signing up sends mail, which takes longer than the router's default wait.
	resp, err := s.app.Router.Test(req, zip.TestConfig{Timeout: 30 * time.Second})
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestPublishableKeyIsRefusedOnPrivateRoutes(t *testing.T) {
	s := bootKeyedShop(t)
	for _, route := range []string{
		"GET /v1/commerce/note", "POST /v1/commerce/note", "PUT /v1/commerce/note/x", "PATCH /v1/commerce/note/x", "DELETE /v1/commerce/note/x",
		"POST /v1/commerce/page", "PUT /v1/commerce/page/x", "DELETE /v1/commerce/page/x",
		"POST /v1/commerce/shipwire/rate",
		"POST /v1/commerce/gift-card/x/redeem", "POST /v1/commerce/gift-card/x/void", "GET /v1/commerce/gift-card/x/balance",
		"POST /v1/commerce/exchange/x/confirm", "POST /v1/commerce/exchange/x/cancel",
		"POST /v1/commerce/approval/x/approve", "POST /v1/commerce/approval/x/reject",
		"POST /v1/commerce/claim/x/accept", "POST /v1/commerce/claim/x/reject", "GET /v1/commerce/claim/x/items",
		"POST /v1/commerce/draft-order/x/complete", "POST /v1/commerce/quote/x/accept",
		"POST /v1/commerce/inventorylevel/x/adjust", "POST /v1/commerce/notification/x/resend",
		"POST /v1/commerce/publishableapikey/x/revoke", "GET /v1/commerce/region/x/countries",
		"POST /v1/commerce/customergroup/x/members", "GET /v1/commerce/employee/x/spending",
		"POST /v1/commerce/cart/x/set", "GET /v1/commerce/subscribe/x", "DELETE /v1/commerce/subscribe/x",
	} {
		method, path, _ := strings.Cut(route, " ")
		if code, body := s.call(t, method, path, "{}", s.key); code != http.StatusForbidden {
			t.Errorf("%s: got %d, want 403: %.120s", route, code, body)
		}
	}
}

// Everything the publishable key opens that no anonymous caller has. A new line
// here is a decision: what it reads or writes must be public, or the caller's own.
func TestPublishableKeyOpensOnlyTheseRoutes(t *testing.T) {
	s := bootKeyedShop(t)
	want := []string{
		// the catalogue and shop configuration
		"GET /v1/commerce/fitment", "GET /v1/commerce/fitment/eligible", "GET /v1/commerce/fitment/verdict",
		"GET /v1/commerce/vehicle", "GET /v1/commerce/vehicle/:vehicleid",
		"GET /v1/commerce/store/:storeid/bundle/:key", "GET /v1/commerce/store/:storeid/product/:key", "GET /v1/commerce/store/:storeid/variant/:key",
		"GET /v1/commerce/store/:storeid/listing", "GET /v1/commerce/store/:storeid/listing/:key",
		"GET /v1/commerce/store/collections", "GET /v1/commerce/store/collections/:collectionid", "GET /v1/commerce/store/locales",
		"GET /v1/commerce/store/payment-providers", "GET /v1/commerce/store/product-categories",
		"GET /v1/commerce/store/product-variants/:variantid", "GET /v1/commerce/store/products", "GET /v1/commerce/store/products/:productid",
		"GET /v1/commerce/store/regions", "GET /v1/commerce/store/regions/:regionid", "GET /v1/commerce/store/search-index",
		"GET /v1/commerce/store/shipping-options", "GET /v1/commerce/store/pages", "GET /v1/commerce/store/pages/:handle",
		"POST /v1/commerce/library/shopjs", "POST /v1/commerce/library/coinjs",
		// a payment page for a cart priced from the catalogue
		"POST /v1/commerce/checkout/sessions",
		// a cart and its payment, each held by the cart's own secret
		"POST /v1/commerce/store/carts", "GET /v1/commerce/store/carts/:cartid", "POST /v1/commerce/store/carts/:cartid",
		"POST /v1/commerce/store/carts/:cartid/complete", "POST /v1/commerce/store/carts/:cartid/line-items",
		"POST /v1/commerce/store/carts/:cartid/line-items/:lineid", "DELETE /v1/commerce/store/carts/:cartid/line-items/:lineid",
		"POST /v1/commerce/store/carts/:cartid/shipping-methods", "GET /v1/commerce/store/orders/:orderid",
		"POST /v1/commerce/store/payment-collections", "POST /v1/commerce/store/payment-collections/:paycolid/payment-sessions",
	}
	param := regexp.MustCompile(`[:*+][A-Za-z]*`)
	refused := func(code int) bool { return code == http.StatusUnauthorized || code == http.StatusForbidden }
	var extra []string
	for _, r := range s.app.Router.Routes() {
		if r.Method == http.MethodHead || r.Method == http.MethodOptions {
			continue
		}
		path := param.ReplaceAllString(r.Pattern, "x")
		if code, _ := s.call(t, r.Method, path, "{}", s.key); refused(code) {
			continue
		}
		if code, _ := s.call(t, r.Method, path, "{}", ""); !refused(code) {
			continue
		}
		if route := r.Method + " " + r.Pattern; !slices.Contains(want, route) {
			extra = append(extra, route)
		}
	}
	if len(extra) > 0 {
		slices.Sort(extra)
		t.Fatalf("the publishable key opens %d more routes:\n%s", len(extra), strings.Join(extra, "\n"))
	}
}

// A member with no rights changes nothing.
func TestAdjustingStockNeedsWritePermission(t *testing.T) {
	s := bootKeyedShop(t)
	req := httptest.NewRequest(http.MethodPost, "/v1/commerce/inventorylevel/x/adjust", strings.NewReader(`{"adjustment":5}`))
	identity.Set(req, s.org.Name, permission.ReadCoupon)
	resp, err := s.app.Router.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("got %d, want 403", resp.StatusCode)
	}
}
