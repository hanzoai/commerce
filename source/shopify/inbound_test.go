// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"hanzo.ai/commerce/models/collection"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
	"hanzo.ai/commerce/source/shopify/shopifytest"
)

func TestShopifyChangesArriveAndDoNotEcho(t *testing.T) {
	e := newShopEnv(t, hub.SyncBidirectional, hub.WriteKinds...)
	e.sell(50, 501, "TEE", 9)

	// The webhook says one location holds 2; the store's total is what counts.
	e.shop.Variant(501, func(v *shopifytest.Variant) { v.Stock, v.InventoryItemID = 5, 31 })
	for range 2 {
		e.ok("inventory_levels/update", map[string]any{"inventory_item_id": 31, "location_id": 1, "available": 2})
	}
	if got := e.variant("TEE").Inventory; got != 5 {
		t.Fatalf("stock = %d, want 5", got)
	}

	o := e.paid(7300, "", 501, 1, "2026-12-30T10:00:00Z")
	e.ok("orders/paid", o)
	one := func() *order.Order {
		rows := e.orders()
		if len(rows) != 1 {
			t.Fatalf("orders = %d", len(rows))
		}
		ord := order.New(e.db)
		if err := ord.GetById(rows[0].Id_); err != nil {
			t.Fatal(err)
		}
		return ord
	}

	refund := map[string]any{"id": 81, "order_id": 7300, "transactions": []any{
		map[string]any{"amount": "10.00", "kind": "refund", "status": "success"},
		map[string]any{"amount": "99.00", "kind": "refund", "status": "failure"},
	}}
	e.ok("refunds/create", refund)
	e.ok("refunds/create", refund)
	if got := one().Refunded; got != 1000 {
		t.Fatalf("refunded = %d, want 1000", got)
	}

	ship := map[string]any{"id": 91, "order_id": 7300, "status": "success", "tracking_company": "An Post", "tracking_number": "IE1"}
	e.ok("fulfillments/create", ship)
	e.ok("fulfillments/update", ship)
	if f := one().Fulfillment; len(f.Trackings) != 1 || f.Trackings[0].Number != "IE1" || f.Status != "tracked" {
		t.Fatalf("fulfilment = %+v", f)
	}
	ship["status"] = "cancelled"
	e.ok("fulfillments/update", ship)
	ship["status"] = "success"
	e.ok("fulfillments/create", ship) // the late create does not bring it back
	if f := one().Fulfillment; len(f.Trackings) != 0 {
		t.Fatalf("a cancelled shipment returned: %+v", f)
	}

	cancelled := e.paid(7300, "", 501, 1, "2026-12-30T12:00:00Z")
	cancelled["cancelled_at"] = "2026-12-30T12:00:00Z"
	e.ok("orders/cancelled", cancelled)
	e.ok("orders/updated", o) // stale
	if got := one(); got.Status != order.Cancelled || got.Refunded != 1000 || got.PaymentStatus != "paid" {
		t.Fatalf("order = %s %d %s", got.Status, got.Refunded, got.PaymentStatus)
	}

	// A refund or shipment for an order not held is left to the order's own payload.
	e.ok("refunds/create", map[string]any{"id": 82, "order_id": 1})
	if got := e.shop.Mutations(); len(got) != 0 {
		t.Fatalf("inbound changes came back as writes: %v", got)
	}
}

func TestAnOlderProductDoesNotReplaceANewerOne(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	e.sell(50, 501, "TEE", 9)
	p := func(price, at string) map[string]any {
		return map[string]any{"id": 50, "title": "TEE", "handle": "tee", "status": "active", "updated_at": at,
			"variants": []any{map[string]any{"id": 501, "title": "M", "sku": "TEE", "price": price}}}
	}
	e.ok("products/update", p("45.00", "2026-12-02T00:00:00Z"))
	e.ok("products/update", p("41.00", "2026-12-01T00:00:00Z"))
	if got := e.variant("TEE").Price; got != 4500 {
		t.Fatalf("price = %d, want 4500", got)
	}
}

