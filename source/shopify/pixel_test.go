// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
	"hanzo.ai/commerce/source/shopify/shopifytest"
)

type pixelEnv struct {
	*shopEnv
	keys *pixelKeys
}

func newPixelEnv(t *testing.T) *pixelEnv {
	t.Helper()
	e := &pixelEnv{shopEnv: newShopEnv(t, hub.SyncBidirectional, hub.WriteMarketing), keys: newPixelKeys()}
	e.shop.ClientID = roClientID
	before := hub.Keys()
	hub.SetPixelKeys(e.keys)
	t.Cleanup(func() { hub.SetPixelKeys(before) })
	return e
}

func (e *pixelEnv) ask(method string) (int, string) {
	e.t.Helper()
	token, err := e.shop.SessionToken(time.Now())
	if err != nil {
		e.t.Fatal(err)
	}
	req := httptest.NewRequest(method, "/v1/source/shopify/pixel", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := e.app.Test(req)
	if err != nil {
		e.t.Fatal(err)
	}
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(out)
}

func (e *pixelEnv) on() string {
	e.t.Helper()
	if code, body := e.ask(http.MethodPost); code != http.StatusOK || !strings.Contains(body, `"pixel":true`) {
		e.t.Fatalf("on = %d %s", code, body)
	}
	return e.held().PixelKey
}

func (e *pixelEnv) held() *hub.StoreSource {
	e.t.Helper()
	s, err := hub.GetSource(context.Background(), roOrg, e.src.SourceId)
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

func (e *pixelEnv) installed() bool {
	w := httptest.NewRecorder()
	e.shop.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/visit", nil))
	return !strings.Contains(w.Body.String(), "No pixel is installed.")
}

// Off is answered only when Shopify has removed the pixel and its key is ended;
// a second off is the same answer.
func TestThePixelIsSwitchedOff(t *testing.T) {
	e := newPixelEnv(t)
	key := e.on()
	if !e.installed() || !e.keys.accepts(key) {
		t.Fatal("not on")
	}
	e.shop.RefusePixelRemoval("try later")
	if code, body := e.ask(http.MethodDelete); code != http.StatusBadGateway || !strings.Contains(body, "still on") || !e.installed() || e.held().PixelKey == "" {
		t.Fatalf("a refused removal = %d %s", code, body)
	}
	e.shop.RefusePixelRemoval("")

	// The key cannot be ended: not off yet.
	e.keys.down = true
	if code, body := e.ask(http.MethodDelete); code != http.StatusBadGateway || e.held().PixelKey == "" {
		t.Fatalf("with the keys down = %d %s", code, body)
	}
	e.keys.down = false

	// Writes switched off since do not stop it being removed.
	none := []string{}
	if _, err := hub.RegisterSource(context.Background(), hub.RegisterInput{OrgId: roOrg, Provider: hub.ProviderShopify, Shop: roShop, Writes: &none}); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if code, body := e.ask(http.MethodDelete); code != http.StatusOK || !strings.Contains(body, `"pixel":false`) {
			t.Fatalf("off %d = %d %s", i, code, body)
		}
	}
	if e.installed() || e.keys.accepts(key) || e.held().PixelKey != "" {
		t.Fatal("something of the pixel is left")
	}
}

// Credentials that cannot be used stop both switches: what was recorded stays,
// and off is never answered while Shopify still has the pixel.
func TestNoFalseOff(t *testing.T) {
	e := newPixelEnv(t)
	e.on()
	id, good := e.held().PixelExternalId, e.held().SealedCredential
	if err := hub.Update(context.Background(), roOrg, e.src.SourceId, func(s *hub.StoreSource) { s.SealedCredential = "unreadable" }); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodPost, http.MethodDelete, http.MethodDelete} {
		if code, body := e.ask(method); code != http.StatusBadGateway {
			t.Fatalf("%s with broken credentials = %d %s", method, code, body)
		}
	}
	if !e.installed() || e.held().PixelExternalId != id {
		t.Fatalf("recorded id %q, was %q", e.held().PixelExternalId, id)
	}

	// Even with nothing recorded, Shopify is asked before off is said.
	if err := hub.Update(context.Background(), roOrg, e.src.SourceId, func(s *hub.StoreSource) {
		s.SealedCredential, s.PixelExternalId, s.PixelKey = good, "", ""
	}); err != nil {
		t.Fatal(err)
	}
	if code, body := e.ask(http.MethodDelete); code != http.StatusOK || e.installed() {
		t.Fatalf("off = %d %s, installed %v", code, body, e.installed())
	}
}

