// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"testing"

	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
)

// A shop copied before options were read gains them at the next reconcile, with
// no webhook, once; whether or not commerce writes to it.
func TestAnOlderCopyIsReadAgain(t *testing.T) {
	for _, mode := range []string{hub.SyncIngestOnly, hub.SyncBidirectional} {
		t.Run(mode, func(t *testing.T) {
			e := newShopEnv(t, mode)
			e.shop.Add(splitter(70))
			ctx := context.Background()
			driver := shopify.NewDriver(e.net.Client())
			engine := hub.NewEngine()
			engine.RegisterDriver(driver)

			// As it was copied before: no options, no mapping version.
			products, _, err := driver.Pull(ctx, &hub.StoreSource{Shop: roShop}, hub.SourceCredentials{AccessToken: "t"})
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range products {
				p.Options, p.Mapping = nil, 0
				for i := range p.Variants {
					p.Variants[i].Options = nil
				}
				if _, _, err := engine.IngestProduct(ctx, roOrg, e.src.SourceId, p); err != nil {
					t.Fatal(err)
				}
			}
			if err := hub.Update(ctx, roOrg, e.src.SourceId, func(s *hub.StoreSource) { s.ImportStage = hub.ImportDone }); err != nil {
				t.Fatal(err)
			}
			pass := func() map[string]int {
				counts, err := engine.ReconcileSource(ctx, roOrg, e.src.SourceId)
				if err != nil {
					t.Fatal(err)
				}
				return counts
			}
			if got := pass()["backfilled"]; got != len(products) || got == 0 {
				t.Fatalf("backfilled %d of %d", got, len(products))
			}
			checkChooser(t, e, "backfill")
			if got := pass()["backfilled"]; got != 0 {
				t.Fatalf("read again: %d", got)
			}
			src, _ := hub.GetSource(ctx, roOrg, e.src.SourceId)
			if src.Backfilled != len(products) {
				t.Fatalf("source counts %d", src.Backfilled)
			}
		})
	}
}