func TestAForgedDeliveryChangesNothing(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	o := e.paid(7400, "", 501, 1, "2026-12-30T10:00:00Z")
	if code, _ := e.deliver(shopifytest.Delivery{Topic: "orders/paid", Payload: o, Secret: "not-the-secret"}); code != http.StatusUnauthorized {
		t.Fatalf("bad signature = %d", code)
	}
	if code, body := e.deliver(shopifytest.Delivery{Topic: "orders/paid", Payload: o, Shop: "other.myshopify.com"}); code != http.StatusOK || len(e.orders()) != 0 {
		t.Fatalf("another shop's name = %d: %s", code, body)
	}
	if code, _ := e.deliver(shopifytest.Delivery{Topic: "orders/paid", Payload: o, ID: "f3"}); code != http.StatusOK {
		t.Fatal("the real delivery")
	}
	forged := e.paid(7401, "", 501, 1, "2026-12-30T10:00:00Z")
	if code, body := e.deliver(shopifytest.Delivery{Topic: "orders/paid", Payload: forged, ID: "f3"}); code != http.StatusOK || len(e.orders()) != 1 {
		t.Fatalf("a replayed id = %d: %s", code, body)
	}
}

func TestAFailedDeliveryIsTakenAgain(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	if code, _ := e.deliver(shopifytest.Delivery{Topic: "products/create", ID: "r1", Payload: "not a product"}); code != http.StatusInternalServerError {
		t.Fatalf("broken delivery = %d", code)
	}
	good := map[string]any{"id": 50, "title": "TEE", "handle": "tee", "variants": []any{map[string]any{"id": 501, "sku": "TEE", "price": "1.00"}}}
	if code, body := e.deliver(shopifytest.Delivery{Topic: "products/create", ID: "r1", Payload: good}); code != http.StatusOK || len(body) == 0 {
		t.Fatalf("retry = %d: %s", code, body)
	}
	e.variant("TEE")
}

func TestAnotherOrgCannotReachThisStore(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	v := e.sell(50, 501, "TEE", 9)
	mine := e.basket("", 1, v)
	ctx := context.Background()

	_, rivalPub := newOrg(t, "rival")
	rival := &buyer{e: e, secret: mine.secret, cart: mine.cart}
	pub := e.pub
	e.pub = rivalPub
	if code, body := rival.checkout(); code == http.StatusOK {
		t.Fatalf("another store's key checks out this cart: %s", body)
	}
	e.pub = pub
	if _, err := hub.RegisterSource(ctx, hub.RegisterInput{OrgId: "rival", Provider: hub.ProviderShopify, Shop: roShop, SyncMode: hub.SyncIngestOnly}); err == nil {
		t.Fatal("another org claimed a proven shop")
	}
	// A claim nobody vouched for gets no app-signed delivery, and gives way.
	const later = "later.myshopify.com"
	if _, err := hub.RegisterSource(ctx, hub.RegisterInput{OrgId: "rival", Provider: hub.ProviderShopify, Shop: later, SyncMode: hub.SyncIngestOnly,
		Credentials: &hub.SourceCredentials{WebhookSecret: "rivals-own"}}); err != nil {
		t.Fatal(err)
	}
	o := e.paid(7500, "", 501, 1, "2026-12-30T10:00:00Z")
	if code, _ := e.deliver(shopifytest.Delivery{Topic: "orders/paid", Payload: o, Shop: later}); code != http.StatusOK {
		t.Fatal("delivery")
	}
	if code, _ := e.deliver(shopifytest.Delivery{Topic: "orders/paid", Payload: o, Secret: "rivals-own"}); code != http.StatusUnauthorized {
		t.Fatalf("a rival's secret signs for this store: %d", code)
	}
	rivalDB, _ := hub.OrgDB(ctx, "rival")
	rows := []*order.Order{}
	_, _ = order.Query(rivalDB).GetAll(&rows)
	if len(rows) != 0 || len(e.orders()) != 0 {
		t.Fatalf("orders: rival %d, here %d", len(rows), len(e.orders()))
	}
	if _, err := hub.RegisterSource(ctx, hub.RegisterInput{OrgId: roOrg, Provider: hub.ProviderShopify, Shop: later, SyncMode: hub.SyncIngestOnly, Proven: true}); err != nil {
		t.Fatalf("the proven owner is shut out: %v", err)
	}
}

