// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	orderApi "hanzo.ai/commerce/api/order"
	storeApi "hanzo.ai/commerce/api/store"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/util/permission"
)

// sold is a shop with one real order and one Shopify test order, and the
// merchant's order routes.
func sold(t *testing.T) (*shopEnv, *order.Order, func(string) (int, string)) {
	t.Helper()
	e := newShopEnv(t, hub.SyncIngestOnly)
	e.sell(50, 501, "TEE", 9)
	v1 := e.app.Group("/v1")
	orderApi.Route(v1, middleware.TokenRequired())
	admin := e.org.AddToken("admin", permission.Admin)
	if err := e.org.Update(); err != nil {
		t.Fatal(err)
	}
	e.ok("orders/paid", e.paid(7900, "", 501, 1, "2026-12-30T10:00:00Z"))
	o := e.paid(7901, "", 501, 1, "2026-12-30T10:00:00Z")
	o["test"] = true
	e.ok("orders/paid", o)
	var test *order.Order
	for _, row := range e.orders() {
		held := order.New(e.db)
		if err := held.Get(e.db.NewKey(held.Kind(), row.Id_, 0, nil)); err != nil {
			t.Fatal(err)
		}
		if held.Test {
			test = held
		}
	}
	if test == nil {
		t.Fatal("no test order recorded")
	}
	return e, test, func(path string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+admin)
		return e.do(req)
	}
}

func TestATestOrderIsListedMarkedAndNotCounted(t *testing.T) {
	_, _, get := sold(t)
	code, body := get("/v1/order?display=50&page=1")
	var page struct {
		Count  int `json:"count"`
		Models []struct {
			Test bool `json:"test"`
		} `json:"models"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &page) != nil {
		t.Fatalf("list = %d: %s", code, body)
	}
	if page.Count != 1 || len(page.Models) != 2 || page.Models[0].Test == page.Models[1].Test {
		t.Fatalf("count %d over %+v", page.Count, page.Models)
	}
}

// An affiliate is paid from the fee and referral records a native capture makes
// (which skips test orders). An order from Shopify makes neither.
func TestATestOrderEarnsNoAffiliate(t *testing.T) {
	e, _, _ := sold(t)
	for _, kind := range []string{"fee", "referral"} {
		rows := []map[string]any{}
		if _, err := e.db.Query(kind).GetAll(&rows); err != nil || len(rows) != 0 {
			t.Fatalf("%s records = %d %v", kind, len(rows), err)
		}
	}
}

func TestATestOrderSendsNoEmail(t *testing.T) {
	e, test, get := sold(t)
	for _, what := range []string{"sendorderconfirmation", "sendrefundconfirmation", "sendfulfillmentconfirmation"} {
		if code, body := get("/v1/order/" + test.Id_ + "/" + what); code != http.StatusConflict || !strings.Contains(body, "test order") {
			t.Fatalf("%s = %d: %s", what, code, body)
		}
	}
	// Neither order queued mail for the recurring sweep.
	prev := storeApi.SendOrderMail
	defer func() { storeApi.SendOrderMail = prev }()
	mails := 0
	storeApi.SendOrderMail = func(context.Context, string, string, string) error { mails++; return nil }
	if n, err := storeApi.SendApprovedMessagesAt(context.Background(), e.org, time.Now()); err != nil || n != 0 || mails != 0 {
		t.Fatalf("sweep sent %d (%d) %v", n, mails, err)
	}
}

func TestTheBuyerSeesATestOrderMarked(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	v := e.sell(50, 501, "TEE", 9)
	b := e.basket("", 1, v)
	if code, body := b.checkout(); code != http.StatusOK {
		t.Fatalf("checkout = %d: %s", code, body)
	}
	o := e.paid(7902, b.cart, 501, 1, "2026-12-30T10:00:00Z")
	o["test"] = true
	e.ok("orders/paid", o)
	if code, body := b.order(b.cart); code != http.StatusOK || !strings.Contains(body, `"test":true`) {
		t.Fatalf("the buyer's order = %d: %s", code, body)
	}
}
