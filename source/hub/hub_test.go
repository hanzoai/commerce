// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package hub_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/db"
	"github.com/hanzoai/commerce/delay"
	"github.com/hanzoai/commerce/source/hub"
)

func TestSealAndOpenCredentialsBoundToOrgAndSource(t *testing.T) {
	ctx := context.Background()
	sealed, err := hub.SealCredentials(ctx, "carbon-district", "shopify_us", hub.SourceCredentials{
		AccessToken: "shpat_live_secret_token",
		HMACSecret:  "6b1f0a3c9e2d4b5a8c7f6e5d4c3b2a1908f7e6d5c4b3a2918f7e6d5c4b3a2918",
	})
	if err != nil {
		t.Fatalf("SealCredentials: %v", err)
	}
	opened, err := hub.OpenCredentials(ctx, "carbon-district", "shopify_us", sealed)
	if err != nil {
		t.Fatalf("OpenCredentials: %v", err)
	}
	if opened.AccessToken != "shpat_live_secret_token" {
		t.Fatalf("unexpected AccessToken: %q", opened.AccessToken)
	}
	// Cross-org or cross-source unseal MUST fail closed (AAD + HKDF binding).
	if _, err := hub.OpenCredentials(ctx, "other-org", "shopify_us", sealed); err == nil {
		t.Fatal("OpenCredentials succeeded across org boundary")
	}
	if _, err := hub.OpenCredentials(ctx, "carbon-district", "shopify_eu", sealed); err == nil {
		t.Fatal("OpenCredentials succeeded across source_id boundary")
	}
}

func TestHashProductOrderIndependence(t *testing.T) {
	a := hub.CanonicalProduct{
		SKU:         "TEE",
		Name:        "Carbon Tee",
		Currency:    "USD",
		PriceCents:  4500,
		Available:   true,
		ManageStock: true,
		Inventory:   15,
		Variants: []hub.CanonicalVariant{
			{SKU: "TEE-M", PriceCents: 4500, Available: true, ManageStock: true, Inventory: 10},
			{SKU: "TEE-S", PriceCents: 4500, Available: true, ManageStock: true, Inventory: 5},
		},
	}
	b := a
	b.Variants = []hub.CanonicalVariant{a.Variants[1], a.Variants[0]}
	b.ExternalId = "different-external-id"
	if hub.HashProduct(a) != hub.HashProduct(b) {
		t.Fatal("HashProduct must be invariant to variant slice order and external IDs")
	}
}

func setupHubTestDB(t *testing.T) {
	t.Helper()
	cfg := db.DefaultConfig()
	cfg.DataDir = filepath.Join(t.TempDir(), "orgs")
	cfg.UserDataDir = filepath.Join(t.TempDir(), "users")
	mgr, err := db.NewManager(cfg)
	if err != nil {
		t.Fatalf("db.NewManager: %v", err)
	}
	sysDB, err := mgr.Org("system")
	if err != nil {
		t.Fatalf("mgr.Org(system): %v", err)
	}
	datastore.SetDefaultDB(sysDB)
	datastore.SetOrgDBResolver(mgr.Org)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = delay.Drain(ctx)
		datastore.SetOrgDBResolver(nil)
		_ = mgr.Close()
	})
}

// An empty syncMode used to be read as bidirectional, so a store connected
// without one was written to. Connecting a store must name its direction.
func TestRegisterSourceRefusesEmptySyncMode(t *testing.T) {
	setupHubTestDB(t)
	ctx := context.Background()

	_, err := hub.RegisterSource(ctx, hub.RegisterInput{
		OrgId:    "carbon-district",
		Provider: hub.ProviderShopify,
		Shop:     "carbondistrict.myshopify.com",
	})
	if !errors.Is(err, hub.ErrBadSyncMode) {
		t.Fatalf("RegisterSource with empty syncMode = %v, want ErrBadSyncMode", err)
	}
	if _, err := hub.LookupByShop(ctx, hub.ProviderShopify, "carbondistrict.myshopify.com"); !errors.Is(err, hub.ErrSourceNotFound) {
		t.Fatalf("a refused connect left a source behind: %v", err)
	}

	// An update that names no mode keeps the one the source was connected with.
	if _, err := hub.RegisterSource(ctx, hub.RegisterInput{
		OrgId:    "carbon-district",
		Provider: hub.ProviderShopify,
		Shop:     "carbondistrict.myshopify.com",
		SyncMode: hub.SyncIngestOnly,
	}); err != nil {
		t.Fatalf("connect ingest_only: %v", err)
	}
	src, err := hub.RegisterSource(ctx, hub.RegisterInput{
		OrgId:       "carbon-district",
		Provider:    hub.ProviderShopify,
		Shop:        "carbondistrict.myshopify.com",
		Credentials: &hub.SourceCredentials{AccessToken: "shpat_read_only"},
	})
	if err != nil {
		t.Fatalf("update without syncMode: %v", err)
	}
	if src.SyncMode != hub.SyncIngestOnly {
		t.Fatalf("update without syncMode changed mode to %q", src.SyncMode)
	}
	if hub.ValidSyncMode("") {
		t.Fatal("ValidSyncMode(\"\") = true; an empty mode is not a mode")
	}
}

// A product write fans out to every store that may publish. An ingest-only
// store must receive nothing; a bidirectional sibling in the same org is the
// control that proves the fan-out ran.
func TestIngestOnlySourceEnqueuesNoOutboundJobs(t *testing.T) {
	setupHubTestDB(t)
	ctx := context.Background()
	const org = "carbon-district"

	for _, s := range []struct{ id, shop, mode string }{
		{"shopify_live", "carbondistrict.myshopify.com", hub.SyncIngestOnly},
		{"shopify_sandbox", "carbondistrict-dev.myshopify.com", hub.SyncBidirectional},
	} {
		if _, err := hub.RegisterSource(ctx, hub.RegisterInput{
			OrgId: org, SourceId: s.id, Provider: hub.ProviderShopify, Shop: s.shop, SyncMode: s.mode,
		}); err != nil {
			t.Fatalf("connect %s: %v", s.id, err)
		}
	}

	eng := hub.NewEngine() // no driver: jobs are recorded, nothing is sent
	if err := eng.FanOutProduct(ctx, org, "", hub.CanonicalProduct{
		CanonicalId: "prod_hood", SKU: "CD-HOOD", Name: "Carbon Bonnet", Currency: "EUR", PriceCents: 120000, Available: true,
	}); err != nil {
		t.Fatalf("FanOutProduct: %v", err)
	}

	live, err := hub.ListPendingJobs(ctx, org, "shopify_live", 0)
	if err != nil {
		t.Fatalf("ListPendingJobs live: %v", err)
	}
	if len(live) != 0 {
		t.Fatalf("ingest-only source got %d outbound jobs, want 0", len(live))
	}
	sandbox, err := hub.ListPendingJobs(ctx, org, "shopify_sandbox", 0)
	if err != nil {
		t.Fatalf("ListPendingJobs sandbox: %v", err)
	}
	if len(sandbox) != 1 {
		t.Fatalf("bidirectional control got %d outbound jobs, want 1", len(sandbox))
	}
}
