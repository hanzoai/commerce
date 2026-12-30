// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"hanzo.ai/commerce/models/coupon"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
	"hanzo.ai/commerce/source/shopify/shopifytest"
)

// writer is a shop with every write on, and an engine that writes to it.
func writer(t *testing.T) (*shopEnv, *hub.Engine) {
	t.Helper()
	e := newShopEnv(t, hub.SyncBidirectional, hub.WriteKinds...)
	eng := hub.NewEngine()
	eng.RegisterDriver(shopify.NewDriver(e.net.Client()))
	return e, eng
}

func TestStockIsSetAtTheChosenLocationOnly(t *testing.T) {
	e, eng := writer(t)
	ctx := context.Background()
	e.sell(50, 501, "TEE", 9)
	e.shop.Change(func(d *shopifytest.Data) { d.Locations = []int{11, 22} })
	e.shop.Variant(501, func(v *shopifytest.Variant) { v.InventoryItemID, v.Stock, v.Levels = 31, 9, map[int]int{11: 4, 22: 5} })

	// Two locations and none chosen: nothing is written.
	_, _ = eng.SetSKUInventory(ctx, roOrg, "", "TEE", 7)
	if e.shop.Count("inventorySetQuantities") != 0 {
		t.Fatal("stock was written with no location chosen")
	}
	if src, _ := hub.GetSource(ctx, roOrg, e.src.SourceId); !strings.Contains(src.LastError, "location") {
		t.Fatalf("the refusal is not recorded: %q", src.LastError)
	}
	if err := hub.Update(ctx, roOrg, e.src.SourceId, func(s *hub.StoreSource) { s.ExternalLocationId = "22" }); err != nil {
		t.Fatal(err)
	}
	// The total is to be 6: location 11 keeps its 4, location 22 gets 2.
	_, _ = eng.SetSKUInventory(ctx, roOrg, "", "TEE", 6)
	if e.shop.Level(501, 11) != 4 || e.shop.Level(501, 22) != 2 {
		t.Fatalf("levels = %d, %d", e.shop.Level(501, 11), e.shop.Level(501, 22))
	}
	// A variant the store never had is not written.
	before := e.shop.Count("inventorySetQuantities")
	e.local("HOMEMADE")
	_, _ = eng.SetSKUInventory(ctx, roOrg, "", "HOMEMADE", 3)
	if e.shop.Count("inventorySetQuantities") != before {
		t.Fatal("a variant Shopify never had was written")
	}
}

func TestAShipmentIsRecordedAgainstFulfilmentOrders(t *testing.T) {
	e, eng := writer(t)
	ctx := context.Background()
	e.sell(50, 501, "TEE", 9)
	e.shop.AddOrder(shopifytest.Order{ID: 7, Lines: []shopifytest.Line{{Variant: 501, Quantity: 3}}})
	ship := func(number string, lines ...hub.SKUQuantity) error {
		return eng.PublishFulfillment(ctx, roOrg, "", hub.CanonicalFulfillment{OrderExternalId: "7", Carrier: "An Post",
			TrackingNumber: number, TrackingURL: "https://t.example/" + number, NotifyCustomer: true, Lines: lines})
	}
	if err := ship("A", hub.SKUQuantity{SKU: "TEE", Quantity: 2}); err != nil {
		t.Fatal(err)
	}
	if err := ship("A", hub.SKUQuantity{SKU: "TEE", Quantity: 2}); err != nil { // the same shipment again
		t.Fatal(err)
	}
	if err := ship("B", hub.SKUQuantity{SKU: "TEE", Quantity: 2}); err == nil {
		t.Fatal("more was shipped than is left")
	}
	if err := ship("C"); err != nil { // the rest
		t.Fatal(err)
	}
	want := []shopifytest.Shipment{{Company: "An Post", Number: "A", URL: "https://t.example/A", Notify: true}, {Company: "An Post", Number: "C", URL: "https://t.example/C", Notify: true}}
	if !slices.Equal(e.shop.Shipments, want) || e.shop.Order(7).Shipped[501] != 3 {
		t.Fatalf("shipments = %+v, shipped %d", e.shop.Shipments, e.shop.Order(7).Shipped[501])
	}
}

func TestARefundNeverExceedsWhatShopifySays(t *testing.T) {
	e, eng := writer(t)
	ctx := context.Background()
	e.sell(50, 501, "TEE", 9) // 40.00 each, plus 10.00 shipping
	e.shop.AddOrder(shopifytest.Order{ID: 7, Lines: []shopifytest.Line{{Variant: 501, Quantity: 2}}})
	refund := func(r hub.CanonicalRefund) error {
		r.OrderExternalId, r.Currency = "7", "EUR"
		return eng.PublishRefund(ctx, roOrg, "", r)
	}
	if err := refund(hub.CanonicalRefund{AmountCents: 9001}); err == nil || !strings.Contains(err.Error(), "90.00 is refundable") {
		t.Fatalf("over-refund = %v", err)
	}
	// One unit, back into stock, at what Shopify says it is worth.
	if err := refund(hub.CanonicalRefund{Lines: []hub.SKUQuantity{{SKU: "TEE", Quantity: 1}}, Restock: true}); err != nil {
		t.Fatal(err)
	}
	if err := refund(hub.CanonicalRefund{Lines: []hub.SKUQuantity{{SKU: "TEE", Quantity: 2}}}); err == nil {
		t.Fatal("more units were refunded than remain")
	}
	if err := refund(hub.CanonicalRefund{Full: true}); err != nil {
		t.Fatal(err)
	}
	got := e.shop.Refunds
	if len(got) != 2 || got[0].Cents != 4000 || !slices.Equal(got[0].Lines, []string{"501 x 1 CANCEL"}) ||
		got[1].Cents != 5000 || !slices.Equal(got[1].Lines, []string{"501 x 1 NO_RESTOCK"}) {
		t.Fatalf("refunds = %+v", got)
	}
}

