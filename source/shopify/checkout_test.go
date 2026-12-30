// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hanzo.ai/commerce/checkout/retail"
	"hanzo.ai/commerce/models/cart"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
	"hanzo.ai/commerce/source/shopify/shopifytest"
)

func TestBasketBecomesAShopifyCheckout(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	v := e.sell(50, 501, "TEE", 9)
	b := e.basket("", 2, v)

	code, body := b.checkout()
	var r struct {
		CheckoutURL string `json:"checkoutUrl"`
		SessionID   string `json:"sessionId"`
	}
	_ = json.Unmarshal([]byte(body), &r)
	if code != http.StatusOK || !strings.HasPrefix(r.CheckoutURL, "https://"+roShop+"/cart/c/") || r.SessionID != b.cart {
		t.Fatalf("checkout = %d: %s", code, body)
	}
	if len(e.shop.Carts()) != 1 {
		t.Fatalf("Shopify carts = %d", len(e.shop.Carts()))
	}
	c := e.shop.Carts()[0]
	if len(c.Lines) != 1 || c.Lines[0] != (shopifytest.Line{Variant: 501, Quantity: 2}) {
		t.Fatalf("lines = %s", c.Raw)
	}
	if len(c.Attributes) != 1 || c.Attributes[shopify.CartAttribute] != b.cart {
		t.Fatalf("only the cart id travels: %s", c.Raw)
	}
	if strings.Contains(c.Raw, "price") || strings.Contains(c.Raw, "amount") {
		t.Fatalf("commerce sent an amount: %s", c.Raw)
	}
	if c.Email != "buyer@example.ie" || c.BuyerIP != "203.0.113.7" || c.Token != "" {
		t.Fatalf("buyer = %q ip %q token %q", c.Email, c.BuyerIP, c.Token)
	}
	if got := e.shop.Mutations(); len(got) != 0 {
		t.Fatalf("an ingest-only store was written: %v", got)
	}
	// Knowing the cart id is not enough: the server wants the cart's secret.
	for name, secret := range map[string]string{"none": "", "another cart's": e.basket("", 1, v).secret} {
		if code, body := (&buyer{e: e, cart: b.cart, secret: secret}).checkout(); code != http.StatusNotFound {
			t.Fatalf("secret %s: a stranger checks the cart out: %d %s", name, code, body)
		}
	}
	if len(e.shop.Carts()) != 1 {
		t.Fatalf("a stranger made a Shopify cart: %d", len(e.shop.Carts()))
	}
}

func TestARefusedLineFailsTheHandOffAndNamesIt(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	tee := e.sell(50, 501, "TEE", 9)
	cap_ := e.sell(60, 601, "CAP", 9)

	change := func(f func(*shopifytest.Variant)) func() {
		return func() { e.shop.Variant(601, f) }
	}
	for name, tc := range map[string]struct {
		set   func()
		extra string
		calls int
	}{
		"no Shopify variant": {set: func() {}, extra: e.local("HOMEMADE"), calls: 0},
		"Shopify refuses it": {set: change(func(v *shopifytest.Variant) { v.Refused = true }), extra: cap_, calls: 1},
		"sold out":           {set: change(func(v *shopifytest.Variant) { v.Stock = 0 }), extra: cap_, calls: 1},
		"not enough":         {set: change(func(v *shopifytest.Variant) { v.Stock = 1 }), extra: cap_, calls: 1},
	} {
		change(func(v *shopifytest.Variant) { v.Refused, v.Stock = false, 9 })()
		before := len(e.shop.Carts())
		tc.set()
		b := e.basket("", 2, tee, tc.extra)
		code, body := b.checkout()
		if code != http.StatusConflict || !strings.Contains(body, tc.extra) || strings.Contains(body, "checkoutUrl") {
			t.Fatalf("%s: checkout = %d: %s", name, code, body)
		}
		if got := len(e.shop.Carts()) - before; got != tc.calls {
			t.Fatalf("%s: Shopify carts = %d, want %d", name, got, tc.calls)
		}
		// Nothing was kept: a payment naming this cart finds no hand-off.
		if h, err := hub.GetHandoff(e.db, e.src.SourceId, b.cart); err != nil || h != nil {
			t.Fatalf("%s: a refused hand-off was recorded: %+v %v", name, h, err)
		}
	}
}

