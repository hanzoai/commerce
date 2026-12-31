// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"testing"

	"hanzo.ai/commerce/source/hub"
)

// A key left to be revoked is revoked when another organization takes the shop
// on, or by a later sweep if it cannot be then.
func TestAKeyOutlivesNoTakeover(t *testing.T) {
	for _, down := range []bool{false, true} {
		e := newPixelEnv(t)
		ctx := context.Background()
		key := e.on()
		e.keys.down = true
		if err := hub.DisconnectSource(ctx, roOrg, e.src.SourceId, hub.StatusDisconnected); err != nil {
			t.Fatal(err)
		}
		e.keys.down = down
		if _, err := hub.RegisterSource(ctx, hub.RegisterInput{OrgId: "othercorp", Provider: hub.ProviderShopify, Shop: roShop,
			SyncMode: hub.SyncIngestOnly, Proven: true, Credentials: &hub.SourceCredentials{AccessToken: "shpat_other"}}); err != nil {
			t.Fatal(err)
		}
		if !down && e.keys.accepts(key) {
			t.Fatal("taken over with the old organization's key still accepted")
		}
		e.keys.down = false
		hub.NewEngine().Sweep(ctx)
		if e.keys.accepts(key) {
			t.Fatalf("down=%v: the old organization's key is accepted for ever", down)
		}
	}
}
