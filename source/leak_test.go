// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package source_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/db"
	"hanzo.ai/commerce/source"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
)

// A tenant picks a WooCommerce address. One in a refused range must not tell
// them what it resolved to.
func TestARefusedAddressIsNotDescribed(t *testing.T) {
	cfg := db.DefaultConfig()
	cfg.DataDir = filepath.Join(t.TempDir(), "orgs")
	cfg.UserDataDir = filepath.Join(t.TempDir(), "users")
	mgr, err := db.NewManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	sysDB, err := mgr.Org("system")
	if err != nil {
		t.Fatal(err)
	}
	datastore.SetDefaultDB(sysDB)
	datastore.SetOrgDBResolver(mgr.Org)
	t.Cleanup(func() { datastore.SetOrgDBResolver(nil); _ = mgr.Close() })

	ctx := context.Background()
	eng := hub.NewEngine()
	source.NewBundle(shopify.Config{}, eng, nil) // the real, guarded client
	for i, address := range []string{"http://127.0.0.1:9", "http://localhost:9", "http://169.254.169.254", "http://10.1.2.3"} {
		org := "org-" + string(rune('a'+i))
		src, err := hub.RegisterSource(ctx, hub.RegisterInput{OrgId: org, Provider: hub.ProviderWooCommerce, Shop: org, SyncMode: hub.SyncBidirectional,
			EndpointURL: address, Credentials: &hub.SourceCredentials{HMACSecret: "s"}})
		if err != nil {
			t.Fatal(err)
		}
		refused := eng.PublishFulfillment(ctx, org, "", hub.CanonicalFulfillment{OrderExternalId: "1", TrackingNumber: "t"})
		_, _, _ = eng.IngestProduct(ctx, org, "", hub.CanonicalProduct{SKU: "X", Slug: "x", Name: "x", Available: true})
		held, err := hub.GetSource(ctx, org, src.SourceId)
		if err != nil {
			t.Fatal(err)
		}
		jobs := []*hub.OutboundJob{}
		orgDB, _ := hub.OrgDB(ctx, org)
		_, _ = orgDB.Query("source-outbound-job").GetAll(&jobs)
		shown := held.LastError
		if refused != nil {
			shown += refused.Error()
		}
		for _, j := range jobs {
			shown += j.LastError
		}
		if !strings.Contains(shown, "could not be reached") {
			t.Fatalf("%s: nothing was refused: %q", address, shown)
		}
		for _, detail := range []string{"127.0.0.1", "169.254", "10.1.2.3", "::1", "resolves", "dial", "loopback"} {
			if strings.Contains(shown, detail) {
				t.Errorf("%s: the tenant is told %q: %s", address, detail, shown)
			}
		}
	}
}
