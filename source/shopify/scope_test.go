// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify/shopifytest"
)

func emails(t *testing.T, e *shopEnv) (orders, users map[string]int) {
	t.Helper()
	orders, users = map[string]int{}, map[string]int{}
	o, u := []*order.Order{}, []*user.User{}
	if _, err := order.Query(e.db).GetAll(&o); err != nil {
		t.Fatal(err)
	}
	if _, err := user.Query(e.db).GetAll(&u); err != nil {
		t.Fatal(err)
	}
	for _, x := range o {
		orders[x.Email]++
	}
	for _, x := range u {
		users[x.Email]++
	}
	return
}

// Whoever holds a shop now cannot have a past holder erase people the shop never
// dealt with: a privacy request reaches only what was synced from the shop.
func TestErasureStaysWithinTheShop(t *testing.T) {
	const other = "bystander@example.ie"
	e := newShopEnv(t, hub.SyncIngestOnly)
	ctx := context.Background()
	// The organization's own user, and an order of another store of theirs.
	own := user.New(e.db)
	own.Email, own.FirstName = other, "Own"
	if err := own.Create(); err != nil {
		t.Fatal(err)
	}
	elsewhere := order.New(e.db)
	elsewhere.StoreId, elsewhere.Email = "another-store", other
	if err := elsewhere.Create(); err != nil {
		t.Fatal(err)
	}
	e.ok("orders/paid", e.shop.Payload(shopifytest.Order{ID: 4001, Email: "ada@example.ie", Customer: 4, Updated: time.Now()}))
	if err := hub.DisconnectSource(ctx, roOrg, e.src.SourceId, hub.StatusDisconnected); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.RegisterSource(ctx, hub.RegisterInput{OrgId: "othercorp", Provider: hub.ProviderShopify, Shop: roShop,
		SyncMode: hub.SyncIngestOnly, Proven: true, Credentials: &hub.SourceCredentials{AccessToken: "shpat_other"}}); err != nil {
		t.Fatal(err)
	}
	e.ok("customers/redact", map[string]any{"shop_domain": roShop, "customer": map[string]any{"id": 77, "email": other}, "orders_to_redact": []any{}})
	orders, users := emails(t, e)
	if orders[other] != 1 || users[other] != 1 {
		t.Fatalf("erased what the shop never held: orders %v users %v", orders, users)
	}
	e.ok("customers/redact", map[string]any{"shop_domain": roShop, "customer": map[string]any{"id": 4, "email": "ada@example.ie"}, "orders_to_redact": []any{4001}})
	if orders, _ = emails(t, e); orders["ada@example.ie"] != 0 {
		t.Fatalf("the shop's own record was kept: %v", orders)
	}
}

// A customer the organization already had is not the shop's to erase, even when
// the shop knows them too.
func TestTheOrganizationsOwnCustomerIsKept(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	own := user.New(e.db)
	own.Email, own.FirstName = "c@example.ie", "Own"
	if err := own.Create(); err != nil {
		t.Fatal(err)
	}
	e.ok("customers/create", map[string]any{"id": 900, "email": "c@example.ie", "first_name": "Cara"})
	e.ok("customers/create", map[string]any{"id": 901, "email": "d@example.ie", "first_name": "Dee"})
	for id, email := range map[int]string{900: "c@example.ie", 901: "d@example.ie"} {
		e.ok("customers/redact", map[string]any{"shop_domain": roShop, "customer": map[string]any{"id": id, "email": email}})
	}
	if _, users := emails(t, e); users["c@example.ie"] != 1 || users["d@example.ie"] != 0 {
		t.Fatalf("users %v", users)
	}
}

// A shop/redact that arrives after the shop has come back leaves the current
// connection alone and takes only what the earlier period held.
func TestALateShopRedactSparesAReturnedShop(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	ctx := context.Background()
	e.ok("orders/paid", e.shop.Payload(shopifytest.Order{ID: 4001, Email: "early@example.ie", Updated: time.Now()}))
	code, _, err := e.shop.Deliver(shopifytest.Delivery{Topic: "app/uninstalled", Payload: map[string]any{"myshopify_domain": roShop}})
	if err != nil || code != http.StatusOK {
		t.Fatal(code, err)
	}
	if _, err := hub.RegisterSource(ctx, hub.RegisterInput{OrgId: roOrg, SourceId: e.src.SourceId, Provider: hub.ProviderShopify, Shop: roShop,
		SyncMode: hub.SyncIngestOnly, Proven: true, Credentials: &hub.SourceCredentials{AccessToken: "shpat_back"}}); err != nil {
		t.Fatal(err)
	}
	e.ok("orders/paid", e.shop.Payload(shopifytest.Order{ID: 4002, Email: "later@example.ie", Updated: time.Now()}))
	e.ok("shop/redact", map[string]any{"shop_domain": roShop})
	src, err := hub.GetSource(ctx, roOrg, e.src.SourceId)
	if err != nil || src.Status != hub.StatusActive || src.SealedCredential == "" {
		t.Fatalf("the current connection was touched: %+v %v", src, err)
	}
	orders, _ := emails(t, e)
	if orders["early@example.ie"] != 0 || orders["later@example.ie"] != 1 {
		t.Fatalf("orders %v", orders)
	}
}