// Disconnecting takes the pixel and the subscriptions out of the shop before the
// token goes; if it cannot, the shop stays connected to be tried again.
func TestDisconnectRemovesWhatWasInstalled(t *testing.T) {
	e := newPixelEnv(t)
	ctx := context.Background()
	key := e.on()
	engine := hub.NewEngine()
	engine.RegisterDriver(shopify.NewDriver(e.net.Client()))
	if err := hub.Update(ctx, roOrg, e.src.SourceId, func(s *hub.StoreSource) {
		s.ImportStage, s.WebhookURL = hub.ImportDone, "https://api.example.test/webhook"
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ReconcileSource(ctx, roOrg, e.src.SourceId); err != nil {
		t.Fatal(err)
	}
	if len(e.shop.Subscriptions()) == 0 {
		t.Fatal("no subscriptions to remove")
	}

	e.shop.RefusePixelRemoval("try later")
	if err := hub.DisconnectSource(ctx, roOrg, e.src.SourceId, hub.StatusDisconnected); !errors.Is(err, hub.ErrStillInstalled) {
		t.Fatalf("disconnect = %v", err)
	}
	if s := e.held(); s.Status != hub.StatusActive || s.SealedCredential == "" || s.PixelKey != key {
		t.Fatalf("after a failed disconnect: %s %q", s.Status, s.PixelKey)
	}
	e.shop.RefusePixelRemoval("")
	if err := hub.DisconnectSource(ctx, roOrg, e.src.SourceId, hub.StatusDisconnected); err != nil {
		t.Fatal(err)
	}
	s := e.held()
	if e.installed() || len(e.shop.Subscriptions()) != 0 || e.keys.accepts(key) || s.SealedCredential != "" || s.PixelKey != "" || s.PixelExternalId != "" {
		t.Fatalf("left: installed %v, subscriptions %v, key live %v, record %q %q", e.installed(), e.shop.Subscriptions(), e.keys.accepts(key), s.PixelKey, s.PixelExternalId)
	}
}

// Shopify's own uninstall ends the key and clears the record; a key that cannot
// be ended has Shopify deliver it again.
func TestUninstallEndsTheKey(t *testing.T) {
	e := newPixelEnv(t)
	key := e.on()
	gone := func() int {
		code, _, err := e.shop.Deliver(shopifytest.Delivery{Topic: "app/uninstalled", Payload: map[string]any{"myshopify_domain": roShop}})
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	e.keys.down = true
	if code := gone(); code < 500 || e.held().PixelKey != key {
		t.Fatalf("with the keys down = %d, key %q", code, e.held().PixelKey)
	}
	e.keys.down = false
	if code := gone(); code != http.StatusOK {
		t.Fatalf("uninstalled = %d", code)
	}
	if s := e.held(); e.keys.accepts(key) || s.Status != hub.StatusUninstalled || s.PixelKey != "" || s.PixelExternalId != "" {
		t.Fatalf("left: %s %q %q", s.Status, s.PixelKey, s.PixelExternalId)
	}
}

// With no issuer the pixel is not switched on: a key nobody can end is not put
// in a shop.
func TestNoIssuerNoPixel(t *testing.T) {
	e := newPixelEnv(t)
	hub.SetPixelKeys(nil)
	if code, body := e.ask(http.MethodPost); code != http.StatusServiceUnavailable || e.installed() {
		t.Fatalf("= %d %s", code, body)
	}
}

// The app offers both switches.
func TestTheAppPageSwitchesThePixelBothWays(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	get := func(path string) string {
		res, err := e.app.Test(httptest.NewRequest(http.MethodGet, path, nil))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		return string(b)
	}
	if page := get("/v1/source/shopify/app"); !strings.Contains(page, `id="off"`) || strings.Contains(page, `id="key"`) {
		t.Fatal(page)
	}
	if js := get("/v1/source/shopify/app/app.js"); !strings.Contains(js, "pixel('DELETE')") {
		t.Fatal(js)
	}
}