func TestOnlyWhatIsSwitchedOnIsWritten(t *testing.T) {
	publish := func(t *testing.T, e *shopEnv) {
		eng := hub.NewEngine()
		eng.RegisterDriver(shopify.NewDriver(e.mock.Client()))
		ctx := context.Background()
		_, _, _ = eng.IngestProduct(ctx, roOrg, "", hub.CanonicalProduct{SKU: "NEW", Name: "New", Slug: "new", PriceCents: 100, Available: true, ManageStock: true, Inventory: 3})
		_, _ = eng.SetSKUInventory(ctx, roOrg, "", "NEW", 2)
		_, _, _ = eng.IngestCoupon(ctx, roOrg, "", hub.CanonicalCoupon{Code: "TEN", Amount: 10, Enabled: true})
		_ = eng.PublishFulfillment(ctx, roOrg, "", hub.CanonicalFulfillment{OrderExternalId: "1", TrackingNumber: "t"})
		_ = eng.PublishRefund(ctx, roOrg, "", hub.CanonicalRefund{OrderExternalId: "1", AmountCents: 100})
		_, _, _ = eng.IngestCustomer(ctx, roOrg, "", hub.CanonicalCustomer{Email: "a@b.ie", MarketingConsent: "subscribed"})
		_ = eng.PublishCampaignActivity(ctx, roOrg, "", hub.CanonicalCampaignActivity{CampaignId: "c", Title: "c"})
		_, _ = eng.ReconcileSource(ctx, roOrg, e.src.SourceId)
	}
	for name, tc := range map[string]struct {
		mode   string
		writes []string
		want   []string
	}{
		"ingest only":             {mode: hub.SyncIngestOnly, writes: hub.WriteKinds},
		"two-way, nothing on":     {mode: hub.SyncBidirectional},
		"products without prices": {mode: hub.SyncBidirectional, writes: []string{hub.WriteProducts}},
		"refunds only":            {mode: hub.SyncBidirectional, writes: []string{hub.WriteRefunds}, want: []string{"refundCreate"}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newShopEnv(t, tc.mode, tc.writes...)
			publish(t, e)
			got := e.shop.Mutations()
			if len(got)+len(tc.want) > 0 && !slices.Equal(got, tc.want) {
				t.Fatalf("writes = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReconcileReadsTheCatalog(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	e.shop.Add(shopifytest.Product{ID: 90, Title: "Pulled Tee", Handle: "pulled-tee",
		Variants: []shopifytest.Variant{{ID: 901, Title: "M", SKU: "TEE-M", Price: "30.00", Stock: 4}}})
	e.shop.Collect(shopifytest.Collection{ID: 7, Title: "Drop", Handle: "drop", Products: []int{90}})
	eng := hub.NewEngine()
	eng.RegisterDriver(shopify.NewDriver(e.mock.Client()))
	counts, err := eng.ReconcileSource(context.Background(), roOrg, e.src.SourceId)
	if err != nil || counts["pulled_products"] != 1 || counts["pulled_collections"] != 1 {
		t.Fatalf("reconcile = %v %v", counts, err)
	}
	v := e.variant("TEE-M")
	if ext, ok := hub.VariantExternalID(e.db, e.src.SourceId, v.Id()); !ok || ext != "901" || v.Inventory != 4 || v.Price != 3000 {
		t.Fatalf("pulled variant = %q %d %d", ext, v.Inventory, v.Price)
	}
	cols := []*collection.Collection{}
	_, _ = collection.Query(e.db).GetAll(&cols)
	if len(cols) != 1 || len(cols[0].ProductIds) != 1 || cols[0].ProductIds[0] != v.ProductId {
		t.Fatalf("collections = %+v", cols)
	}
	e.ok("collections/delete", map[string]any{"id": 7})
	_, _ = collection.Query(e.db).GetAll(&cols)
	if col := cols[len(cols)-1]; col.Published {
		t.Fatal("a deleted collection stays published")
	}
}

func TestAnExpiredTokenIsRenewed(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	ctx := context.Background()
	if err := hub.StoreToken(ctx, e.src, hub.SourceCredentials{AccessToken: "old", RefreshToken: "shprt_1", ExpiresAt: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	e.shop.Add(shopifytest.Product{ID: 50, Variants: []shopifytest.Variant{{ID: 501, Stock: 1, InventoryItemID: 31}}})
	e.ok("inventory_levels/update", map[string]any{"inventory_item_id": 31})
	src, _ := hub.GetSource(ctx, roOrg, e.src.SourceId)
	creds, err := hub.OpenCredentials(ctx, roOrg, src.SourceId, src.SealedCredential)
	if err != nil || creds.AccessToken != "shpat_double" || creds.RefreshToken != "shprt_double" {
		t.Fatalf("sealed = %v %v", creds, err)
	}
	if !slices.Equal(e.shop.Grants(), []string{"refresh_token"}) {
		t.Fatalf("grants = %v", e.shop.Grants())
	}
}
