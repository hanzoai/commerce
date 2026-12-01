// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package inventory

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/hanzoai/commerce/datastore"
	commercedb "github.com/hanzoai/commerce/db"
	"github.com/hanzoai/commerce/models/inventorylevel"
	"github.com/hanzoai/commerce/util/nscontext"
	"github.com/hanzoai/commerce/util/test/ae"
)

// With the org-store resolver installed, as in production, an organization's
// inventory levels live in ITS store, and that is where AdjustStock must read and
// write: a handler that opens the shared default store does not find the level the
// order core holds stock against.
func TestAdjust_ReadsAndWritesTheOrgsOwnStore(t *testing.T) {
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
	ctx := nscontext.WithNamespace(context.Background(), ns)
	orgDB := datastore.NewNamespaced(ctx)
	lvl := inventorylevel.New(orgDB)
	lvl.InventoryItemId, lvl.LocationId, lvl.StockedQuantity = "item-1", "loc-1", 5
	if err := lvl.Create(); err != nil {
		t.Fatal(err)
	}

	if status, body := callAdjust(t, ns, lvl.Id(), `{"reservedQuantity":2}`); status != 200 {
		t.Fatalf("adjust status = %d, want 200 (the org's level); body=%s", status, body)
	}

	got := inventorylevel.New(datastore.NewNamespaced(ctx))
	if err := got.GetById(lvl.Id()); err != nil {
		t.Fatal(err)
	}
	if got.ReservedQuantity != 2 {
		t.Fatalf("the org's level reserved = %d, want 2", got.ReservedQuantity)
	}
	if err := inventorylevel.New(datastore.New(ctx)).GetById(lvl.Id()); err == nil {
		t.Fatal("the level is in the shared store too: the test does not tell the two apart")
	}
}
