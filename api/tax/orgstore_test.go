// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package tax

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/hanzoai/commerce/datastore"
	commercedb "github.com/hanzoai/commerce/db"
	"github.com/hanzoai/commerce/util/nscontext"
	"github.com/hanzoai/commerce/util/test/ae"
)

// With the org-store resolver installed, as in production, an organization's tax
// regions live in ITS store, and Calculate must read them there: a handler that
// opens the shared default store sees no region and answers zero tax.
func TestCalculate_ReadsTheOrgsOwnStore(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()

	cfg := commercedb.DefaultConfig()
	cfg.DataDir = filepath.Join(t.TempDir(), "orgs")
	cfg.UserDataDir = filepath.Join(t.TempDir(), "users")
	mgr, err := commercedb.NewManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	datastore.SetOrgDBResolver(mgr.Org)
	t.Cleanup(func() {
		datastore.SetOrgDBResolver(nil)
		_ = mgr.Close()
	})

	const ns = "acme-orgstore"
	orgDB := datastore.NewNamespaced(nscontext.WithNamespace(context.Background(), ns))
	r := seedRegion(t, orgDB, "FR", "")
	seedRate(t, orgDB, r.Id(), 0.20, true, false)

	out := calcOver(t, ns, calcRequest{
		ShippingAddress: calcAddress{CountryCode: "FR"},
		Items:           []calcItem{{Amount: 100, Quantity: 1}},
	})
	if !approx(out.TotalTax, 20.0) {
		t.Fatalf("total tax = %v, want 20.00 from the org's own region", out.TotalTax)
	}
}
