// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/golang-jwt/jwt"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/order"
)

func (e *shopperEnv) orders(t *testing.T, token string) (int, []string) {
	t.Helper()
	hdr := map[string]string{"x-publishable-api-key": e.activePubTok}
	if token != "" {
		hdr["Authorization"] = "Bearer " + token
	}
	w := doJSONReq(e.cl, http.MethodGet, "/store/orders", "carbon.hanzo.app", "", hdr)
	var r struct {
		Orders []struct {
			Email string `json:"email"`
		} `json:"orders"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &r)
	var emails []string
	for _, o := range r.Orders {
		emails = append(emails, o.Email)
	}
	return w.Code, emails
}

func TestStoreOrders_AShopperListsOnlyTheirOwnPlacedOrders(t *testing.T) {
	e := setupShopperEnv(t)
	db := datastore.NewNamespaced(e.carbon.Namespaced(e.ctx))
	for _, o := range []struct{ user, email, state string }{
		{"sub-ann", "ann@example.ie", stConfirmed},
		{"sub-ann", "unpaid@example.ie", stPending},
		{"sub-bob", "bob@example.ie", stConfirmed},
		{"", "guest@example.ie", stConfirmed},
	} {
		rec := order.New(db)
		rec.UserId, rec.Email = o.user, o.email
		orderMeta(rec)[omState] = o.state
		if err := rec.Create(); err != nil {
			t.Fatal(err)
		}
	}

	if code, got := e.orders(t, e.token(t, nil)); code != http.StatusOK || len(got) != 1 || got[0] != "ann@example.ie" {
		t.Fatalf("ann's orders = %d %v", code, got)
	}
	bob := e.token(t, jwt.MapClaims{"sub": "sub-bob"})
	if code, got := e.orders(t, bob); code != http.StatusOK || len(got) != 1 || got[0] != "bob@example.ie" {
		t.Fatalf("bob's orders = %d %v", code, got)
	}
	if code, got := e.orders(t, ""); code != http.StatusUnauthorized || got != nil {
		t.Fatalf("a guest lists %d %v", code, got)
	}
	other := e.token(t, jwt.MapClaims{"aud": []string{"acme-store"}})
	if code, got := e.orders(t, other); code != http.StatusUnauthorized || got != nil {
		t.Fatalf("another store's shopper lists %d %v", code, got)
	}
}

// Paying while signed in is what makes an order the shopper's to list; the cart's
// secret still says who may pay.
func TestStoreOrders_PayingSignedInPutsTheOrderInTheList(t *testing.T) {
	e := setupShopperEnv(t)
	f := checkoutOn(t, e.cartTestEnv, e.cl, 5)
	cart := f.shopper(1)
	token := e.token(t, nil)
	w := doJSONReq(e.cl, http.MethodPost, "/store/carts/"+cart+"/complete", "carbon.hanzo.app",
		`{"payment_method_id":"pm_card_visa","expected_total_cents":120000}`, f.hdr("Authorization", "Bearer "+token))
	expectStatus(t, "shopper", "complete", w, http.StatusOK)
	if code, got := e.orders(t, token); code != http.StatusOK || len(got) != 1 || got[0] != "buyer@example.ie" {
		t.Fatalf("the payer's orders = %d %v", code, got)
	}
	// From another browser, with no cart secret, only the payer opens it.
	id := (&httpResp{w.Code, w.Body.String()}).orderID()
	for sub, want := range map[string]int{"sub-ann": http.StatusOK, "sub-bob": http.StatusNotFound} {
		got := doJSONReq(e.cl, http.MethodGet, "/store/orders/"+id, "carbon.hanzo.app", "",
			f.hdr("Authorization", "Bearer "+e.token(t, jwt.MapClaims{"sub": sub})))
		if got.Code != want {
			t.Fatalf("%s opens the order: %d, want %d", sub, got.Code, want)
		}
	}
	if code, got := e.orders(t, e.token(t, jwt.MapClaims{"sub": "sub-bob"})); code != http.StatusOK || len(got) != 0 {
		t.Fatalf("another shopper's orders = %d %v", code, got)
	}
}
