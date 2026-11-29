// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zap-proto/zip"

	"github.com/hanzoai/commerce/middleware"
	"github.com/hanzoai/commerce/middleware/iammiddleware"
	"github.com/hanzoai/commerce/source/hub"
	"github.com/hanzoai/commerce/source/shopify"
)

const (
	roClientID     = "0123456789abcdef0123456789abcdef"
	roClientSecret = "shpss_test_secret_key_for_hmac_verification"
	roShop         = "carbondistrict.myshopify.com"
	roOrg          = "carbon-district"
)

// readOnlyHarness is the Shopify app mounted against a mock Shopify that
// grants the given access scopes and records every Admin GraphQL call.
type readOnlyHarness struct {
	t       *testing.T
	app     *zip.App
	mock    *httptest.Server
	jwt     string
	mu      sync.Mutex
	queries []string
}

func newReadOnlyHarness(t *testing.T, scopes []string) *readOnlyHarness {
	t.Helper()
	setupShopifyTestDB(t)
	_ = iammiddleware.Init(nil)
	now := time.Unix(1793016000, 0)

	h := &readOnlyHarness{t: t}
	h.mock = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/admin/oauth/access_token" {
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "shpat_exchanged"})
			return
		}
		var req struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		h.mu.Lock()
		h.queries = append(h.queries, req.Query)
		h.mu.Unlock()
		switch {
		case strings.Contains(req.Query, "accessScopes"):
			handles := make([]map[string]string, 0, len(scopes))
			for _, sc := range scopes {
				handles = append(handles, map[string]string{"handle": sc})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"currentAppInstallation": map[string]any{"accessScopes": handles},
			}})
		case strings.Contains(req.Query, "webPixelCreate"):
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"webPixelCreate": map[string]any{"webPixel": map[string]any{"id": "gid://shopify/WebPixel/1"}, "userErrors": []any{}},
			}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{}})
		}
	}))
	t.Cleanup(h.mock.Close)

	h.app = zip.New(zip.Config{DisableStartupMessage: true})
	v1 := h.app.Group("/v1")
	v1.Use(middleware.RequestContext())
	svc := shopify.NewService(shopify.Config{ClientID: roClientID, ClientSecret: roClientSecret}, hub.NewEngine(), h.mock.Client())
	svc.Now = func() time.Time { return now }
	svc.MountRoutes(v1.Group("/source"))

	jwt, err := shopify.SignSessionToken(shopify.SessionClaims{
		Issuer: "https://" + roShop + "/admin", Dest: "https://" + roShop, Audience: roClientID,
		Subject: "42", Iat: now.Unix(), Nbf: now.Unix() - 5, Exp: now.Unix() + 60,
	}, roClientSecret)
	if err != nil {
		t.Fatalf("SignSessionToken: %v", err)
	}
	h.jwt = jwt
	return h
}

func (h *readOnlyHarness) do(req *http.Request) (int, string) {
	h.t.Helper()
	resp, err := h.app.Test(req)
	if err != nil {
		h.t.Fatalf("%s %s: %v", req.Method, req.URL.Path, err)
	}
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (h *readOnlyHarness) appRequest(path, body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+h.jwt)
	return req
}

