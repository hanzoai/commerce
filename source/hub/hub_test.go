// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package hub_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/db"
	"hanzo.ai/commerce/delay"
	"hanzo.ai/commerce/source/hub"
)

func TestNothingIsSealedWithoutAMasterKey(t *testing.T) {
	t.Setenv("COMMERCE_SECRET", "")
	t.Setenv("COMMERCE_KMS_MASTER_KEY", "")
	if sealed, err := hub.SealCredentials(context.Background(), "carbon-district", "s", hub.SourceCredentials{AccessToken: "x"}); err == nil {
		t.Fatalf("sealed under no key: %s", sealed)
	}
}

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
		Provider: hub.ProviderShopify, Proven: true,
		Shop: "carbondistrict.myshopify.com",
	})
	if !errors.Is(err, hub.ErrBadSyncMode) {
		t.Fatalf("RegisterSource with empty syncMode = %v, want ErrBadSyncMode", err)
	}
	if _, err := hub.LookupByShop(ctx, hub.ProviderShopify, "carbondistrict.myshopify.com"); !errors.Is(err, hub.ErrSourceNotFound) {
		t.Fatalf("a refused connect left a source behind: %v", err)
	}

	// An update that names no mode keeps the one the source was connected with.
	hub.SetReadOnlyGuard(hub.ProviderShopify, func(context.Context, *hub.StoreSource, string) error { return nil })
	t.Cleanup(func() { hub.SetReadOnlyGuard(hub.ProviderShopify, nil) })
	if _, err := hub.RegisterSource(ctx, hub.RegisterInput{
		OrgId:    "carbon-district",
		Provider: hub.ProviderShopify, Proven: true,
		Shop:     "carbondistrict.myshopify.com",
		SyncMode: hub.SyncIngestOnly,
	}); err != nil {
		t.Fatalf("connect ingest_only: %v", err)
	}
	src, err := hub.RegisterSource(ctx, hub.RegisterInput{
		OrgId:    "carbon-district",
		Provider: hub.ProviderShopify, Proven: true,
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

	// A store that was disconnected says again which way it syncs: its old
	// mode does not come back with it.
	if err := hub.DisconnectSource(ctx, "carbon-district", src.SourceId, hub.StatusUninstalled); err != nil {
		t.Fatalf("DisconnectSource: %v", err)
	}
	if _, err := hub.RegisterSource(ctx, hub.RegisterInput{
		OrgId:    "carbon-district",
		Provider: hub.ProviderShopify, Proven: true,
		Shop: "carbondistrict.myshopify.com",
	}); !errors.Is(err, hub.ErrBadSyncMode) {
		t.Fatalf("reconnecting an uninstalled store without a mode = %v, want ErrBadSyncMode", err)
	}
}

// Every register of an ingest-only source holding a token asks the provider
// whether the token is read-only, whichever route registered it: a connect
// with a token, an update that only changes the mode, or a provider with no
// way to tell (refused).
func TestIngestOnlyTokenIsCheckedOnEveryRegister(t *testing.T) {
	setupHubTestDB(t)
	ctx := context.Background()
	const org, shop = "carbon-district", "carbondistrict.myshopify.com"
	t.Cleanup(func() { hub.SetReadOnlyGuard(hub.ProviderShopify, nil) })

	// No guard installed: the token cannot be proved read-only.
	hub.SetReadOnlyGuard(hub.ProviderShopify, nil)
	_, err := hub.RegisterSource(ctx, hub.RegisterInput{
		OrgId: org, Provider: hub.ProviderShopify, Proven: true, Shop: shop, SyncMode: hub.SyncIngestOnly,
		Credentials: &hub.SourceCredentials{AccessToken: "shpat_unknown"},
	})
	if !errors.Is(err, hub.ErrTokenUnverified) {
		t.Fatalf("ingest-only connect with no guard = %v, want ErrTokenUnverified", err)
	}
	if _, err := hub.LookupByShop(ctx, hub.ProviderShopify, shop); !errors.Is(err, hub.ErrSourceNotFound) {
		t.Fatalf("a refused connect left a source behind: %v", err)
	}

	var seen []string
	hub.SetReadOnlyGuard(hub.ProviderShopify, func(_ context.Context, src *hub.StoreSource, token string) error {
		seen = append(seen, token+"@"+src.Shop)
		if token == "shpat_can_write" {
			return hub.ErrTokenNotReadOnly
		}
		return nil
	})

	// A bidirectional source needs write scopes and is not checked.
	if _, err := hub.RegisterSource(ctx, hub.RegisterInput{
		OrgId: org, Provider: hub.ProviderShopify, Proven: true, Shop: shop, SyncMode: hub.SyncBidirectional,
		Credentials: &hub.SourceCredentials{AccessToken: "shpat_can_write"},
	}); err != nil {
		t.Fatalf("bidirectional connect: %v", err)
	}
	if len(seen) != 0 {
		t.Fatalf("a bidirectional connect ran the read-only guard: %v", seen)
	}

	// Switching it to ingest-only is never refused: the held token, which
	// can write, is checked at the stored endpoint and dropped.
	src, err := hub.RegisterSource(ctx, hub.RegisterInput{
		OrgId: org, Provider: hub.ProviderShopify, Proven: true, Shop: shop, SyncMode: hub.SyncIngestOnly,
	})
	if err != nil {
		t.Fatalf("switching to ingest-only = %v, want it applied", err)
	}
	if src.SyncMode != hub.SyncIngestOnly {
		t.Fatalf("switch left syncMode %q", src.SyncMode)
	}
	if len(seen) != 1 || seen[0] != "shpat_can_write@"+shop {
		t.Fatalf("guard saw %v, want the held token at the stored endpoint", seen)
	}
	if creds, _ := hub.OpenCredentials(ctx, org, src.SourceId, src.SealedCredential); creds.AccessToken != "" {
		t.Fatal("an ingest-only source kept a token that can write")
	}

	// An unrelated edit of an ingest-only source does not ask the store again.
	if _, err := hub.RegisterSource(ctx, hub.RegisterInput{
		OrgId: org, Provider: hub.ProviderShopify, Proven: true, Shop: shop, Name: "Carbon District",
	}); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if len(seen) != 1 {
		t.Fatalf("a rename ran the guard: %v", seen)
	}

	// A new token that can write is refused, and nothing changes.
	if _, err := hub.RegisterSource(ctx, hub.RegisterInput{
		OrgId: org, Provider: hub.ProviderShopify, Proven: true, Shop: shop,
		Credentials: &hub.SourceCredentials{AccessToken: "shpat_can_write"},
	}); !errors.Is(err, hub.ErrTokenNotReadOnly) {
		t.Fatalf("a write token on an ingest-only source = %v, want ErrTokenNotReadOnly", err)
	}
	stored, err := hub.LookupByShop(ctx, hub.ProviderShopify, shop)
	if err != nil {
		t.Fatalf("LookupByShop: %v", err)
	}
	if creds, _ := hub.OpenCredentials(ctx, org, stored.SourceId, stored.SealedCredential); creds.AccessToken != "" {
		t.Fatal("a refused token was stored")
	}

	// A read-only token is accepted.
	if _, err := hub.RegisterSource(ctx, hub.RegisterInput{
		OrgId: org, Provider: hub.ProviderShopify, Proven: true, Shop: shop, SyncMode: hub.SyncIngestOnly,
		Credentials: &hub.SourceCredentials{AccessToken: "shpat_read_only"},
	}); err != nil {
		t.Fatalf("ingest-only with a read-only token: %v", err)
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
			OrgId: org, SourceId: s.id, Provider: hub.ProviderShopify, Proven: true, Shop: s.shop, SyncMode: s.mode,
			Writes: &hub.WriteKinds,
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
