// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"testing"
	"time"

	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify/shopifytest"
	"hanzo.ai/commerce/types"
)

const secondShop = "second-shop.myshopify.com"

// secondSource connects another shop to the same organization.
func secondSource(t *testing.T, e *shopEnv) *hub.StoreSource {
	t.Helper()
	e.net.Shops[secondShop] = serve(t, shopifytest.New(shopifytest.Data{Shop: secondShop}, roClientSecret))
	src, err := hub.RegisterSource(context.Background(), hub.RegisterInput{OrgId: roOrg, SourceId: "second", Provider: hub.ProviderShopify,
		Shop: secondShop, SyncMode: hub.SyncIngestOnly, Proven: true, Credentials: &hub.SourceCredentials{AccessToken: "shpat_2"}})
	if err != nil {
		t.Fatal(err)
	}
	return src
}

func customer(t *testing.T, e *shopEnv, source, external, email string) {
	t.Helper()
	if _, _, err := hub.NewEngine().IngestCustomer(context.Background(), roOrg, source,
		hub.CanonicalCustomer{ExternalId: external, Email: email, FirstName: "Cara", LastName: "Customer"}); err != nil {
		t.Fatal(err)
	}
}

func erase(t *testing.T, source, external, email string) {
	t.Helper()
	if _, err := hub.NewEngine().EraseCustomer(context.Background(), roOrg, source, external, email); err != nil {
		t.Fatal(err)
	}
}

func named(t *testing.T, e *shopEnv, email string) int {
	t.Helper()
	_, users := emails(t, e)
	return users[email]
}

// A customer of two shops stays while either holds them, and is gone once both
// have asked.
func TestACustomerOfTwoShops(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	other := secondSource(t, e)
	const email = "two@example.ie"
	customer(t, e, e.src.SourceId, "1", email)
	customer(t, e, other.SourceId, "2", email)

	erase(t, e.src.SourceId, "1", email)
	if named(t, e, email) != 1 {
		t.Fatal("erased while the other shop holds them")
	}
	data, err := hub.NewEngine().ExportCustomer(context.Background(), roOrg, other.SourceId, "2", email)
	if err != nil || len(data["customers"].([]map[string]any)) != 1 {
		t.Fatalf("the other shop no longer sees its customer: %v %v", data, err)
	}
	erase(t, other.SourceId, "2", email)
	if named(t, e, email) != 0 {
		t.Fatal("name and email remain after both shops asked")
	}
}

// Customers copied before commerce marked what a shop brought are marked from
// what it holds, so a request still reaches them; the organization's own are not.
func TestOlderCustomersAreErasedToo(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	old := func(email string, meta types.Map) *user.User {
		u := user.New(e.db)
		u.Email, u.FirstName, u.Metadata = email, "Old", meta
		if err := u.Create(); err != nil {
			t.Fatal(err)
		}
		return u
	}
	// As the earlier build left them.
	old("linked@example.ie", types.Map{"source_" + e.src.SourceId + "_id": "11"})
	old("ordered@example.ie", types.Map{})
	o := order.New(e.db)
	o.StoreId, o.Email, o.CreatedAt = e.src.SourceId, "ordered@example.ie", time.Now()
	if err := o.Create(); err != nil {
		t.Fatal(err)
	}
	old("traced@example.ie", types.Map{"marketing_consent": "subscribed"})
	// The organization's own: an account of theirs, a plain contact, and one who
	// also bought elsewhere.
	signed := old("signed@example.ie", types.Map{"source_" + e.src.SourceId + "_id": "12"})
	signed.Subject = "iam-subject"
	if err := signed.Put(); err != nil {
		t.Fatal(err)
	}
	old("contact@example.ie", types.Map{})
	old("elsewhere@example.ie", types.Map{"source_" + e.src.SourceId + "_id": "13"})
	p := order.New(e.db)
	p.StoreId, p.Email = "own-store", "elsewhere@example.ie"
	if err := p.Create(); err != nil {
		t.Fatal(err)
	}

	for external, email := range map[string]string{"11": "linked@example.ie", "": "ordered@example.ie", "99": "traced@example.ie"} {
		erase(t, e.src.SourceId, external, email)
		if named(t, e, email) != 0 {
			t.Errorf("%s was not erased", email)
		}
	}
	for external, email := range map[string]string{"12": "signed@example.ie", "98": "contact@example.ie", "13": "elsewhere@example.ie"} {
		erase(t, e.src.SourceId, external, email)
		if named(t, e, email) != 1 {
			t.Errorf("%s, the organization's own, was erased", email)
		}
	}
}
