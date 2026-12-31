// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
	"hanzo.ai/commerce/source/shopify/shopifytest"
)

// history gives the shop a catalog, a customer and orders it already had.
func history(e *shopEnv, orders int) {
	e.shop.Add(shopifytest.Product{ID: 50, Title: "Tee", Handle: "tee", Variants: []shopifytest.Variant{
		{ID: 501, Title: "M", SKU: "TEE", Price: "40.00", Stock: 9, InventoryItemID: 31}}})
	e.shop.Change(func(d *shopifytest.Data) {
		d.Customers = []shopifytest.Customer{{ID: 4, Email: "ada@example.ie", FirstName: "Ada", LastName: "Byrne"}}
	})
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i := range orders {
		e.shop.AddOrder(shopifytest.Order{ID: 1000 + i, Email: "ada@example.ie", Customer: 4, Updated: at,
			Lines: []shopifytest.Line{{Variant: 501, Quantity: 1}}})
	}
}

func reader(t testing.TB, e *shopEnv) (*hub.Engine, *shopify.Driver, func() (map[string]int, error)) {
	eng := hub.NewEngine()
	drv := shopify.NewDriver(e.net.Client())
	drv.Sleep = func(time.Duration) {}
	eng.RegisterDriver(drv)
	return eng, drv, func() (map[string]int, error) {
		return eng.ReconcileSource(context.Background(), roOrg, e.src.SourceId)
	}
}

