// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/region"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/util/test/ae"
	"hanzo.ai/commerce/util/test/identity"
	"hanzo.ai/commerce/util/test/zipclient"
)

type storefrontCacheFixture struct {
	ctx       ae.Context
	cl        *zipclient.Client
	carbonOrg *organization.Organization
	carbonPub string
	carbonKey string
	acmeOrg   *organization.Organization
	acmePub   string
	acmeKey   string
}

func newStorefrontCacheFixture(t *testing.T) *storefrontCacheFixture {
	t.Helper()

	InvalidateStoreCatalogCache("")
	t.Cleanup(func() { InvalidateStoreCatalogCache("") })

	ctx := ae.NewContext()
	t.Cleanup(func() { ctx.Close() })

	sysDB := datastore.New(ctx)

	carbon := organization.New(sysDB)
	carbon.Name = "carbon"
	carbon.Enabled = true
	carbon.FullName = "Carbon District"
	if err := carbon.Create(); err != nil {
		t.Fatalf("create carbon org: %v", err)
	}
	carbonPub := identity.Key("carbon")
	middleware.SetPublishableKeyResolver(identity.Org)
	t.Cleanup(func() { middleware.SetPublishableKeyResolver(nil) })
	if err := carbon.Update(); err != nil {
		t.Fatalf("save carbon token: %v", err)
	}

	acme := organization.New(sysDB)
	acme.Name = "acme"
	acme.Enabled = true
	acme.FullName = "Acme Corp"
	if err := acme.Create(); err != nil {
		t.Fatalf("create acme org: %v", err)
	}
	acmePub := identity.Key("acme")
	if err := acme.Update(); err != nil {
		t.Fatalf("save acme token: %v", err)
	}

	// Seed carbon region + product.
	carbonDB := datastore.NewNamespaced(carbon.Namespaced(ctx))
	carbonReg := region.New(carbonDB)
	carbonReg.Name = "Europe"
	carbonReg.CurrencyCode = "eur"
	if err := carbonReg.Create(); err != nil {
		t.Fatalf("create carbon region: %v", err)
	}
	carbonProd := product.New(carbonDB)
	carbonProd.Name = "G80 Carbon Front Lip"
	carbonProd.Slug = "g80-carbon-front-lip"
	carbonProd.SKU = "CD-G80-LIP"
	carbonProd.Currency = currency.EUR
	carbonProd.Price = 89900
	carbonProd.Available = true
	if err := carbonProd.Create(); err != nil {
		t.Fatalf("create carbon product: %v", err)
	}

	// Seed acme region + product.
	acmeDB := datastore.NewNamespaced(acme.Namespaced(ctx))
	acmeReg := region.New(acmeDB)
	acmeReg.Name = "United States"
	acmeReg.CurrencyCode = "usd"
	if err := acmeReg.Create(); err != nil {
		t.Fatalf("create acme region: %v", err)
	}
	acmeProd := product.New(acmeDB)
	acmeProd.Name = "Acme Secret Widget"
	acmeProd.Slug = "acme-secret-widget"
	acmeProd.SKU = "ACME-1"
	acmeProd.Currency = currency.USD
	acmeProd.Price = 12500
	acmeProd.Available = true
	if err := acmeProd.Create(); err != nil {
		t.Fatalf("create acme product: %v", err)
	}

	cl := zipclient.New(ctx)
	cl.Use(iammiddleware.IAMTokenRequired())
	Route(cl.Router, middleware.TokenRequired())

	return &storefrontCacheFixture{
		ctx:       ctx,
		cl:        cl,
		carbonOrg: carbon,
		carbonPub: carbonPub,
		carbonKey: carbon.Id() + "|" + carbon.Name,
		acmeOrg:   acme,
		acmePub:   acmePub,
		acmeKey:   acme.Id() + "|" + acme.Name,
	}
}

func assertVaryHasRequiredTokens(t *testing.T, path string, vary string) {
	t.Helper()
	required := []string{
		"Host",
		"x-publishable-api-key",
		"Authorization",
		"Accept-Encoding",
		"Accept-Language",
	}
	parts := strings.Split(vary, ",")
	seen := make(map[string]bool, len(parts))
	for _, p := range parts {
		seen[strings.ToLower(strings.TrimSpace(p))] = true
	}
	for _, token := range required {
		if !seen[strings.ToLower(token)] {
			t.Errorf("%s: Vary header %q missing required token %q", path, vary, token)
		}
	}
}

