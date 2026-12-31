// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify/shopifytest"
)

// A shop uninstalled while its token is being renewed stays uninstalled.
func TestARefreshDoesNotBringBackAnUninstalledShop(t *testing.T) {
	e := newPixelEnv(t)
	ctx := context.Background()
	e.on()
	if _, err := hub.RegisterSource(ctx, hub.RegisterInput{OrgId: roOrg, Provider: hub.ProviderShopify, Shop: roShop,
		Credentials: &hub.SourceCredentials{AccessToken: "shpat_token", RefreshToken: "r", ExpiresAt: time.Unix(1, 0)}}); err != nil {
		t.Fatal(err)
	}
	e.shop.OnGrant = func(string) {
		e.shop.OnGrant = nil
		code, body, err := e.shop.Deliver(shopifytest.Delivery{Topic: "app/uninstalled", Payload: map[string]any{"myshopify_domain": roShop}})
		if err != nil || code != http.StatusOK {
			t.Errorf("uninstalled = %d %s %v", code, body, err)
		}
	}
	if code, body := e.ask(http.MethodDelete); code == http.StatusOK {
		t.Fatalf("off on an uninstalled shop = %d %s", code, body)
	}
	if s := e.held(); s.Status != hub.StatusUninstalled || s.SealedCredential != "" {
		t.Fatalf("brought back: %s, token held %v", s.Status, s.SealedCredential != "")
	}
}
