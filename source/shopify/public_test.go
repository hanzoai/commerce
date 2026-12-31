// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/source/hub"
)

// Every address a browser or Shopify is sent to begins with the base this
// server was given; with none, the routes refuse.
func TestAddressesComeFromTheHost(t *testing.T) {
	const base = "http://127.0.0.1:8080"
	before := hub.PublicURL()
	t.Cleanup(func() { hub.SetPublicURL(before) })
	e := newShopEnv(t, hub.SyncBidirectional, "marketing")

	for _, none := range []string{"", "http://api.example.com", "ftp://x", "https://u:p@x", "api.hanzo.ai"} {
		hub.SetPublicURL(none)
		if got := hub.PublicURL(); got != "" {
			t.Fatalf("%q names %q", none, got)
		}
	}
	for _, path := range []string{"/app", "/session", "/link", "/callback", "/webhook", "/flow", "/pixel", "/app/overview"} {
		method := http.MethodPost
		if strings.HasPrefix(path, "/app") {
			method = http.MethodGet
		}
		res, err := e.app.Test(httptest.NewRequest(method, "/v1/source/shopify"+path, strings.NewReader(`{}`)))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		if res.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "EmbedConfig.PublicURL") {
			t.Fatalf("%s with no base = %d %s", path, res.StatusCode, body)
		}
	}

	hub.SetPublicURL(base + "/")
	e.shop.ClientID = roClientID
	token, err := e.shop.SessionToken(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body string, staff bool) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		if staff {
			req.Header.Del("Authorization")
			for k, v := range map[string]string{"X-Org-Id": roOrg, "X-User-Id": "usr_1", "X-User-Owner": roOrg, "X-User-IsOrgAdmin": "true"} {
				req.Header.Set(k, v)
			}
		}
		res, err := e.app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		out, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(out)
	}

	// Sign-in comes back here.
	code, body := call(http.MethodPost, "/v1/source/shopify/link", `{}`, false)
	var link struct{ URL string }
	if code != http.StatusOK || json.Unmarshal([]byte(body), &link) != nil {
		t.Fatalf("link = %d %s", code, body)
	}
	u, _ := url.Parse(link.URL)
	if got := u.Query().Get("redirect_uri"); got != base+"/v1/source/shopify/callback" {
		t.Fatalf("redirect = %q", got)
	}
	// The pixel writes here.
	if code, body = call(http.MethodPost, "/v1/source/shopify/pixel", `{"key":"pk-demo"}`, false); code != http.StatusOK {
		t.Fatalf("pixel = %d %s", code, body)
	}
	visit := httptest.NewRecorder()
	e.shop.ServeHTTP(visit, httptest.NewRequest(http.MethodGet, "/admin/visit", nil))
	if page := visit.Body.String(); !strings.Contains(page, `"endpoint":"`+base+`/v1/event"`) || strings.Contains(page, "hanzo.ai") {
		t.Fatalf("pixel settings: %s", page)
	}
	// Shopify's webhooks come here.
	staff := e.app.Group("/staff")
	staff.Use(middleware.RequestContext())
	hub.MountRoutes(staff, hub.NewEngine())
	// The reconcile runs behind the answer: wait it out, or it outlives the test
	// and reads what the next one is replacing.
	synced := func() time.Time {
		now, err := hub.GetSource(context.Background(), roOrg, e.src.SourceId)
		if err != nil {
			t.Fatal(err)
		}
		return now.LastSyncedAt
	}
	last := synced()
	defer func() {
		for deadline := time.Now().Add(10 * time.Second); !synced().After(last) && time.Now().Before(deadline); {
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(100 * time.Millisecond) // the lease is released after it
	}()
	if code, body = call(http.MethodPost, "/staff/sources/"+e.src.SourceId+"/reconcile", `{}`, true); code/100 != 2 {
		t.Fatalf("reconcile = %d %s", code, body)
	}
	src, _ := hub.LookupByShop(context.Background(), hub.ProviderShopify, roShop)
	held, _ := hub.GetSource(context.Background(), roOrg, src.SourceId)
	if held.WebhookURL != base+"/staff/shopify/webhook" {
		t.Fatalf("webhook address = %q", held.WebhookURL)
	}
}