func TestAPaidOrderFinishesItsCartOnce(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	v := e.sell(50, 501, "TEE", 9)
	b := e.basket("", 1, v)
	if code, body := b.order(b.cart); code != http.StatusNotFound {
		t.Fatalf("before checkout = %d: %s", code, body)
	}
	if code, body := b.checkout(); code != http.StatusOK {
		t.Fatalf("checkout = %d: %s", code, body)
	}
	if code, body := b.order(b.cart); code != http.StatusAccepted || !strings.Contains(body, `"pending"`) {
		t.Fatalf("while away = %d: %s", code, body)
	}

	// orders/updated first, still pending; then paid, the same delivery twice,
	// the same order again under a new id, and the stale pending one again.
	pending := e.paid(7001, b.cart, 501, 1, "2026-12-30T10:00:00Z")
	pending["financial_status"] = "pending"
	e.ok("orders/updated", pending)
	if code, _ := b.order(b.cart); code != http.StatusAccepted {
		t.Fatalf("an unpaid order reads as %d", code)
	}
	done := e.paid(7001, b.cart, 501, 1, "2026-12-30T10:00:05Z")
	for _, id := range []string{"p1", "p1", "p2"} {
		if code, body := e.deliver(shopifytest.Delivery{Topic: "orders/paid", ID: id, Payload: done}); code != http.StatusOK {
			t.Fatalf("orders/paid = %d: %s", code, body)
		}
	}
	e.ok("orders/updated", pending)

	rows := e.orders()
	if len(rows) != 1 || rows[0].PaymentStatus != "paid" || rows[0].CartId != b.cart {
		t.Fatalf("orders = %d %+v", len(rows), rows)
	}
	car := cart.New(e.db)
	if err := car.Get(e.db.NewKey(car.Kind(), b.cart, 0, nil)); err != nil || car.Status != cart.Ordered || car.OrderId != rows[0].Id_ {
		t.Fatalf("cart = %s %q %v", car.Status, car.OrderId, err)
	}
	for _, id := range []string{b.cart, rows[0].Id_} {
		code, body := b.order(id)
		if code != http.StatusOK || !strings.Contains(body, `"total":50`) || !strings.Contains(body, "1 Quay St") {
			t.Fatalf("order by %s = %d: %s", id, code, body)
		}
	}
	if code, _ := (&buyer{e: e}).order(b.cart); code != http.StatusNotFound {
		t.Fatalf("a stranger reads the order: %d", code)
	}
	if code, body := b.checkout(); code != http.StatusConflict {
		t.Fatalf("a paid cart checks out again: %d %s", code, body)
	}
}

func TestAThemeOrderIsStillAnOrder(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	e.sell(50, 501, "TEE", 9)
	e.ok("orders/paid", e.paid(7100, "", 501, 1, "2026-12-30T10:00:00Z"))
	e.ok("orders/paid", e.paid(7101, "cart_nobody", 501, 1, "2026-12-30T10:00:00Z"))
	rows := e.orders()
	if len(rows) != 2 || rows[0].CartId != "" || rows[1].CartId != "" || rows[0].UserId != "" {
		t.Fatalf("orders = %+v", rows)
	}
	if got := e.variant("TEE").Inventory; got != 9 {
		t.Fatalf("an order moved Shopify's stock: %d", got)
	}
}

func TestTheShopperWhoStartedCheckoutOwnsTheOrder(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	v := e.sell(50, 501, "TEE", 9)
	ann, bob := e.signedIn("sub-ann"), e.signedIn("sub-bob")
	a := e.basket(ann, 1, v)
	if code, body := a.checkout(); code != http.StatusOK {
		t.Fatalf("ann checks out = %d: %s", code, body)
	}
	if strings.Contains(e.shop.Carts()[0].Raw, "sub-ann") {
		t.Fatalf("the shopper's identity travelled to Shopify: %s", e.shop.Carts()[0].Raw)
	}
	b := e.basket(bob, 1, v)
	if code, body := b.checkout(); code != http.StatusOK {
		t.Fatalf("bob checks out = %d: %s", code, body)
	}
	e.ok("orders/paid", e.paid(7200, a.cart, 501, 1, "2026-12-30T10:00:00Z"))
	// The attribute is rewritten in Shopify to name bob's cart.
	e.ok("orders/updated", e.paid(7200, b.cart, 501, 1, "2026-12-30T11:00:00Z"))

	rows := e.orders()
	if len(rows) != 1 || rows[0].CartId != a.cart || rows[0].UserId != "sub-ann" {
		t.Fatalf("orders = %+v", rows)
	}
	if code, body := a.order(a.cart); code != http.StatusOK {
		t.Fatalf("ann reads her order = %d: %s", code, body)
	}
	if code, _ := b.order(b.cart); code != http.StatusAccepted {
		t.Fatalf("bob's cart became an order: %d", code)
	}
}

