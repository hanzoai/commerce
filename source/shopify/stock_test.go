// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"strings"
	"testing"

	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify/shopifytest"
)

// A stock report changes a variant's count and nothing else: its finish is still
// offered after it sells.
func TestAStockReportKeepsAVariantsOptions(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	e.shop.Add(shopifytest.Product{ID: 70, Title: "Bonnet", Handle: "bonnet", UpdatedAt: "2026-12-01T00:00:00Z", Options: []string{"Finish"},
		Variants: []shopifytest.Variant{
			{ID: 701, Title: "Gloss", SKU: "BN", Price: "40.00", Stock: 9, InventoryItemID: 7001, Values: []string{"Gloss"}},
			{ID: 702, Title: "Matte", SKU: "BN-M", Price: "45.00", Stock: 9, InventoryItemID: 7002, Values: []string{"Matte"}},
		}})
	e.ok("products/create", e.shop.ProductPayload(70))
	if got := e.variant("BN").Options; len(got) != 1 {
		t.Fatalf("imported options = %+v", got)
	}
	e.shop.Variant(701, func(v *shopifytest.Variant) { v.Stock = 8 })
	e.ok("inventory_levels/update", map[string]any{"inventory_item_id": 7001, "location_id": 1, "available": 8})
	v := e.variant("BN")
	if v.Inventory != 8 || len(v.Options) != 1 || !strings.EqualFold(v.Options[0].Value, "Gloss") {
		t.Fatalf("after a stock report: count %d, options %+v", v.Inventory, v.Options)
	}
	p := product.New(e.db)
	if err := p.GetById(v.ProductId); err != nil || len(p.Options) != 1 {
		t.Fatalf("the product lost its options: %v %+v", err, p.Options)
	}
}
