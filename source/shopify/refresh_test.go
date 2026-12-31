// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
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

// A renewed token that is refused too leaves nothing to renew from, so opening
// the app takes a new one by exchanging its session token.
func TestReopeningTheAppRecovers(t *testing.T) {
	e := newPixelEnv(t)
	ctx := context.Background()
	e.on()
	if _, err := hub.RegisterSource(ctx, hub.RegisterInput{OrgId: roOrg, Provider: hub.ProviderShopify, Shop: roShop,
		Credentials: &hub.SourceCredentials{AccessToken: "shpat_token", RefreshToken: "r"}}); err != nil {
		t.Fatal(err)
	}
	// The shop accepts only what a new token exchange gives.
	e.shop.Exchanged = "shpat_exchanged"
	e.shop.Change(func(d *shopifytest.Data) { d.Token = "shpat_exchanged" })
	if code, body := e.ask(http.MethodDelete); code != http.StatusBadGateway {
		t.Fatalf("off = %d %s", code, body)
	}
	token, err := e.shop.SessionToken(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/source/shopify/session", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+token)
	if res, err := e.app.Test(req); err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("session = %v %v", res.StatusCode, err)
	}
	if code, body := e.ask(http.MethodDelete); code != http.StatusOK || e.installed() {
		t.Fatalf("off after reopening = %d %s", code, body)
	}
}