// connect runs /link then /callback as the org admin; fields are merged into
// the callback body beside the link state and the mock endpoint.
func (h *readOnlyHarness) connect(fields map[string]any) (int, string) {
	h.t.Helper()
	code, body := h.do(h.appRequest("/v1/source/shopify/link", `{}`))
	if code != http.StatusOK {
		h.t.Fatalf("/link = %d: %s", code, body)
	}
	var link struct {
		State string `json:"state"`
	}
	_ = json.Unmarshal([]byte(body), &link)
	cb := map[string]any{"state": link.State, "endpointUrl": h.mock.URL}
	for k, v := range fields {
		cb[k] = v
	}
	raw, _ := json.Marshal(cb)
	req := httptest.NewRequest(http.MethodPost, "/v1/source/shopify/callback", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Org-Id", roOrg)
	req.Header.Set("X-User-Id", "usr_1")
	req.Header.Set("X-User-Owner", roOrg)
	req.Header.Set("X-User-IsOrgAdmin", "true")
	return h.do(req)
}

func (h *readOnlyHarness) sawQuery(substr string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, q := range h.queries {
		if strings.Contains(q, substr) {
			return true
		}
	}
	return false
}

// The IAM redirect that completes linking carries no syncMode. That used to
// connect the store bidirectionally, so the next product edit in Hanzo was
// queued for the live store. A store linked without a mode is ingest-only.
func TestCallbackWithoutSyncModeConnectsIngestOnly(t *testing.T) {
	h := newReadOnlyHarness(t, []string{"read_products"})
	if code, body := h.connect(nil); code != http.StatusOK {
		t.Fatalf("/callback = %d: %s", code, body)
	}
	src, err := hub.LookupByShop(context.Background(), hub.ProviderShopify, roShop)
	if err != nil {
		t.Fatalf("LookupByShop: %v", err)
	}
	if src.SyncMode != hub.SyncIngestOnly {
		t.Fatalf("store linked without a mode has syncMode %q, want %q", src.SyncMode, hub.SyncIngestOnly)
	}

	if err := hub.NewEngine().FanOutProduct(context.Background(), roOrg, "", hub.CanonicalProduct{
		CanonicalId: "prod_hood", SKU: "CD-HOOD", Name: "Carbon Bonnet", Currency: "EUR", PriceCents: 120000, Available: true,
	}); err != nil {
		t.Fatalf("FanOutProduct: %v", err)
	}
	jobs, err := hub.ListPendingJobs(context.Background(), roOrg, src.SourceId, 0)
	if err != nil {
		t.Fatalf("ListPendingJobs: %v", err)
	}
	if len(jobs) != 0 {
		t.Fatalf("a product write queued %d jobs for the linked store, want 0", len(jobs))
	}
}

// Installing the web pixel writes to the store (webPixelCreate/Update). A
// store that may not publish must not be written to, pixel included.
func TestPixelRefusedWhenSourceMayNotPublish(t *testing.T) {
	h := newReadOnlyHarness(t, []string{"read_products"})
	if code, body := h.connect(map[string]any{"syncMode": hub.SyncIngestOnly, "accessToken": "shpat_read_only"}); code != http.StatusOK {
		t.Fatalf("/callback = %d: %s", code, body)
	}
	code, body := h.do(h.appRequest("/v1/source/shopify/pixel", `{"key":"pk-live-carbon123"}`))
	if code != http.StatusForbidden {
		t.Fatalf("/pixel on an ingest-only store = %d (%s), want 403", code, body)
	}
	if h.sawQuery("webPixel") {
		t.Fatal("/pixel sent a webPixel mutation to an ingest-only store")
	}
	src, _ := hub.LookupByShop(context.Background(), hub.ProviderShopify, roShop)
	if src == nil || src.PixelKey != "" {
		t.Fatalf("a refused pixel still recorded a key: %+v", src)
	}
}

// An ingest-only store must be connected with a token that cannot write: the
// granted scopes are read from Shopify at connect time.
func TestIngestOnlyConnectRefusesWriteScopedToken(t *testing.T) {
	h := newReadOnlyHarness(t, []string{"read_products", "write_products", "read_orders"})
	code, body := h.connect(map[string]any{"syncMode": hub.SyncIngestOnly, "accessToken": "shpat_can_write"})
	if code != http.StatusForbidden {
		t.Fatalf("ingest-only connect with write_products = %d (%s), want 403", code, body)
	}
	if !strings.Contains(body, "write_products") {
		t.Fatalf("refusal does not name the write scope: %s", body)
	}
	if !h.sawQuery("accessScopes") {
		t.Fatal("connect did not read the token's granted scopes")
	}
	if _, err := hub.LookupByShop(context.Background(), hub.ProviderShopify, roShop); err == nil {
		t.Fatal("a refused connect stored the source")
	}
}

func TestIngestOnlyConnectAcceptsReadOnlyToken(t *testing.T) {
	h := newReadOnlyHarness(t, []string{"read_products", "read_orders", "read_customers"})
	if code, body := h.connect(map[string]any{"syncMode": hub.SyncIngestOnly, "accessToken": "shpat_read_only"}); code != http.StatusOK {
		t.Fatalf("ingest-only connect with read scopes = %d: %s", code, body)
	}
	if !h.sawQuery("accessScopes") {
		t.Fatal("connect did not read the token's granted scopes")
	}
}

// The App Home exchanges a session for an offline token after linking. On an
// ingest-only store that token is kept only if it cannot write.
func TestSessionExchangeRefusesWriteScopedTokenForIngestOnly(t *testing.T) {
	h := newReadOnlyHarness(t, []string{"read_products", "write_inventory"})
	if code, body := h.connect(map[string]any{"syncMode": hub.SyncIngestOnly}); code != http.StatusOK {
		t.Fatalf("/callback = %d: %s", code, body)
	}
	code, body := h.do(h.appRequest("/v1/source/shopify/session", `{}`))
	if code != http.StatusForbidden {
		t.Fatalf("/session with a write-scoped exchanged token = %d (%s), want 403", code, body)
	}
	src, err := hub.LookupByShop(context.Background(), hub.ProviderShopify, roShop)
	if err != nil {
		t.Fatalf("LookupByShop: %v", err)
	}
	creds, _ := hub.OpenCredentials(context.Background(), src.OrgId, src.SourceId, src.SealedCredential)
	if creds.AccessToken != "" {
		t.Fatal("a write-scoped token was stored on an ingest-only store")
	}
}

// Shopify scopes are an allow-list: customer_write_* (Customer Account API)
// writes too, though it does not start with write_.
func TestIngestOnlyConnectRefusesCustomerWriteScope(t *testing.T) {
	h := newReadOnlyHarness(t, []string{"read_products", "customer_write_customers"})
	code, body := h.connect(map[string]any{"syncMode": hub.SyncIngestOnly, "accessToken": "shpat_customer_write"})
	if code != http.StatusForbidden || !strings.Contains(body, "customer_write_customers") {
		t.Fatalf("ingest-only connect with customer_write_customers = %d (%s), want 403 naming it", code, body)
	}
}

// Uninstalling and reinstalling the app must not resume writing to the store:
// the App Home does not take a token for an uninstalled store, and a relink
// without a mode is ingest-only, not the mode it had before.
func TestReinstallDoesNotResumeWriting(t *testing.T) {
	h := newReadOnlyHarness(t, []string{"read_products", "write_products"})
	ctx := context.Background()
	if code, body := h.connect(map[string]any{"syncMode": hub.SyncBidirectional}); code != http.StatusOK {
		t.Fatalf("/callback = %d: %s", code, body)
	}
	src, err := hub.LookupByShop(ctx, hub.ProviderShopify, roShop)
	if err != nil {
		t.Fatalf("LookupByShop: %v", err)
	}
	if err := hub.DisconnectSource(ctx, roOrg, src.SourceId, hub.StatusUninstalled); err != nil {
		t.Fatalf("DisconnectSource: %v", err)
	}

	if code, body := h.do(h.appRequest("/v1/source/shopify/session", `{}`)); code != http.StatusOK {
		t.Fatalf("/session = %d: %s", code, body)
	}
	after, _ := hub.LookupByShop(ctx, hub.ProviderShopify, roShop)
	if after == nil || after.Status != hub.StatusUninstalled {
		t.Fatalf("/session reactivated an uninstalled store: %+v", after)
	}
	if creds, _ := hub.OpenCredentials(ctx, after.OrgId, after.SourceId, after.SealedCredential); creds.AccessToken != "" {
		t.Fatal("/session stored a token on an uninstalled store")
	}

	if code, body := h.connect(nil); code != http.StatusOK {
		t.Fatalf("relink = %d: %s", code, body)
	}
	relinked, _ := hub.LookupByShop(ctx, hub.ProviderShopify, roShop)
	if relinked == nil || relinked.SyncMode != hub.SyncIngestOnly || relinked.SourceId != src.SourceId {
		t.Fatalf("relink without a mode = %+v, want the same source, ingest-only", relinked)
	}
}
