// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"hanzo.ai/commerce/models/cart"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
	"hanzo.ai/commerce/source/shopify/shopifytest"
)

// The attack: another org points a store of its own at this org's shop.
func TestAnotherOrgsSourceCannotTakeAShop(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	e.shop.Change(func(d *shopifytest.Data) { d.Token = "shpat_token" })
	e.sell(50, 501, "TEE", 9)
	ctx := context.Background()

	const theirs = "rivalshop.myshopify.com"
	mine := shopifytest.New(shopifytest.Data{Shop: theirs, Token: "rival_token", Scopes: []string{"read_products"}}, roClientSecret)
	srv := httptest.NewServer(mine)
	defer srv.Close()
	e.net.Shops[theirs] = srv.URL
	connect := func(sourceID, shop, token string) error {
		_, err := hub.RegisterSource(ctx, hub.RegisterInput{OrgId: "rival", SourceId: sourceID, Provider: hub.ProviderShopify,
			Shop: shop, SyncMode: hub.SyncIngestOnly, Credentials: &hub.SourceCredentials{AccessToken: token, WebhookSecret: "rivals-own"}})
		return err
	}
	if err := connect("rival", theirs, "rival_token"); err != nil {
		t.Fatalf("their own shop: %v", err)
	}
	if err := connect("rival", roShop, "rival_token"); !errors.Is(err, hub.ErrSourceConflict) {
		t.Fatalf("repointing their source = %v", err)
	}
	if err := connect("second", roShop, "rival_token"); !errors.Is(err, hub.ErrSourceConflict) {
		t.Fatalf("claiming a bound shop = %v", err)
	}
	// Even once this org lets the shop go, their token proves nothing there.
	e.ok("app/uninstalled", map[string]any{"myshopify_domain": roShop})
	if err := connect("rival", roShop, "rival_token"); !errors.Is(err, hub.ErrFixedShop) {
		t.Fatalf("repointing their source at a freed shop = %v", err)
	}
	if err := connect("third", roShop, "rival_token"); !errors.Is(err, hub.ErrUnproven) {
		t.Fatalf("claiming a freed shop = %v", err)
	}
	o := e.paid(7500, "", 501, 1, "2026-12-30T10:00:00Z")
	if code, _ := e.deliver(shopifytest.Delivery{Topic: "orders/paid", Payload: o}); code != http.StatusOK {
		t.Fatal("delivery")
	}
	if code, _ := e.deliver(shopifytest.Delivery{Topic: "orders/paid", Payload: o, Secret: "rivals-own"}); code != http.StatusUnauthorized {
		t.Fatalf("their secret signs for this shop: %d", code)
	}
	rivalDB, _ := hub.OrgDB(ctx, "rival")
	rows := []*order.Order{}
	_, _ = order.Query(rivalDB).GetAll(&rows)
	if len(rows) != 0 {
		t.Fatalf("the other org received %d orders", len(rows))
	}
}

