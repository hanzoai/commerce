// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
	"hanzo.ai/commerce/source/shopify/shopifytest"
)

// The double as admin: its token opens the app's routes, the pixel switched on
// there is the one a visit runs, and what it sends is kept.
func TestTheDoubleAsShopifyAdmin(t *testing.T) {
	e := newShopEnv(t, hub.SyncBidirectional, "marketing")
	e.shop.ClientID, e.shop.App = roClientID, "http://127.0.0.1:8080/v1/source/shopify/app"
	ask := func(method, path, origin, body string) (int, string) {
		req := httptest.NewRequest(method, "http://"+roShop+path, strings.NewReader(body))
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		e.shop.ServeHTTP(w, req)
		out, _ := io.ReadAll(w.Body)
		return w.Code, string(out)
	}
	call := func(method, path, token, body string) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		res, err := e.app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		out, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(out)
	}
	if code, page := ask("GET", "/admin/apps/hanzo", "", ""); code != 200 || !strings.Contains(page, "<iframe") {
		t.Fatalf("admin = %d %s", code, page)
	}
	if code, _ := ask("GET", "/admin/token", "https://evil.example", ""); code != http.StatusForbidden {
		t.Fatalf("another origin read a token: %d", code)
	}
	code, token := ask("GET", "/admin/token", "http://127.0.0.1:8080", "")
	if code != 200 {
		t.Fatalf("token = %d", code)
	}

	// A sale of this shop, and a test order that is not one.
	e.ok("orders/paid", e.shop.Payload(shopifytest.Order{ID: 71, Updated: time.Now(), Lines: []shopifytest.Line{}}))
	e.ok("orders/paid", e.shop.Payload(shopifytest.Order{ID: 72, Updated: time.Now(), Test: true}))
	code, body := call("GET", "/v1/source/shopify/app/overview", token, "")
	var seen shopify.Overview
	if code != 200 || json.Unmarshal([]byte(body), &seen) != nil {
		t.Fatalf("overview = %d %s", code, body)
	}
	if !seen.Connected || seen.Pixel || seen.Sales.Orders != 1 || seen.Sales.Net["eur"] != 1000 || seen.Sales.Days[time.Now().UTC().Format("2006-01-02")] != 1 || !slices.Equal(seen.Writes, []string{"marketing"}) {
		t.Fatalf("overview = %+v", seen)
	}
	if strings.Contains(body, "@") {
		t.Fatalf("the overview names a person: %s", body)
	}
	if code, _ := call("GET", "/v1/source/shopify/app/overview", "forged", ""); code != http.StatusUnauthorized {
		t.Fatalf("forged = %d", code)
	}

	if _, page := ask("GET", "/admin/visit", "", ""); !strings.Contains(page, "No pixel is installed.") {
		t.Fatalf("visit = %s", page)
	}
	if code, body = call("POST", "/v1/source/shopify/pixel", token, `{"key":"pk-demo"}`); code != 200 {
		t.Fatalf("pixel = %d %s", code, body)
	}
	if _, page := ask("GET", "/admin/visit", "", ""); !strings.Contains(page, "pk-demo") {
		t.Fatalf("visit = %s", page)
	}
	if code, src := ask("GET", "/admin/pixel/index.js", "", ""); code != 200 || !strings.Contains(src, "register(") {
		t.Fatalf("pixel source = %d", code)
	}
	ask("POST", "/admin/events", "", `{"batch":[{"event":"page_viewed"}]}`)
	if got := e.shop.Captured(); len(got) != 1 {
		t.Fatalf("events = %s", got)
	}
}

// With no double, the page is Shopify's own.
func TestTheAppPageLoadsShopifysBridge(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	res, err := e.app.Test(httptest.NewRequest("GET", "/v1/source/shopify/app", nil))
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(page), "https://cdn.shopify.com/shopifycloud/app-bridge.js") ||
		strings.Contains(res.Header.Get("Content-Security-Policy"), "127.0.0.1") {
		t.Fatalf("page = %s", page)
	}
}
