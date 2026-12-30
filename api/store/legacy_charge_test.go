package store

import (
	"net/http"
	"strings"
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/util/permission"
)

// The charge, authorize and capture routes take the order, the buyer and the way
// of payment from the body, so only the store's admin may call them. A shop's
// publishable key is in every visitor's browser.
func TestLegacyChargeRoutesRefuseThePublicKey(t *testing.T) {
	env := setupCartTestEnv(t)
	db := datastore.NewNamespaced(env.carbon.Namespaced(env.ctx))

	victim := user.New(db)
	victim.Email = "victim@example.com"
	victim.ShippingAddress.Line1 = "7 Private Lane"
	victim.BillingAddress.Line1 = "7 Private Lane"
	if err := victim.Create(); err != nil {
		t.Fatalf("create customer: %v", err)
	}
	key := env.carbon.AddToken("storefront", permission.Published)
	if err := env.carbon.Update(); err != nil {
		t.Fatalf("mint key: %v", err)
	}

	// An order with no items takes its amount from the body.
	body := `{"user":{"email":"victim@example.com"},"payment":{"type":"null"},"order":{"type":"null","mode":"contribution","currency":"` +
		string(currency.EUR) + `","subtotal":4999999,"total":4999999}}`
	cl := newCartClient(env.ctx, false)
	s := "/store/" + env.carbon.DefaultStore
	for _, path := range []string{
		"/authorize", "/authorize/x", "/capture/x", "/charge", "/paypal/pay", "/paypal/confirm/x", "/paypal/cancel/x",
	} {
		for _, p := range []string{s + path, s + "/checkout" + path} {
			w := doJSONReq(cl, http.MethodPost, p, "carbon.hanzo.app", body,
				map[string]string{"Authorization": "Bearer " + key})
			if w.Code != http.StatusForbidden {
				t.Errorf("%s: got %d, want 403: %s", p, w.Code, w.Body.String())
			}
			if strings.Contains(w.Body.String(), "Private Lane") {
				t.Errorf("%s: another customer's address is in the answer", p)
			}
		}
	}
	var orders []*order.Order
	if _, err := order.Query(db).GetAll(&orders); err != nil {
		t.Fatalf("list orders: %v", err)
	}
	if len(orders) != 0 {
		t.Fatalf("%d orders were created by a public key", len(orders))
	}
}

// The store's own admin still reaches them.
func TestLegacyChargeRoutesStillServeTheStoreAdmin(t *testing.T) {
	env := setupCartTestEnv(t)
	key := env.carbon.AddToken("merchant", permission.Admin)
	if err := env.carbon.Update(); err != nil {
		t.Fatalf("mint key: %v", err)
	}
	w := doJSONReq(newCartClient(env.ctx, false), http.MethodPost, "/store/"+env.carbon.DefaultStore+"/charge",
		"carbon.hanzo.app", `{"user":{"email":"a@example.com"},"payment":{"type":"null"},"order":{"mode":"contribution","currency":"eur","total":100,"subtotal":100}}`,
		map[string]string{"Authorization": "Bearer " + key})
	if w.Code != http.StatusOK {
		t.Fatalf("admin charge: got %d: %s", w.Code, w.Body.String())
	}
}

// Another store's admin is refused, not answered with a server error.
func TestLegacyChargeRoutesRefuseAnotherStoresAdmin(t *testing.T) {
	env := setupCartTestEnv(t)
	key := env.acme.AddToken("merchant", permission.Admin)
	if err := env.acme.Update(); err != nil {
		t.Fatalf("mint key: %v", err)
	}
	for _, path := range []string{"/authorize", "/charge", "/capture/x"} {
		w := doJSONReq(newCartClient(env.ctx, false), http.MethodPost, "/store/"+env.carbon.DefaultStore+path,
			"carbon.hanzo.app", "{}", map[string]string{"Authorization": "Bearer " + key})
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: got %d, want 403: %s", path, w.Code, w.Body.String())
		}
	}
}
