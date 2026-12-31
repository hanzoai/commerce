// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"testing"
	"time"

	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify/shopifytest"
)

// Shopify's erasure requests reach every organization that has held the shop,
// not only the one holding it now.
func TestErasureReachesPastHolders(t *testing.T) {
	for _, topic := range []string{"customers/redact", "shop/redact"} {
		t.Run(topic, func(t *testing.T) {
			e := newShopEnv(t, hub.SyncIngestOnly)
			ctx := context.Background()
			e.ok("orders/paid", e.shop.Payload(shopifytest.Order{ID: 4001, Email: "ada@example.ie", Customer: 4, Updated: time.Now()}))
			named := func() int {
				rows := []*order.Order{}
				if _, err := order.Query(e.db).GetAll(&rows); err != nil {
					t.Fatal(err)
				}
				n := 0
				for _, o := range rows {
					if o.Email == "ada@example.ie" {
						n++
					}
				}
				return n
			}
			if named() != 1 {
				t.Fatalf("held %d", named())
			}
			if err := hub.DisconnectSource(ctx, roOrg, e.src.SourceId, hub.StatusDisconnected); err != nil {
				t.Fatal(err)
			}
			if _, err := hub.RegisterSource(ctx, hub.RegisterInput{OrgId: "othercorp", Provider: hub.ProviderShopify, Shop: roShop,
				SyncMode: hub.SyncIngestOnly, Proven: true, Credentials: &hub.SourceCredentials{AccessToken: "shpat_other"}}); err != nil {
				t.Fatal(err)
			}
			e.ok(topic, map[string]any{"shop_domain": roShop, "customer": map[string]any{"id": 4, "email": "ada@example.ie"}, "orders_to_redact": []any{4001}})
			if named() != 0 {
				t.Fatal("the old organization still holds the customer's data")
			}
		})
	}
}