func TestAProductWriteChangesOnlyWhatItNames(t *testing.T) {
	e, eng := writer(t)
	ctx := context.Background()
	e.shop.Add(shopifytest.Product{ID: 50, Title: "Tee", Handle: "tee", Variants: []shopifytest.Variant{
		{ID: 501, Title: "M", SKU: "TEE-M", Price: "40.00"}, {ID: 502, Title: "L", SKU: "TEE-L", Price: "42.00"}}})
	e.ok("products/create", e.shop.ProductPayload(50))
	id := e.variant("TEE-M").ProductId
	// Commerce knows one of the two variants by now as changed.
	_, _, err := eng.IngestProduct(ctx, roOrg, "", hub.CanonicalProduct{CanonicalId: id, Slug: "tee", SKU: "TEE-M", Name: "Tee, washed",
		Currency: "EUR", PriceCents: 4500, Available: true, Variants: []hub.CanonicalVariant{{SKU: "TEE-M", Name: "M", PriceCents: 4500, Available: true}}})
	if err != nil {
		t.Fatal(err)
	}
	p := e.shop.Products()[0]
	if p.Title != "Tee, washed" || len(p.Variants) != 2 || p.Variants[0].Price != "45.00" || p.Variants[1].Price != "42.00" {
		t.Fatalf("product = %+v", p)
	}
	if e.shop.Count("productSet") != 0 {
		t.Fatal("an existing product was replaced")
	}
	// A product of commerce's own is created, and known by its variants after.
	_, _, err = eng.IngestProduct(ctx, roOrg, "", hub.CanonicalProduct{Slug: "cap", SKU: "CAP", Name: "Cap", Currency: "EUR", PriceCents: 2000, Available: true,
		Variants: []hub.CanonicalVariant{{SKU: "CAP", Name: "One size", PriceCents: 2000, Available: true}}})
	if err != nil {
		t.Fatal(err)
	}
	made := product.New(e.db)
	rows := []*product.Product{}
	_, _ = e.db.Query("product").Filter("SKU=", "CAP").GetAll(&rows)
	if len(rows) != 1 || made.GetById(rows[0].Id_) != nil || len(e.shop.Products()) != 2 {
		t.Fatalf("created = %d in commerce, %d in the store", len(rows), len(e.shop.Products()))
	}
	if _, ok := hub.VariantExternalID(e.db, e.src.SourceId, e.variant("CAP").Id()); !ok {
		t.Fatal("the created variant is not mapped")
	}
}

func TestDiscountCodesGoBothWays(t *testing.T) {
	e, eng := writer(t)
	ctx := context.Background()
	mine := hub.CanonicalCoupon{Code: "TEN", Type: "percent", Amount: 10, Enabled: true}
	if _, _, err := eng.IngestCoupon(ctx, roOrg, "", mine); err != nil {
		t.Fatal(err)
	}
	made := e.shop.Discounts()
	if len(made) != 1 || made[0].Code != "TEN" || made[0].Percentage != 0.1 {
		t.Fatalf("created = %+v", made)
	}
	mine.Enabled = false
	if _, _, err := eng.IngestCoupon(ctx, roOrg, "", mine); err != nil {
		t.Fatal(err)
	}
	if !e.shop.Discounts()[0].Disabled || e.shop.Count("discountCodeDeactivate") != 1 {
		t.Fatalf("disabled = %+v", e.shop.Discounts())
	}

	// A code made in Shopify is known to the storefront.
	e.shop.Change(func(d *shopifytest.Data) {
		d.Discounts = append(d.Discounts, shopifytest.Discount{ID: 5, Code: "SPRING", Title: "Spring", Amount: "5.00"})
	})
	at := map[string]any{"admin_graphql_api_id": "gid://shopify/DiscountCodeNode/5"}
	e.ok("discounts/create", at)
	code := func() *coupon.Coupon {
		rows := []*coupon.Coupon{}
		_, _ = e.db.Query("coupon").Filter("Code_=", "SPRING").GetAll(&rows)
		if len(rows) != 1 {
			t.Fatalf("codes = %d", len(rows))
		}
		c := coupon.New(e.db)
		if err := c.GetById(rows[0].Id_); err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c := code(); c.Amount != 500 || !c.Enabled {
		t.Fatalf("imported = %+v", c)
	}
	e.ok("discounts/delete", at)
	if code().Enabled {
		t.Fatal("a deleted code stays usable")
	}
	if e.shop.Count("discountCodeBasicCreate") != 1 {
		t.Fatal("an inbound code went back out")
	}
}

// Shopify owns orders: nothing here can make or edit one.
func TestNoCodePathCreatesAnOrder(t *testing.T) {
	err := filepath.WalkDir("..", func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, banned := range []string{"orderCreate", "draftOrder", "orderEdit", "orderUpdate("} {
			if strings.Contains(string(src), banned) {
				t.Errorf("%s writes orders: %s", path, banned)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
