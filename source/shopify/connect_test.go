// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"testing"

	storeapi "hanzo.ai/commerce/api/store"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/organization"
	storemodel "hanzo.ai/commerce/models/store"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify/shopifytest"
)

// Connecting a shop gives an org with no store one, named and priced as the
// shop says; an org's own store is left as it is.
func TestConnectingAShopMakesTheStore(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	ctx := context.Background()
	stores := func(org string) []*storemodel.Store {
		db, err := hub.OrgDB(ctx, org)
		if err != nil {
			t.Fatal(err)
		}
		rows := []*storemodel.Store{}
		_, _ = storemodel.Query(db).GetAll(&rows)
		return rows
	}
	connect := func(org, shop, currency string) {
		t.Helper()
		double := shopifytest.New(shopifytest.Data{Shop: shop, Name: "Carbon District", Currency: currency}, roClientSecret)
		e.net.Shops[shop] = serve(t, double)
		if _, err := hub.RegisterSource(ctx, hub.RegisterInput{OrgId: org, Provider: hub.ProviderShopify, Shop: shop,
			SyncMode: hub.SyncIngestOnly, Credentials: &hub.SourceCredentials{AccessToken: "t"}}); err != nil {
			t.Fatal(err)
		}
	}
	if len(stores("newco")) != 0 {
		t.Fatal("the org starts with a store")
	}
	connect("newco", "newco.myshopify.com", "GBP")
	got := stores("newco")
	if len(got) != 1 || got[0].Name != "Carbon District" || got[0].Currency != "gbp" {
		t.Fatalf("stores = %+v", got)
	}
	src, _ := hub.LookupByShop(ctx, hub.ProviderShopify, "newco.myshopify.com")
	if src.Currency != "GBP" {
		t.Fatalf("source currency = %q", src.Currency)
	}
	regions, count, err := storeapi.StorefrontRegions(ctx, &organization.Organization{Name: "newco"}, 10, 0)
	if err != nil || count != 1 || regions[0].CurrencyCode != "gbp" {
		t.Fatalf("regions = %+v %v", regions, err)
	}
	own := storemodel.New(datastore.NewNamespaced(e.org.Namespaced(ctx)))
	if err := own.GetById(stores(roOrg)[0].Id_); err != nil {
		t.Fatal(err)
	}
	own.Currency, own.Name = "eur", "Mine"
	if err := own.Update(); err != nil {
		t.Fatal(err)
	}
	connect(roOrg, "second.myshopify.com", "USD")
	if got := stores(roOrg); len(got) != 1 || got[0].Name != "Mine" || got[0].Currency != "eur" {
		t.Fatalf("the org's own store was changed: %+v", got[0])
	}
}