func (e *shopEnv) source() *hub.StoreSource {
	s, err := hub.GetSource(context.Background(), roOrg, e.src.SourceId)
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

func TestConnectingBringsInTheHistory(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	history(e, 3)
	e.shop.BulkPolls = 2
	// One of them is also delivered while the import runs.
	e.ok("orders/paid", e.shop.Payload(shopifytest.Order{ID: 1001, Updated: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		Lines: []shopifytest.Line{{Variant: 501, Quantity: 1}}}))

	// Interrupted while Shopify is still preparing the customers.
	_, drv, run := reader(t, e)
	ctx, cancel := context.WithCancel(context.Background())
	drv.Sleep = func(time.Duration) { cancel() }
	eng := hub.NewEngine()
	eng.RegisterDriver(drv)
	if _, err := eng.ReconcileSource(ctx, roOrg, e.src.SourceId); err == nil {
		t.Fatal("an interrupted import reported success")
	}
	if s := e.source(); s.ImportStage != "customers" || s.ImportBulkId == "" {
		t.Fatalf("place kept = %q %q", s.ImportStage, s.ImportBulkId)
	}
	drv.Sleep = func(time.Duration) {}

	// Carried on: the same bulk operation, then orders.
	e.shop.Throttle = 2
	var waited []time.Duration
	drv.Sleep = func(d time.Duration) { waited = append(waited, d) }
	counts, err := run()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(waited, 2*time.Second) {
		t.Fatalf("throttle waits = %v", waited)
	}
	if got := e.shop.Count("bulkOperationRunQuery"); got != 2 {
		t.Fatalf("bulk operations started = %d, want one for customers and one for orders", got)
	}
	s := e.source()
	if s.ImportStage != hub.ImportDone || s.ImportedOrders != 3 || s.ImportedCustomers != 1 || s.LastBackfillStatus != "COMPLETED" || counts["imported_orders"] != 3 {
		t.Fatalf("progress = %+v %v", s, counts)
	}
	if rows := e.orders(); len(rows) != 3 || e.variant("TEE").Inventory != 9 {
		t.Fatalf("orders = %d, stock %d", len(rows), e.variant("TEE").Inventory)
	}
	if got := e.shop.Mutations(); len(got) != 0 {
		t.Fatalf("an import wrote: %v", got)
	}
}

func TestLostWebhooksAreRepaired(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	history(e, 2)
	_, _, run := reader(t, e)
	if _, err := run(); err != nil {
		t.Fatal(err)
	}
	if err := hub.Update(context.Background(), roOrg, e.src.SourceId, func(s *hub.StoreSource) {
		s.WebhookURL = "https://api.example/v1/source/shopify/webhook"
	}); err != nil {
		t.Fatal(err)
	}
	// A new order, a refund and a stock change, none delivered.
	now := time.Now().UTC()
	e.shop.AddOrder(shopifytest.Order{ID: 2000, Updated: now, Lines: []shopifytest.Line{{Variant: 501, Quantity: 1}}})
	e.shop.AddOrder(shopifytest.Order{ID: 1000, Updated: now, RefundedCents: 500, Lines: []shopifytest.Line{{Variant: 501, Quantity: 1}}})
	e.shop.Variant(501, func(v *shopifytest.Variant) { v.Stock = 2 })

	counts, err := run()
	if err != nil {
		t.Fatal(err)
	}
	if counts["repaired_orders"] != 2 || counts["repaired_stock"] != 1 || counts["repaired_subscriptions"] != len(shopify.Topics) {
		t.Fatalf("repaired = %v", counts)
	}
	if e.variant("TEE").Inventory != 2 || len(e.orders()) != 3 || e.source().Repaired != counts["repaired"] {
		t.Fatalf("stock %d orders %d counted %d", e.variant("TEE").Inventory, len(e.orders()), e.source().Repaired)
	}
	// Shopify drops a subscription that kept failing; it is put back.
	e.shop.Unsubscribe("ORDERS_PAID")
	counts, err = run()
	if err != nil || counts["repaired"] != 1 || !slices.Contains(e.shop.Subscriptions(), "ORDERS_PAID") {
		t.Fatalf("second run = %v %v", counts, err)
	}
}

// dump is every record the org holds that could name a person.
func (e *shopEnv) dump() string {
	out := ""
	for _, kind := range []string{"user", "order", "cart", "source-handoff", "source-outbound-job"} {
		rows := []map[string]any{}
		switch kind {
		case "order":
			for _, o := range e.orders() {
				b, _ := json.Marshal(o)
				out += string(b)
			}
			continue
		}
		_, _ = e.db.Query(kind).GetAll(&rows)
		b, _ := json.Marshal(rows)
		out += string(b)
	}
	return out
}

func TestACustomerRedactRemovesThePerson(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	history(e, 2)
	_, _, run := reader(t, e)
	if _, err := run(); err != nil {
		t.Fatal(err)
	}
	v := e.variant("TEE").Id()
	b := e.basket("", 1, v)
	if code, body := b.checkout(); code != http.StatusOK {
		t.Fatalf("checkout = %d %s", code, body)
	}
	o := e.paid(3000, b.cart, 501, 1, "2026-12-30T10:00:00Z")
	o["shipping_address"] = map[string]any{"name": "Ada Byrne", "address1": "7 Secret Lane", "city": "Cork", "country_code": "IE"}
	o["email"] = "buyer@example.ie"
	e.ok("orders/paid", o)

	e.ok("customers/redact", map[string]any{"shop_domain": roShop, "customer": map[string]any{"id": 4, "email": "ada@example.ie"}, "orders_to_redact": []any{3000}})
	left := e.dump()
	for _, personal := range []string{"ada@example.ie", "buyer@example.ie", "Byrne", "Secret Lane", "Quay St"} {
		if strings.Contains(left, personal) {
			t.Errorf("%q is still held", personal)
		}
	}
	if len(e.orders()) != 3 {
		t.Fatalf("what was sold is gone: %d orders", len(e.orders()))
	}
}

func TestAShopRedactRemovesTheShop(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	history(e, 2)
	_, _, run := reader(t, e)
	if _, err := run(); err != nil {
		t.Fatal(err)
	}
	e.local("OURS")
	e.ok("app/uninstalled", map[string]any{"myshopify_domain": roShop})
	if code, _, err := e.shop.Deliver(shopifytest.Delivery{Topic: "app/uninstalled", Payload: map[string]any{"myshopify_domain": roShop}}); err != nil || code != 200 {
		t.Fatal(code, err)
	}
	e.ok("shop/redact", map[string]any{"shop_domain": roShop})
	count := func(kind string) int {
		rows := []map[string]any{}
		_, _ = e.db.Query(kind).GetAll(&rows)
		return len(rows)
	}
	if left := e.dump(); strings.Contains(left, "ada@example.ie") || len(e.orders()) != 0 {
		t.Fatalf("the shop's customers or orders remain")
	}
	// Only what commerce made itself is left.
	if count("product") != 1 || count("variant") != 1 || count("source-external-map") != 0 || count("source-sync-ledger") != 0 {
		t.Fatalf("left: products %d variants %d maps %d ledger %d", count("product"), count("variant"), count("source-external-map"), count("source-sync-ledger"))
	}
}

// Two stores sharing a SKU: a change crosses once and never comes back.
func TestNoEchoBetweenTwoStores(t *testing.T) {
	a := newShopEnv(t, hub.SyncBidirectional, hub.WriteStock)
	ctx := context.Background()
	const second = "carbondistrict-eu.myshopify.com"
	b := shopifytest.New(shopifytest.Data{Shop: second, Products: []shopifytest.Product{{ID: 60, Title: "TEE", Handle: "tee",
		Variants: []shopifytest.Variant{{ID: 601, SKU: "TEE", Price: "40.00", Stock: 9, InventoryItemID: 41}}}}}, roClientSecret)
	srv := serve(t, b)
	a.net.Shops[second] = srv
	writes := []string{hub.WriteStock}
	bs, err := hub.RegisterSource(ctx, hub.RegisterInput{OrgId: roOrg, Provider: hub.ProviderShopify, Shop: second, SyncMode: hub.SyncBidirectional,
		Proven: true, Writes: &writes, Credentials: &hub.SourceCredentials{AccessToken: "t2"}})
	if err != nil {
		t.Fatal(err)
	}
	b.Webhook, b.Send = a.shop.Webhook, a.shop.Send
	a.sell(50, 501, "TEE", 9)
	if code, body, err := b.Deliver(shopifytest.Delivery{Topic: "products/create", Payload: b.ProductPayload(60)}); err != nil || code != 200 {
		t.Fatalf("second store's product: %d %s %v", code, body, err)
	}
	a.shop.Variant(501, func(v *shopifytest.Variant) { v.Stock, v.InventoryItemID = 5, 31 })

	a.ok("inventory_levels/update", map[string]any{"inventory_item_id": 31})
	if b.Level(601, 1) != 5 || len(a.shop.Mutations()) != 0 || len(b.Mutations()) != 1 {
		t.Fatalf("b holds %d; writes a %v b %v", b.Level(601, 1), a.shop.Mutations(), b.Mutations())
	}
	// b reports the change we made to it: it goes nowhere.
	for range 2 {
		if code, body, _ := b.Deliver(shopifytest.Delivery{Topic: "inventory_levels/update", Payload: map[string]any{"inventory_item_id": 41}}); code != 200 {
			t.Fatalf("echo = %d %s", code, body)
		}
	}
	if len(a.shop.Mutations()) != 0 || len(b.Mutations()) != 1 || a.variant("TEE").Inventory != 5 {
		t.Fatalf("an echo travelled: a %v b %v (%s)", a.shop.Mutations(), b.Mutations(), bs.SourceId)
	}
}

// Importing orders: the time and calls of one connect.
func BenchmarkImportOrders(b *testing.B) {
	for range b.N {
		b.StopTimer()
		e := newShopEnv(&testing.T{}, hub.SyncIngestOnly)
		history(e, 2000)
		_, _, run := reader(b, e)
		b.StartTimer()
		if _, err := run(); err != nil {
			b.Fatal(err)
		}
		b.ReportMetric(float64(len(e.shop.Log())), "calls")
	}
}
