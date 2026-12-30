// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"net/http"
	"strings"
	"testing"

	"hanzo.ai/commerce/source/hub"
)

// An order paid on Shopify is listed for the shopper who started its checkout,
// and for no other; the basket it came from says it is done, which is how a
// buyer who never came back from Shopify is shown it on their next visit.
func TestAPaidOrderIsListedForItsShopperOnly(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	v := e.sell(50, 501, "TEE", 9)
	ann := e.basket(e.signedIn("sub-ann"), 1, v)
	if code, body := ann.checkout(); code != http.StatusOK {
		t.Fatalf("checkout = %d: %s", code, body)
	}
	listed := func(sub string) (int, int) {
		b := &buyer{e: e}
		if sub != "" {
			b.bearer = e.signedIn(sub)
		}
		code, body := b.call(http.MethodGet, "/v1/store/orders", "")
		return code, strings.Count(body, `"display_id"`)
	}
	if code, n := listed("sub-ann"); code != http.StatusOK || n != 0 {
		t.Fatalf("an unpaid checkout is listed: %d %d", code, n)
	}
	e.ok("orders/paid", e.paid(7300, ann.cart, 501, 1, "2026-12-30T10:00:00Z"))

	for sub, want := range map[string]int{"sub-ann": 1, "sub-bob": 0} {
		if code, n := listed(sub); code != http.StatusOK || n != want {
			t.Fatalf("%s lists %d orders (%d), want %d", sub, n, code, want)
		}
	}
	if code, _ := listed(""); code != http.StatusUnauthorized {
		t.Fatalf("a guest lists: %d", code)
	}
	if code, body := ann.call(http.MethodGet, "/v1/store/carts/"+ann.cart, ""); code != http.StatusOK || !strings.Contains(body, `"completed_at"`) {
		t.Fatalf("the paid basket does not say it is done: %d %s", code, body)
	}
}

// The buyer can change the address and the lines on Shopify's checkout, so a
// paid order shows Shopify's, never what the basket held; and it is its
// shopper's from any device, with no cart secret.
func TestAPaidOrderShowsShopifysOwnWordsOnAnyDevice(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	v := e.sell(50, 501, "TEE", 9)
	ann := e.basket(e.signedIn("sub-ann"), 1, v)
	code, body := ann.call(http.MethodPost, "/v1/store/carts/"+ann.cart,
		`{"shipping_address":{"first_name":"Ann","address_1":"99 Old Road","city":"Galway","country_code":"ie"}}`)
	if code != http.StatusOK {
		t.Fatalf("address the basket = %d: %s", code, body)
	}
	if code, body = ann.checkout(); code != http.StatusOK {
		t.Fatalf("checkout = %d: %s", code, body)
	}
	e.ok("orders/paid", e.paid(7400, ann.cart, 501, 2, "2026-12-30T10:00:00Z"))

	elsewhere := &buyer{e: e, bearer: e.signedIn("sub-ann")}
	_, listed := elsewhere.call(http.MethodGet, "/v1/store/orders", "")
	code, opened := elsewhere.order(ann.cart)
	if code != http.StatusOK {
		t.Fatalf("the shopper on another device = %d: %s", code, opened)
	}
	for what, got := range map[string]string{"confirmation": opened, "list": listed} {
		if !strings.Contains(got, "1 Quay St") || strings.Contains(got, "99 Old Road") || !strings.Contains(got, `"quantity":2`) {
			t.Errorf("%s shows the basket, not Shopify's order: %s", what, got)
		}
	}
	for _, other := range []*buyer{{e: e, bearer: e.signedIn("sub-bob")}, {e: e}} {
		if code, got := other.order(ann.cart); code != http.StatusNotFound {
			t.Errorf("someone else reads it: %d %s", code, got)
		}
	}
}
