// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"net/http"
	"strings"
	"testing"

	"hanzo.ai/commerce/source/hub"
)

// A variant Shopify counts and has none of is refused at the basket, not first at
// checkout.
func TestAVariantShopifyHasNoneOfCannotBeAdded(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	v := e.sell(60, 601, "GONE", 0)
	b := e.basket("", 1)
	code, body := b.call(http.MethodPost, "/v1/store/carts/"+b.cart+"/line-items", `{"variant_id":"`+v+`","quantity":1}`)
	if code != http.StatusConflict || !strings.Contains(body, "in stock") {
		t.Fatalf("adding a sold-out variant = %d: %s", code, body)
	}
}
