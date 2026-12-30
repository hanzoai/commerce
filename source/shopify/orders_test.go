// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	productionApi "hanzo.ai/commerce/api/production"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/util/permission"

	fulfillmentApi "hanzo.ai/commerce/api/fulfillment"
)

// Commerce neither produces nor ships a Shopify test order or a cancelled one,
// and working on a Shopify order never writes a second record of it.
func TestShippingRefusesShopifyTestAndCancelledOrders(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	e.sell(50, 501, "TEE", 9)
	v1 := e.app.Group("/v1")
	productionApi.Route(v1, middleware.TokenRequired())
	fulfillmentApi.Route(v1, middleware.TokenRequired())
	admin := e.org.AddToken("admin", permission.Admin)
	if err := e.org.Update(); err != nil {
		t.Fatal(err)
	}
	test := e.paid(7800, "", 501, 1, "2026-12-30T10:00:00Z")
	test["test"] = true
	e.ok("orders/paid", test)
	gone := e.paid(7801, "", 501, 1, "2026-12-30T10:00:00Z")
	gone["cancelled_at"] = "2026-12-30T10:05:00Z"
	e.ok("orders/cancelled", gone)

	rows := e.orders()
	if len(rows) != 2 {
		t.Fatalf("orders = %d", len(rows))
	}
	for _, row := range rows {
		for _, path := range []string{"/v1/production/orders/%s/jobs", "/v1/fulfillment/orders/%s/shipments"} {
			req := httptest.NewRequest(http.MethodPost, fmt.Sprintf(path, row.Id_), strings.NewReader(`{"items":[{"lineIndex":0,"quantity":1}]}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+admin)
			if code, body := e.do(req); code != http.StatusConflict {
				t.Errorf("POST "+path+" = %d: %s", row.Id_, code, body)
			}
		}
		o := order.New(e.db)
		if err := o.GetById(row.Id_); err != nil {
			t.Fatal(err)
		}
		o.Company = "touched"
		if err := o.Put(); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(e.orders()); got != 2 {
		t.Fatalf("working on an order wrote another: %d orders", got)
	}
}