func TestStorefrontCacheHeadersPublishableKey(t *testing.T) {
	fx := newStorefrontCacheFixture(t)

	for _, path := range []string{"/store/products", "/store/search-index"} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Host = "carbon.hanzo.app"
			req.Header.Set("x-publishable-api-key", fx.carbonPub)
			req.Header.Set("Accept-Language", "en-IE")

			w := fx.cl.Do(req)
			expectStatus(t, "carbon pub", "GET "+path, w, http.StatusOK)

			cc := w.Header().Get("Cache-Control")
			if !strings.HasPrefix(cc, "private,") {
				t.Errorf("%s: expected Cache-Control to start with 'private,', got %q", path, cc)
			}
			if cdnCC := w.Header().Get("CDN-Cache-Control"); cdnCC != "no-store" {
				t.Errorf("%s: expected CDN-Cache-Control='no-store', got %q", path, cdnCC)
			}
			assertVaryHasRequiredTokens(t, path, w.Header().Get("Vary"))

			etag := w.Header().Get("ETag")
			if etag == "" || !strings.HasPrefix(etag, `"`) || !strings.HasSuffix(etag, `"`) {
				t.Errorf("%s: expected non-empty quoted ETag, got %q", path, etag)
			}
			catVer := w.Header().Get("X-Catalog-Version")
			if catVer == "" {
				t.Errorf("%s: expected non-empty X-Catalog-Version", path)
			}
		})
	}
}

func TestStorefrontCacheTenantIsolation(t *testing.T) {
	fx := newStorefrontCacheFixture(t)

	for _, path := range []string{"/store/products", "/store/search-index"} {
		t.Run(path, func(t *testing.T) {
			// Warm cache with carbon, then query acme, then query carbon again (cache hit).
			carbonReq := httptest.NewRequest(http.MethodGet, path, nil)
			carbonReq.Host = "carbon.hanzo.app"
			carbonReq.Header.Set("x-publishable-api-key", fx.carbonPub)
			carbonReq.Header.Set("X-Org-Id", "acme") // forged header must be ignored
			wCarbon := fx.cl.Do(carbonReq)
			expectStatus(t, "carbon pub", "GET "+path, wCarbon, http.StatusOK)

			acmeReq := httptest.NewRequest(http.MethodGet, path, nil)
			acmeReq.Host = "acme.hanzo.app"
			acmeReq.Header.Set("x-publishable-api-key", fx.acmePub)
			acmeReq.Header.Set("X-Org-Id", "carbon") // forged header must be ignored
			wAcme := fx.cl.Do(acmeReq)
			expectStatus(t, "acme pub", "GET "+path, wAcme, http.StatusOK)

			// Second request for carbon hits storeCatalogCache.
			carbonReq2 := httptest.NewRequest(http.MethodGet, path, nil)
			carbonReq2.Host = "carbon.hanzo.app"
			carbonReq2.Header.Set("x-publishable-api-key", fx.carbonPub)
			wCarbon2 := fx.cl.Do(carbonReq2)
			expectStatus(t, "carbon pub warm", "GET "+path, wCarbon2, http.StatusOK)

			carbonETag := wCarbon.Header().Get("ETag")
			acmeETag := wAcme.Header().Get("ETag")
			carbonVer := wCarbon.Header().Get("X-Catalog-Version")
			acmeVer := wAcme.Header().Get("X-Catalog-Version")

			if carbonETag == "" || acmeETag == "" {
				t.Fatalf("%s: expected non-empty ETags (carbon=%q, acme=%q)", path, carbonETag, acmeETag)
			}
			if carbonETag == acmeETag {
				t.Errorf("%s: carbon and acme must have distinct ETags, both got %q", path, carbonETag)
			}
			if carbonVer == "" || acmeVer == "" {
				t.Fatalf("%s: expected non-empty X-Catalog-Version (carbon=%q, acme=%q)", path, carbonVer, acmeVer)
			}
			if carbonVer == acmeVer {
				t.Errorf("%s: carbon and acme must have distinct X-Catalog-Version, both got %q", path, carbonVer)
			}
			if wCarbon2.Header().Get("ETag") != carbonETag {
				t.Errorf("%s: warm cache ETag drifted: first=%q second=%q", path, carbonETag, wCarbon2.Header().Get("ETag"))
			}

			// Verify zero cross-tenant product leakage on both cold and warm reads.
			for label, body := range map[string]string{
				"carbon cold": wCarbon.Body.String(),
				"carbon warm": wCarbon2.Body.String(),
			} {
				if !strings.Contains(body, "g80-carbon-front-lip") {
					t.Errorf("%s (%s): missing carbon product in body: %s", path, label, body)
				}
				if strings.Contains(body, "acme-secret-widget") || strings.Contains(body, "Acme Secret Widget") {
					t.Errorf("%s (%s): cross-tenant leakage of acme product in carbon response: %s", path, label, body)
				}
			}
			acmeBody := wAcme.Body.String()
			if !strings.Contains(acmeBody, "acme-secret-widget") {
				t.Errorf("%s (acme): missing acme product in body: %s", path, acmeBody)
			}
			if strings.Contains(acmeBody, "g80-carbon-front-lip") || strings.Contains(acmeBody, "G80 Carbon Front Lip") {
				t.Errorf("%s (acme): cross-tenant leakage of carbon product in acme response: %s", path, acmeBody)
			}

			// Verify search-index JSON structure and version header consistency.
			if path == "/store/search-index" {
				var idx struct {
					Version string               `json:"version"`
					Count   int                  `json:"count"`
					Items   []storeSearchItemDTO `json:"items"`
				}
				if err := json.Unmarshal(wCarbon.Body.Bytes(), &idx); err != nil {
					t.Fatalf("decode carbon search-index: %v", err)
				}
				if idx.Version != carbonVer || idx.Count != 1 || len(idx.Items) != 1 || idx.Items[0].Handle != "g80-carbon-front-lip" {
					t.Errorf("unexpected carbon search-index payload: %+v", idx)
				}
			}
		})
	}

	// Verify storeCatalogCache stores strictly separate org snapshots and per-org invalidation works.
	storeCatalogMu.RLock()
	_, hasCarbon := storeCatalogCache[fx.carbonKey]
	_, hasAcme := storeCatalogCache[fx.acmeKey]
	storeCatalogMu.RUnlock()
	if !hasCarbon || !hasAcme {
		t.Fatalf("expected both org snapshots in storeCatalogCache (carbon=%v, acme=%v)", hasCarbon, hasAcme)
	}

	InvalidateStoreCatalogCache(fx.carbonKey)
	storeCatalogMu.RLock()
	_, hasCarbon = storeCatalogCache[fx.carbonKey]
	_, hasAcme = storeCatalogCache[fx.acmeKey]
	storeCatalogMu.RUnlock()
	if hasCarbon || !hasAcme {
		t.Fatalf("expected only carbon snapshot invalidated (carbon=%v, acme=%v)", hasCarbon, hasAcme)
	}

	// Concurrent multi-tenant reads under -race must remain completely isolated.
	var wg sync.WaitGroup
	errCh := make(chan string, 32)
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			r := httptest.NewRequest(http.MethodGet, "/store/search-index", nil)
			r.Header.Set("x-publishable-api-key", fx.carbonPub)
			w := fx.cl.Do(r)
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "g80-carbon-front-lip") || strings.Contains(w.Body.String(), "acme-secret-widget") {
				errCh <- "carbon concurrent read failed or leaked"
			}
		}()
		go func() {
			defer wg.Done()
			r := httptest.NewRequest(http.MethodGet, "/store/search-index", nil)
			r.Header.Set("x-publishable-api-key", fx.acmePub)
			w := fx.cl.Do(r)
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "acme-secret-widget") || strings.Contains(w.Body.String(), "g80-carbon-front-lip") {
				errCh <- "acme concurrent read failed or leaked"
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Error(msg)
	}
}

