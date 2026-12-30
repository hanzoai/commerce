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
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/token"
	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/util/permission"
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
	key := org.AddToken("storefront", permission.Published)
	if err := org.Update(); err != nil {
		t.Fatal(err)
	}
	return &keyedShop{app, org, key}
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
		"POST /v1/order/x/authorize", "POST /v1/order/x/capture", "POST /v1/order/x/charge",
		"GET /v1/account/exists/a@example.com",
		"GET /v1/note", "POST /v1/note", "PUT /v1/note/x", "PATCH /v1/note/x", "DELETE /v1/note/x",
		"POST /v1/page", "PUT /v1/page/x", "DELETE /v1/page/x",
		"POST /v1/shipwire/rate",
		"POST /v1/gift-card/x/redeem", "POST /v1/gift-card/x/void", "GET /v1/gift-card/x/balance",
		"POST /v1/exchange/x/confirm", "POST /v1/exchange/x/cancel",
		"POST /v1/approval/x/approve", "POST /v1/approval/x/reject",
		"POST /v1/claim/x/accept", "POST /v1/claim/x/reject", "GET /v1/claim/x/items",
		"POST /v1/draft-order/x/complete", "POST /v1/quote/x/accept",
		"POST /v1/inventorylevel/x/adjust", "POST /v1/notification/x/resend",
		"POST /v1/publishableapikey/x/revoke", "GET /v1/region/x/countries",
		"POST /v1/customergroup/x/members", "GET /v1/employee/x/spending",
		"POST /v1/cart/x/set", "GET /v1/subscribe/x", "DELETE /v1/subscribe/x",
	} {
		method, path, _ := strings.Cut(route, " ")
		if code, body := s.call(t, method, path, "{}", s.key); code != http.StatusForbidden {
			t.Errorf("%s: got %d, want 403: %.120s", route, code, body)
		}
	}
}

// Signing up with an address the shop already holds says nothing about its owner.
func TestSignUpReturnsNothingAboutAnExistingCustomer(t *testing.T) {
	s := bootKeyedShop(t)
	db := datastore.New(s.org.Namespaced(context.Background()))
	victim := user.New(db)
	victim.Email, victim.FirstName = "victim@example.com", "Vic"
	victim.ShippingAddress.Line1 = "7 Private Lane"
	if err := victim.Create(); err != nil {
		t.Fatal(err)
	}
	code, body := s.call(t, "POST", "/v1/account/create",
		`{"email":"victim@example.com","firstName":"A","lastName":"B","password":"abcdefgh","passwordConfirm":"abcdefgh"}`, s.key)
	if code != http.StatusBadRequest || strings.Contains(body, "Private Lane") || strings.Contains(body, "Vic") {
		t.Fatalf("got %d: %s", code, body)
	}
	kept := user.New(db)
	if err := kept.GetById(victim.Id()); err != nil || kept.FirstName != "Vic" || len(kept.PasswordHash) != 0 {
		t.Fatalf("the record was changed: %v %q", err, kept.FirstName)
	}
}

