// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"errors"
	"testing"

	"hanzo.ai/commerce/source/hub"
)

// A shop does not pass to another organization while the old one's pixel key is
// still accepted: the hand-over waits, and works once the key is ended.
func TestAHandOverWaitsForTheKey(t *testing.T) {
	e := newPixelEnv(t)
	ctx := context.Background()
	key := e.on()
	e.keys.down = true
	if err := hub.DisconnectSource(ctx, roOrg, e.src.SourceId, hub.StatusDisconnected); err != nil {
		t.Fatal(err)
	}
	take := func() error {
		_, err := hub.RegisterSource(ctx, hub.RegisterInput{OrgId: "othercorp", Provider: hub.ProviderShopify, Shop: roShop,
			SyncMode: hub.SyncIngestOnly, Proven: true, Credentials: &hub.SourceCredentials{AccessToken: "shpat_other"}})
		return err
	}
	holder := func() string {
		src, err := hub.LookupByShop(ctx, hub.ProviderShopify, roShop)
		if err != nil {
			t.Fatal(err)
		}
		return src.OrgId
	}
	if err := take(); !errors.Is(err, hub.ErrKeyStillLive) || holder() != roOrg || !e.keys.accepts(key) {
		t.Fatalf("with the key still accepted: %v, held by %s", err, holder())
	}
	e.keys.down = false
	if err := take(); err != nil || holder() != "othercorp" || e.keys.accepts(key) {
		t.Fatalf("once it can be ended: %v, held by %s, accepted %v", err, holder(), e.keys.accepts(key))
	}
}
