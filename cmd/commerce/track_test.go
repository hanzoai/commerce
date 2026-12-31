// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package main

import (
	"context"
	"maps"
	"os"
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/db"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/util/nscontext"
)

// storeWithStock writes a store whose org "shop" has one variant that was sold
// from and has no stored mark that it is counted.
func storeWithStock(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cfg := db.DefaultConfig()
	cfg.DataDir, cfg.EnableVectorSearch = dir, false
	m, err := db.NewManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	system, err := m.Org("system")
	if err != nil {
		t.Fatal(err)
	}
	datastore.SetDefaultDB(system)
	datastore.SetOrgDBResolver(m.Org)
	defer datastore.SetOrgDBResolver(nil)
	d := datastore.NewNamespaced(nscontext.WithNamespace(context.Background(), "shop"))
	d.SetNamespace("shop")
	v := variant.New(d)
	v.SKU = "sku-1"
	v.MustCreate()
	v.StockLedger = `{"s":["order-1"]}`
	if err := v.Put(); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Listing changes nothing in the store; --apply writes it.
func TestTrackStockListsWithoutChangingTheStore(t *testing.T) {
	clean(t)
	dir := storeWithStock(t)
	before := contents(t, dir)
	if err := runTrack([]string{"shop", "--data", dir}); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(before, contents(t, dir)) {
		t.Error("listing changed the store")
	}
	if err := runTrack([]string{"shop", "--data", dir + "x"}); err == nil {
		t.Error("a mistyped directory listed nothing and said it was fine")
	}
	if _, err := os.Stat(dir + "x"); !os.IsNotExist(err) {
		t.Error("the mistyped directory was created")
	}
	if err := runTrack([]string{"shop", "--apply", "--data", dir}); err != nil {
		t.Fatal(err)
	}
	if maps.Equal(before, contents(t, dir)) {
		t.Error("--apply wrote nothing")
	}
}
