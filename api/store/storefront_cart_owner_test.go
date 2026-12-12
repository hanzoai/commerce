// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/models/cart"
	"hanzo.ai/commerce/util/permission"
)

type ownedCart struct {
	id, token string
}

func createGuestCart(t *testing.T, env *cartTestEnv, coreOnly bool, email string) ownedCart {
	t.Helper()
	cl := newCartClient(env.ctx, coreOnly)
	hdr := map[string]string{"x-publishable-api-key": env.activePubTok}
	w := doJSONReq(cl, http.MethodPost, "/store/carts", "carbon.hanzo.app",
		`{"email":"`+email+`","shipping_address":{"first_name":"Ann","last_name":"Shopper","address_1":"1 Quay St","city":"Cork","country_code":"ie","postal_code":"T12"}}`, hdr)
	expectStatus(t, "create", "POST /store/carts", w, http.StatusOK)
	var r struct {
		Cart StoreCartDTO `json:"cart"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	tok := w.Header().Get(cartTokenHeader)
	if len(tok) < 40 {
		t.Fatalf("guest cart issued no 256-bit secret: %q", tok)
	}
	if c := w.Header().Get("Set-Cookie"); !strings.Contains(c, "HttpOnly") || !strings.Contains(c, "Secure") || !strings.Contains(c, tok) {
		t.Fatalf("secret not issued as an HttpOnly Secure cookie: %q", c)
	}
	return ownedCart{id: r.Cart.ID, token: tok}
}

// One shopper's cart is invisible and immovable to every other caller: no
// secret, a wrong secret, another cart's secret, another tenant, and a cart
// that has no owner all answer 404, and no email or address leaves with it.
func TestStorefrontCart_OwnerCredentialRequiredForEveryRoute(t *testing.T) {
	env := setupCartTestEnv(t)
	for _, coreOnly := range []bool{false, true} {
		cl := newCartClient(env.ctx, coreOnly)
		a := createGuestCart(t, env, coreOnly, "ann.private@example.ie")
		b := createGuestCart(t, env, coreOnly, "bob.private@example.ie")

		withTok := func(tok string) map[string]string {
			return map[string]string{"x-publishable-api-key": env.activePubTok, cartTokenHeader: tok}
		}
		routes := []struct{ method, suffix, body string }{
			{http.MethodGet, "", ""},
			{http.MethodPost, "", `{"email":"evil@example.com"}`},
			{http.MethodPost, "/line-items", `{"variant_id":"` + env.pubVar.Id() + `","quantity":1}`},
			{http.MethodPost, "/line-items/x", `{"quantity":2}`},
			{http.MethodDelete, "/line-items/x", ""},
			{http.MethodPost, "/shipping-methods", `{"option_id":"` + env.freeShip.Id() + `"}`},
			{http.MethodPost, "/complete", `{}`},
		}
		for who, h := range map[string]map[string]string{
			"no-secret":     {"x-publishable-api-key": env.activePubTok, cartTokenHeader: ""},
			"wrong-secret":  withTok("not-the-secret"),
			"other-cart":    withTok(b.token),
			"anon-no-token": {cartTokenHeader: ""},
		} {
			for _, r := range routes {
				w := doJSONReq(cl, r.method, "/store/carts/"+a.id+r.suffix, "carbon.hanzo.app", r.body, h)
				if w.Code != http.StatusNotFound && w.Code != http.StatusUnauthorized {
					t.Fatalf("%s %s %s: got %d, want 404/401\n%s", who, r.method, r.suffix, w.Code, w.Body.String())
				}
				body := w.Body.String()
				for _, secret := range []string{"ann.private", "Quay", "Shopper", "evil@example.com"} {
					if strings.Contains(body, secret) {
						t.Fatalf("%s %s %s leaked %q: %s", who, r.method, r.suffix, secret, body)
					}
				}
			}
		}

		// The owner still sees exactly what they wrote, and nothing was changed.
		w := doJSONReq(cl, http.MethodGet, "/store/carts/"+a.id, "carbon.hanzo.app", "", withTok(a.token))
		expectStatus(t, "owner", "GET", w, http.StatusOK)
		if !strings.Contains(w.Body.String(), "ann.private@example.ie") || strings.Contains(w.Body.String(), "evil@example.com") {
			t.Fatalf("owner view wrong: %s", w.Body.String())
		}
		if strings.Contains(w.Body.String(), "_owner") || strings.Contains(w.Body.String(), hashCartToken(a.token)) {
			t.Fatalf("owner credential leaked in the cart view: %s", w.Body.String())
		}
		var got struct {
			Cart StoreCartDTO `json:"cart"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &got)
		if len(got.Cart.Items) != 0 {
			t.Fatalf("a stranger changed the cart: %+v", got.Cart.Items)
		}
		// Only the hash is stored.
		car, _, ok := findOrgCart(env.ctx, env.carbon, a.id)
		if !ok {
			t.Fatal("cart not stored")
		}
		if h, _ := car.Metadata[cartMetaOwnerHash].(string); h != hashCartToken(a.token) {
			t.Fatalf("stored owner hash %q", h)
		}
		raw, _ := json.Marshal(car.Metadata)
		if strings.Contains(string(raw), a.token) {
			t.Fatal("the guest secret itself is stored")
		}

		// A cart with no owner (made outside the storefront) is no one's.
		orphan := cart.New(datastore.NewNamespaced(env.carbon.Namespaced(env.ctx)))
		orphan.Email = "orphan@example.ie"
		if err := orphan.Create(); err != nil {
			t.Fatal(err)
		}
		for _, tok := range []string{"", a.token} {
			w = doJSONReq(cl, http.MethodGet, "/store/carts/"+orphan.Id(), "carbon.hanzo.app", "", withTok(tok))
			if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "orphan@") {
				t.Fatalf("ownerless cart readable: %d %s", w.Code, w.Body.String())
			}
		}

		// The secret is useless in another tenant's storefront.
		w = doJSONReq(cl, http.MethodGet, "/store/carts/"+a.id, "acme.hanzo.app", "", map[string]string{cartTokenHeader: a.token})
		if w.Code == http.StatusOK {
			t.Fatalf("cart readable through another tenant: %s", w.Body.String())
		}
	}
}