func TestNoNativePaymentForAShopifyStore(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	v := e.sell(50, 501, "TEE", 9)
	e.org.NativeCheckout = "test"
	if err := e.org.Update(); err != nil {
		t.Fatal(err)
	}
	refused := func(when string) {
		b := e.basket("", 1, v)
		for path, body := range map[string]string{
			"/v1/store/carts/" + b.cart + "/complete": `{"payment_method_id":"pm_card_visa"}`,
		} {
			if code, got := b.call(http.MethodPost, path, body); code != http.StatusForbidden {
				t.Fatalf("%s: POST %s = %d: %s", when, path, code, got)
			}
		}
		code, got := b.call(http.MethodPost, "/v1/store/payment-collections", `{"cart_id":"`+b.cart+`"}`)
		var pc struct {
			PaymentCollection struct {
				ID string `json:"id"`
			} `json:"payment_collection"`
		}
		_ = json.Unmarshal([]byte(got), &pc)
		if code == http.StatusOK {
			code, got = b.call(http.MethodPost, "/v1/store/payment-collections/"+pc.PaymentCollection.ID+"/payment-sessions", `{"provider_id":"pp_stripe_stripe"}`)
			if code != http.StatusForbidden {
				t.Fatalf("%s: payment session = %d: %s", when, code, got)
			}
		}
		if len(e.orders()) != 0 {
			t.Fatalf("%s: an order was made", when)
		}
	}
	refused("connected")
	// The old money routes are not registered at all.
	for _, path := range []string{"/v1/checkout/confirm/o1", "/v1/checkout/cancel/o1", "/v1/checkout/paypal", "/v1/checkout/wire/credit", "/v1/checkout/charge", "/v1/store/s1/charge"} {
		if code, got := e.do(httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))); code != http.StatusNotFound {
			t.Fatalf("POST %s = %d: %s", path, code, got)
		}
	}
	// Nor does the library checkout the agent protocols use take a payment.
	if _, err := (&retail.Service{}).PlaceOrder(context.Background(), e.org, retail.PlaceIn{}); !errors.Is(err, retail.ErrSoldElsewhere) {
		t.Fatalf("retail PlaceOrder = %v", err)
	}
	// A provider hint does not choose another way to pay.
	b := e.basket("", 1, v)
	code, got := b.call(http.MethodPost, "/v1/checkout/sessions", `{"cartId":"`+b.cart+`","providerHint":"wire"}`)
	if code != http.StatusOK || !strings.Contains(got, "/cart/c/") {
		t.Fatalf("wire hint = %d: %s", code, got)
	}
	// Uninstalling the app stops checkout; it does not turn payments on here.
	// The topic is not signed: a signed body about something else destroys nothing.
	for _, topic := range []string{"app/uninstalled", "shop/redact"} {
		e.ok(topic, map[string]any{"id": 1})
	}
	if src, _ := hub.GetSource(context.Background(), roOrg, e.src.SourceId); src.Status != hub.StatusActive {
		t.Fatalf("a forged topic disconnected the store: %s", src.Status)
	}
	e.ok("app/uninstalled", map[string]any{"myshopify_domain": roShop})
	refused("uninstalled")
	if code, got := b.checkout(); code != http.StatusServiceUnavailable {
		t.Fatalf("checkout after uninstall = %d: %s", code, got)
	}
	if err := hub.DisconnectSource(context.Background(), roOrg, e.src.SourceId, hub.StatusDisconnected); err != nil {
		t.Fatal(err)
	}
	// Disconnecting stops checkout; it does not reopen another way to pay.
	refused("disconnected")
	if code, got := b.checkout(); code != http.StatusServiceUnavailable {
		t.Fatalf("checkout after disconnect = %d: %s", code, got)
	}
	if err := hub.ReleaseCheckout(context.Background(), roOrg, e.src.SourceId); err != nil {
		t.Fatal(err)
	}
	if sellers, err := hub.ShopifySellers(context.Background(), roOrg); err != nil || len(sellers) != 0 {
		t.Fatalf("staff choosing releases the store: %v %v", sellers, err)
	}
}

// Raising a paid order in Shopify collects nothing by itself.
func TestAnEditedShopifyOrderKeepsWhatWasPaid(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	e.sell(50, 501, "TEE", 9)
	e.ok("orders/paid", e.paid(7950, "", 501, 1, "2026-12-30T10:00:00Z"))
	raised := e.paid(7950, "", 501, 2, "2026-12-30T11:00:00Z")
	raised["financial_status"] = "partially_paid"
	e.ok("orders/updated", raised)
	rows := e.orders()
	if len(rows) != 1 || rows[0].Total != 9000 || rows[0].Paid != 5000 {
		t.Fatalf("total %d paid %d", rows[0].Total, rows[0].Paid)
	}
}
