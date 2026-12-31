// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hanzo.ai/commerce/source/hub"
)

// The pixel goes off as it went on: in Shopify first, then here; twice is once;
// and the shop's visits are no longer heard.
func TestThePixelIsSwitchedOff(t *testing.T) {
	e := newShopEnv(t, hub.SyncBidirectional, hub.WriteMarketing)
	e.shop.ClientID = roClientID
	call := func(method, body string) (int, string) {
		token, err := e.shop.SessionToken(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, "/v1/source/shopify/pixel", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := e.app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		out, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(out)
	}
	visit := func() int {
		w := httptest.NewRecorder()
		e.shop.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/admin/events", strings.NewReader(`{"batch":[]}`)))
		return len(e.shop.Captured())
	}
	on := func() bool {
		src, err := hub.LookupByShop(context.Background(), hub.ProviderShopify, roShop)
		if err != nil {
			t.Fatal(err)
		}
		held, _ := hub.GetSource(context.Background(), roOrg, src.SourceId)
		return held.PixelKey != "" || held.PixelExternalId != ""
	}

	if code, body := call(http.MethodPost, `{"key":"pk-demo"}`); code != http.StatusOK || !strings.Contains(body, `"pixel":true`) {
		t.Fatalf("on = %d %s", code, body)
	}
	if visit() != 1 {
		t.Fatal("an installed pixel is not heard")
	}

	// Shopify refuses: it stays on, and says so.
	e.shop.RefusePixelRemoval("try later")
	if code, body := call(http.MethodDelete, ""); code != http.StatusBadGateway || !on() {
		t.Fatalf("a refused removal = %d %s, recorded on %v", code, body, on())
	}
	e.shop.RefusePixelRemoval("")

	// Staff switched marketing writes off since: the pixel can still be removed.
	none := []string{}
	if _, err := hub.RegisterSource(context.Background(), hub.RegisterInput{OrgId: roOrg, Provider: hub.ProviderShopify, Shop: roShop, Writes: &none}); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if code, body := call(http.MethodDelete, ""); code != http.StatusOK || !strings.Contains(body, `"pixel":false`) || on() {
			t.Fatalf("off %d = %d %s", i, code, body)
		}
	}
	if got := e.shop.Count("webPixelDelete"); got != 2 { // the refused one and the one that removed it
		t.Fatalf("asked Shopify %d times", got)
	}
	if visit() != 1 {
		t.Fatal("an event after off was recorded")
	}
	req := httptest.NewRequest(http.MethodDelete, "/v1/source/shopify/pixel", nil)
	req.Header.Set("Authorization", "Bearer forged")
	if res, err := e.app.Test(req); err != nil || res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("forged = %v %v", res.StatusCode, err)
	}
}