// Everything the publishable key opens that no anonymous caller has. A new line
// here is a decision: what it reads or writes must be public, or the caller's own.
func TestPublishableKeyOpensOnlyTheseRoutes(t *testing.T) {
	s := bootKeyedShop(t)
	want := []string{
		// the catalogue and shop configuration
		"GET /v1/fitment", "GET /v1/fitment/eligible", "GET /v1/fitment/verdict",
		"GET /v1/vehicle", "GET /v1/vehicle/:vehicleid",
		"GET /v1/store/:storeid/bundle/:key", "GET /v1/store/:storeid/product/:key", "GET /v1/store/:storeid/variant/:key",
		"GET /v1/store/:storeid/listing", "GET /v1/store/:storeid/listing/:key",
		"GET /v1/store/collections", "GET /v1/store/collections/:collectionid", "GET /v1/store/locales",
		"GET /v1/store/payment-providers", "GET /v1/store/product-categories",
		"GET /v1/store/product-variants/:variantid", "GET /v1/store/products", "GET /v1/store/products/:productid",
		"GET /v1/store/regions", "GET /v1/store/regions/:regionid", "GET /v1/store/search-index",
		"GET /v1/store/shipping-options", "GET /v1/store/pages", "GET /v1/store/pages/:handle",
		"POST /v1/library/shopjs", "POST /v1/library/coinjs",
		// a payment page for a cart priced from the catalogue
		"POST /v1/checkout/sessions",
		// a cart and its payment, each held by the cart's own secret
		"POST /v1/store/carts", "GET /v1/store/carts/:cartid", "POST /v1/store/carts/:cartid",
		"POST /v1/store/carts/:cartid/complete", "POST /v1/store/carts/:cartid/line-items",
		"POST /v1/store/carts/:cartid/line-items/:lineid", "DELETE /v1/store/carts/:cartid/line-items/:lineid",
		"POST /v1/store/carts/:cartid/shipping-methods", "GET /v1/store/orders/:orderid",
		"POST /v1/store/payment-collections", "POST /v1/store/payment-collections/:paycolid/payment-sessions",
		// sign-up and the secrets mailed to an account's owner
		"POST /v1/account/create", "POST /v1/account/reset", "POST /v1/account/login",
		"POST /v1/account/enable/:tokenid", "POST /v1/account/confirm/:tokenid",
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

// The body of a sign-up names a profile and nothing else.
func TestSignUpCannotNameARecordOrApproveItself(t *testing.T) {
	s := bootKeyedShop(t)
	db := datastore.New(s.org.Namespaced(context.Background()))
	victim := user.New(db)
	victim.Email, victim.FirstName = "victim@example.com", "Vic"
	victim.ShippingAddress.Line1 = "7 Private Lane"
	if err := victim.Create(); err != nil {
		t.Fatal(err)
	}
	code, body := s.call(t, "POST", "/v1/account/create", `{"id":"`+victim.Id()+`","preApproved":true,"enabled":true,"email":"mallory@example.com","firstName":"M","lastName":"B","password":"abcdefgh","passwordConfirm":"abcdefgh"}`, s.key)
	if strings.Contains(body, victim.Id()) || strings.Contains(body, `"token"`) || strings.Contains(body, "Private Lane") {
		t.Fatalf("got %d: %s", code, body)
	}
	kept := user.New(db)
	if err := kept.GetById(victim.Id()); err != nil || kept.Email != "victim@example.com" || kept.FirstName != "Vic" {
		t.Fatalf("the record was taken over: %v %q %q", err, kept.Email, kept.FirstName)
	}
}

func TestPasswordResetAnswersOneWayAndIsLimited(t *testing.T) {
	s := bootKeyedShop(t)
	db := datastore.New(s.org.Namespaced(context.Background()))
	held := user.New(db)
	held.Email = "held@example.com"
	if err := held.Create(); err != nil {
		t.Fatal(err)
	}
	_, unknown := s.call(t, "POST", "/v1/account/reset", `{"email":"nobody@example.com"}`, s.key)
	for range 8 {
		if code, body := s.call(t, "POST", "/v1/account/reset", `{"email":"held@example.com"}`, s.key); code != http.StatusOK || body != unknown {
			t.Fatalf("got %d %s, want the answer for an unknown address %s", code, body, unknown)
		}
	}
	n, err := token.Query(db).Filter("Email=", "held@example.com").Count()
	if err != nil || n != 3 {
		t.Fatalf("reset tokens made: %d %v, want 3", n, err)
	}
}

// A customer changes their address to one nobody holds, never to another's.
func TestACustomerCannotTakeAnothersAddress(t *testing.T) {
	s := bootKeyedShop(t)
	db := datastore.New(s.org.Namespaced(context.Background()))
	mk := func(email string) *user.User {
		u := user.New(db)
		u.Email, u.Enabled = email, true
		if err := u.Create(); err != nil {
			t.Fatal(err)
		}
		return u
	}
	victim, mallory := mk("victim@example.com"), mk("mallory@example.com")
	session := s.org.MustGetTokenByName("storefront")
	session.UserId = mallory.Id()
	session.ExpirationTime = time.Now().Add(time.Hour).Unix()
	code, body := s.call(t, "PATCH", "/v1/account", `{"email":"Victim@example.com"}`, session.Encode(s.org.SecretKey))
	if code != http.StatusBadRequest {
		t.Fatalf("got %d: %s", code, body)
	}
	kept := user.New(db)
	if err := kept.GetById(mallory.Id()); err != nil || kept.Email == victim.Email {
		t.Fatalf("the address was taken: %v %q", err, kept.Email)
	}
}

// A member with no rights changes nothing.
func TestAdjustingStockNeedsWritePermission(t *testing.T) {
	s := bootKeyedShop(t)
	key := s.org.AddToken("nobody", permission.ReadCoupon)
	if err := s.org.Update(); err != nil {
		t.Fatal(err)
	}
	if code, body := s.call(t, "POST", "/v1/inventorylevel/x/adjust", `{"adjustment":5}`, key); code != http.StatusForbidden {
		t.Fatalf("got %d: %s", code, body)
	}
}