// A signed-in customer's cart is bound to that customer: no secret is issued,
// and only the same customer reaches it.
func TestStorefrontCart_BoundToSignedInCustomer(t *testing.T) {
	env := setupCartTestEnv(t)
	cl := newCartClient(env.ctx, false)
	as := func(user string) map[string]string {
		return map[string]string{
			cartTokenHeader:                     "",
			"X-Org-Id":                          "carbon",
			"X-User-Id":                         user,
			iammiddleware.HeaderUserPermissions: strconv.FormatInt(int64(permission.Published), 10),
		}
	}
	w := doJSONReq(cl, http.MethodPost, "/store/carts", "carbon.hanzo.app", `{"email":"cust42@example.ie"}`, as("shopper-42"))
	expectStatus(t, "create", "POST /store/carts", w, http.StatusOK)
	if w.Header().Get(cartTokenHeader) != "" {
		t.Fatal("a signed-in customer was issued a guest secret")
	}
	var r struct {
		Cart StoreCartDTO `json:"cart"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	path := "/store/carts/" + r.Cart.ID

	w = doJSONReq(cl, http.MethodGet, path, "carbon.hanzo.app", "", as("shopper-42"))
	expectStatus(t, "same customer", "GET", w, http.StatusOK)
	for _, other := range []map[string]string{as("shopper-43"), {cartTokenHeader: ""}, {cartTokenHeader: "guess", "x-publishable-api-key": env.activePubTok}} {
		w = doJSONReq(cl, http.MethodGet, path, "carbon.hanzo.app", "", other)
		if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "cust42") {
			t.Fatalf("customer cart reached by another caller: %d %s", w.Code, w.Body.String())
		}
	}
}