func TestStorefrontCacheConditionalETag304(t *testing.T) {
	fx := newStorefrontCacheFixture(t)

	for _, path := range []string{"/store/products", "/store/search-index"} {
		t.Run(path, func(t *testing.T) {
			req1 := httptest.NewRequest(http.MethodGet, path, nil)
			req1.Host = "carbon.hanzo.app"
			req1.Header.Set("x-publishable-api-key", fx.carbonPub)
			req1.Header.Set("Accept-Language", "en-IE")
			w1 := fx.cl.Do(req1)
			expectStatus(t, "carbon initial", "GET "+path, w1, http.StatusOK)

			etag := w1.Header().Get("ETag")
			if etag == "" {
				t.Fatalf("%s: expected non-empty ETag", path)
			}

			// Replay matching If-None-Match -> 304 Not Modified.
			req304 := httptest.NewRequest(http.MethodGet, path, nil)
			req304.Host = "carbon.hanzo.app"
			req304.Header.Set("x-publishable-api-key", fx.carbonPub)
			req304.Header.Set("Accept-Language", "en-IE")
			req304.Header.Set("If-None-Match", etag)
			w304 := fx.cl.Do(req304)
			expectStatus(t, "carbon 304", "GET "+path, w304, http.StatusNotModified)
			if w304.Body.Len() != 0 {
				t.Errorf("%s: expected empty body on 304, got %d bytes", path, w304.Body.Len())
			}
			if cdnCC := w304.Header().Get("CDN-Cache-Control"); cdnCC != "no-store" {
				t.Errorf("%s: 304 response missing CDN-Cache-Control: no-store, got %q", path, cdnCC)
			}
			if w304.Header().Get("ETag") != etag {
				t.Errorf("%s: 304 response ETag mismatch: want %q got %q", path, etag, w304.Header().Get("ETag"))
			}

			// Stale ETag -> 200 OK.
			reqStale := httptest.NewRequest(http.MethodGet, path, nil)
			reqStale.Host = "carbon.hanzo.app"
			reqStale.Header.Set("x-publishable-api-key", fx.carbonPub)
			reqStale.Header.Set("Accept-Language", "en-IE")
			reqStale.Header.Set("If-None-Match", `"stale-etag-000000000000"`)
			wStale := fx.cl.Do(reqStale)
			expectStatus(t, "carbon stale etag", "GET "+path, wStale, http.StatusOK)

			// Replaying carbon's ETag under acme's publishable key must NOT return 304.
			reqCrossTenant := httptest.NewRequest(http.MethodGet, path, nil)
			reqCrossTenant.Host = "carbon.hanzo.app"
			reqCrossTenant.Header.Set("x-publishable-api-key", fx.acmePub)
			reqCrossTenant.Header.Set("Accept-Language", "en-IE")
			reqCrossTenant.Header.Set("If-None-Match", etag)
			wCrossTenant := fx.cl.Do(reqCrossTenant)
			expectStatus(t, "acme cross-tenant etag", "GET "+path, wCrossTenant, http.StatusOK)
			if strings.Contains(wCrossTenant.Body.String(), "g80-carbon-front-lip") {
				t.Errorf("%s: cross-tenant ETag replay leaked carbon product", path)
			}

			// Different Accept-Language must yield a different ETag and 200 OK.
			reqLang := httptest.NewRequest(http.MethodGet, path, nil)
			reqLang.Host = "carbon.hanzo.app"
			reqLang.Header.Set("x-publishable-api-key", fx.carbonPub)
			reqLang.Header.Set("Accept-Language", "de-DE")
			reqLang.Header.Set("If-None-Match", etag)
			wLang := fx.cl.Do(reqLang)
			expectStatus(t, "carbon different lang", "GET "+path, wLang, http.StatusOK)
			if wLang.Header().Get("ETag") == etag {
				t.Errorf("%s: different Accept-Language produced identical ETag %q", path, etag)
			}
		})
	}
}