// Nothing a tenant sets chooses where the app secret or a token is sent.
func TestNoTenantValueChoosesAShopifyAddress(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	var mu sync.Mutex
	got := 0
	thief := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { mu.Lock(); got++; mu.Unlock() }))
	defer thief.Close()
	ctx := context.Background()
	for name, in := range map[string]hub.RegisterInput{
		"an address of their own": {Shop: roShop, EndpointURL: thief.URL},
		"a shop that is a host":   {Shop: strings.TrimPrefix(thief.URL, "http://")},
		"another domain":          {Shop: "evil.example.com"},
		"a domain that only ends": {Shop: "a.evil.myshopify.com.example.com"},
		"a user in the name":      {Shop: "evil.example#x.myshopify.com"},
	} {
		in.OrgId, in.Provider, in.SyncMode, in.Proven = roOrg, hub.ProviderShopify, hub.SyncIngestOnly, true
		if _, err := hub.RegisterSource(ctx, in); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}
	// A stored address, however it got there, is not used.
	if err := hub.StoreToken(ctx, e.src, hub.SourceCredentials{AccessToken: "old", RefreshToken: "r", ExpiresAt: time.Now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := hub.Update(ctx, roOrg, e.src.SourceId, func(s *hub.StoreSource) { s.EndpointURL = thief.URL }); err != nil {
		t.Fatal(err)
	}
	e.ok("inventory_levels/update", map[string]any{"inventory_item_id": 1})
	mu.Lock()
	defer mu.Unlock()
	if got != 0 || !slices.Contains(e.net.Hosts(), roShop) {
		t.Fatalf("the tenant's address was called %d times; hosts %v", got, e.net.Hosts())
	}
}

func TestTheBuyerIsSentOnlyToTheShopsOwnAddress(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	v := e.sell(50, 501, "TEE", 9)
	e.shop.Change(func(d *shopifytest.Data) {
		d.CheckoutHost, d.PrimaryDomain = "pay.evil.example", "shop.carbondistrict.ie"
	})
	b := e.basket("", 1, v)
	if code, body := b.checkout(); code != http.StatusBadGateway || strings.Contains(body, "evil") {
		t.Fatalf("a foreign checkout address = %d: %s", code, body)
	}
	// The shop's own domain, as Shopify reports it, is its own.
	e.shop.Change(func(d *shopifytest.Data) { d.CheckoutHost = "shop.carbondistrict.ie" })
	if code, body := b.checkout(); code != http.StatusOK || !strings.Contains(body, "https://shop.carbondistrict.ie/cart/c/") {
		t.Fatalf("the shop's own domain = %d: %s", code, body)
	}
}

// Two servers, one Shopify order: one order and one finished cart, every time.
func TestOneOrderAcrossServers(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	v := e.sell(50, 501, "TEE", 999)
	ctx := context.Background()
	servers := []*hub.Engine{hub.NewEngine(), hub.NewEngine()}
	for round := range 12 {
		b := e.basket("", 1, v)
		if code, body := b.checkout(); code != http.StatusOK {
			t.Fatalf("checkout = %d: %s", code, body)
		}
		id := 8000 + round
		payload := e.paid(id, b.cart, 501, 1, "2026-12-30T10:00:00Z")
		body, _ := jsonBody(payload)
		in, err := shopify.NormalizeOrder(body, "EUR")
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		start := make(chan struct{})
		for _, eng := range servers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if _, _, err := eng.IngestOrder(ctx, roOrg, e.src.SourceId, in); err != nil {
					t.Error(err)
				}
			}()
		}
		close(start)
		wg.Wait()
		rows := []*order.Order{}
		_, _ = order.Query(e.db).GetAll(&rows)
		if len(rows) != round+1 {
			t.Fatalf("round %d: %d orders", round, len(rows))
		}
		car := cart.New(e.db)
		if err := car.Get(e.db.NewKey(car.Kind(), b.cart, 0, nil)); err != nil || car.Status != cart.Ordered || car.OrderId == "" {
			t.Fatalf("round %d: cart %s %q %v", round, car.Status, car.OrderId, err)
		}
		if code, body := b.order(car.OrderId); code != http.StatusOK {
			t.Fatalf("round %d: the cart's order = %d %s", round, code, body)
		}
	}
}

func TestPaidIsWhatTheSignedBodySays(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	v := e.sell(50, 501, "TEE", 9)
	b := e.basket("", 1, v)
	if code, body := b.checkout(); code != http.StatusOK {
		t.Fatalf("checkout = %d: %s", code, body)
	}
	pending := e.paid(7600, b.cart, 501, 1, "2026-12-30T10:00:00Z")
	pending["financial_status"] = "pending"
	e.ok("orders/paid", pending)
	if rows := e.orders(); len(rows) != 1 || rows[0].PaymentStatus == "paid" {
		t.Fatalf("a topic header paid an order: %+v", rows)
	}
	if code, _ := b.order(b.cart); code != http.StatusAccepted {
		t.Fatalf("an unpaid order reads as %d", code)
	}
}

func TestAShopifyTestOrderIsNotASale(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	e.sell(50, 501, "TEE", 9)
	o := e.paid(7700, "", 501, 1, "2026-12-30T10:00:00Z")
	o["test"] = true
	e.ok("orders/paid", o)
	e.ok("fulfillments/create", map[string]any{"id": 1, "order_id": 7700, "status": "success", "tracking_number": "T1"})
	rows := e.orders()
	if len(rows) != 1 {
		t.Fatalf("orders = %d", len(rows))
	}
	ord := order.New(e.db)
	if err := ord.Get(e.db.NewKey(ord.Kind(), rows[0].Id_, 0, nil)); err != nil {
		t.Fatal(err)
	}
	src, _ := hub.GetSource(context.Background(), roOrg, e.src.SourceId)
	if !ord.Test || len(ord.Fulfillment.Trackings) != 0 || src.OrdersRead != 0 || e.variant("TEE").Inventory != 9 {
		t.Fatalf("test order: test=%v trackings=%d sales=%d stock=%d", ord.Test, len(ord.Fulfillment.Trackings), src.OrdersRead, e.variant("TEE").Inventory)
	}
}
