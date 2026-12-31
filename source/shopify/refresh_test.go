// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/middleware"

	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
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

// Two servers renewing the same refused token at once both succeed: one renews,
// the other uses what it stored, and neither says to reconnect.
func TestTwoServersRenewOnce(t *testing.T) {
	e := newPixelEnv(t)
	ctx := context.Background()
	e.on()
	if _, err := hub.RegisterSource(ctx, hub.RegisterInput{OrgId: roOrg, Provider: hub.ProviderShopify, Shop: roShop,
		Credentials: &hub.SourceCredentials{AccessToken: "shpat_token", RefreshToken: "r"}}); err != nil {
		t.Fatal(err)
	}
	second := zip.New(zip.Config{DisableStartupMessage: true})
	v1 := second.Group("/v1")
	v1.Use(middleware.RequestContext())
	shopify.NewService(shopify.Config{Apps: []shopify.App{{ID: roClientID, Secrets: []string{roClientSecret}}}}, hub.NewEngine(), e.net.Client()).MountRoutes(v1.Group("/source"))

	e.shop.OneUseRefresh = true
	e.shop.OnGrant = func(string) { time.Sleep(700 * time.Millisecond) }
	e.shop.Change(func(d *shopifytest.Data) { d.Token = "shpat_double" })
	off := func(app *zip.App) (int, string) {
		token, err := e.shop.SessionToken(time.Now())
		if err != nil {
			t.Error(err)
		}
		req := httptest.NewRequest(http.MethodDelete, "/v1/source/shopify/pixel", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := app.Test(req, zip.TestConfig{Timeout: 30 * time.Second})
		if err != nil {
			t.Error(err)
			return 0, ""
		}
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(body)
	}
	var wg sync.WaitGroup
	for _, app := range []*zip.App{e.app, second} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code, body := off(app); code != http.StatusOK {
				t.Errorf("off = %d %s", code, body)
			}
		}()
		time.Sleep(100 * time.Millisecond)
	}
	wg.Wait()
	creds, err := hub.OpenCredentials(ctx, roOrg, e.src.SourceId, e.held().SealedCredential)
	if err != nil || creds.AccessToken != "shpat_double" || !creds.ExpiresAt.After(time.Now()) || e.installed() {
		t.Fatalf("stored token %q expiring %v, installed %v, %v", creds.AccessToken, creds.ExpiresAt, e.installed(), err)
	}
	if got := len(e.shop.Grants()); got != 1 {
		t.Fatalf("renewed %d times", got)
	}
}