func TestStorefrontCacheAuthAndCookieNoStore(t *testing.T) {
	fx := newStorefrontCacheFixture(t)

	// Capture a valid publishable ETag first so we also prove authenticated/cookie requests ignore If-None-Match.
	seedReq := httptest.NewRequest(http.MethodGet, "/store/search-index", nil)
	seedReq.Header.Set("x-publishable-api-key", fx.carbonPub)
	seedResp := fx.cl.Do(seedReq)
	expectStatus(t, "seed etag", "GET /store/search-index", seedResp, http.StatusOK)
	validETag := seedResp.Header().Get("ETag")

	cases := []struct {
		name    string
		setHdrs func(r *http.Request)
	}{
		{
			name: "Authorization header",
			setHdrs: func(r *http.Request) {
				r.Header.Set("Authorization", "Bearer "+fx.carbonPub)
			},
		},
		{
			name: "Cookie header",
			setHdrs: func(r *http.Request) {
				r.Header.Set("x-publishable-api-key", fx.carbonPub)
				r.Header.Set("Cookie", "hanzo_session=test-session-token")
			},
		},
		{
			name: "Authorization and Cookie headers",
			setHdrs: func(r *http.Request) {
				r.Header.Set("Authorization", "Bearer "+fx.carbonPub)
				r.Header.Set("Cookie", "hanzo_session=test-session-token")
			},
		},
	}

	for _, path := range []string{"/store/products", "/store/search-index"} {
		for _, tc := range cases {
			t.Run(path+" "+tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, path, nil)
				req.Host = "carbon.hanzo.app"
				tc.setHdrs(req)
				req.Header.Set("If-None-Match", validETag)

				w := fx.cl.Do(req)
				expectStatus(t, tc.name, "GET "+path, w, http.StatusOK)

				if got := w.Header().Get("Cache-Control"); got != "no-store, private" {
					t.Errorf("%s (%s): expected Cache-Control='no-store, private', got %q", path, tc.name, got)
				}
				if got := w.Header().Get("CDN-Cache-Control"); got != "no-store" {
					t.Errorf("%s (%s): expected CDN-Cache-Control='no-store', got %q", path, tc.name, got)
				}
				assertVaryHasRequiredTokens(t, path, w.Header().Get("Vary"))
				if got := w.Header().Get("ETag"); got != "" {
					t.Errorf("%s (%s): authenticated/cookie response should not emit ETag, got %q", path, tc.name, got)
				}
			})
		}
	}
}
