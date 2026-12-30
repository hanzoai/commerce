// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"hanzo.ai/commerce/source/hub"
)

// A basket reaches Shopify's checkout only whole, only for its owner, and only
// through the one connected store.
func TestCheckoutRefusals(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	v := e.sell(50, 501, "TEE", 9)
	sessions := func(b *buyer, body string) int {
		code, _ := b.call(http.MethodPost, "/v1/checkout/sessions", body)
		return code
	}
	ann := e.basket("", 1, v)
	if got := sessions(ann, fmt.Sprintf(`{"cartId":%q,"sourceId":"shopify_other"}`, ann.cart)); got != http.StatusConflict {
		t.Errorf("a store the org has not connected = %d", got)
	}
	if got := sessions(&buyer{e: e}, fmt.Sprintf(`{"cartId":%q}`, ann.cart)); got != http.StatusNotFound {
		t.Errorf("someone without the basket's secret = %d", got)
	}
	mixed := e.basket("", 1, v, e.local("NOT-ON-SHOPIFY"))
	if got := sessions(mixed, fmt.Sprintf(`{"cartId":%q}`, mixed.cart)); got != http.StatusConflict {
		t.Errorf("a basket with a part Shopify does not sell = %d", got)
	}
	if err := hub.DisconnectSource(context.Background(), e.org.Name, e.src.SourceId, hub.StatusDisconnected); err != nil {
		t.Fatal(err)
	}
	if got := sessions(ann, fmt.Sprintf(`{"cartId":%q}`, ann.cart)); got != http.StatusServiceUnavailable {
		t.Errorf("a disconnected store = %d", got)
	}
}
