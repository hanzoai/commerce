// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package promotion

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/hanzoai/commerce/datastore"
	commercedb "github.com/hanzoai/commerce/db"
	"github.com/hanzoai/commerce/models/applicationmethod"
	"github.com/hanzoai/commerce/util/nscontext"
	"github.com/hanzoai/commerce/util/test/ae"
)

// With the org-store resolver installed, as in production, an organization's
// promotions live in ITS store, and Evaluate must read them there: a handler that
// opens the shared default store sees none and discounts nothing.
func TestEvaluate_ReadsTheOrgsOwnStore(t *testing.T) {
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
	seedPromo(t, orgDB, "SAVE15", applicationmethod.ApplicationMethod{
		Type: "percentage", TargetType: "order", Value: 1500, CurrencyCode: "usd",
	})

	out := evalOver(t, ns, evalRequest{CurrencyCode: "usd", CartTotal: 10000})
	if out.TotalDiscount != 1500 {
		t.Fatalf("total discount = %d, want 1500 from the org's own promotion", out.TotalDiscount)
	}
}
