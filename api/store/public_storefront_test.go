// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/models/collection"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/productcategory"
	"hanzo.ai/commerce/models/region"
	"hanzo.ai/commerce/models/shippingoption"
	storemodel "hanzo.ai/commerce/models/store"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/test/ae"
	"hanzo.ai/commerce/util/test/zipclient"
)

func TestPublicStorefrontUnauthenticatedReadsAndAuthBoundaries(t *testing.T) {
	InvalidateStoreCatalogCache("")
	t.Cleanup(func() {
		InvalidateStoreCatalogCache("")
		middleware.SetPublicStorefrontResolver(nil)
	})

	ctx := ae.NewContext()
	defer ctx.Close()

	sysDB := datastore.New(ctx)

	// 1. Carbon District org (enabled, published store, IE EUR + UK GBP regions).
	carbon := organization.New(sysDB)
	carbon.Name = "carbon"
	carbon.FullName = "Carbon District"
	carbon.Enabled = true
	if err := carbon.Create(); err != nil {
		t.Fatalf("create carbon org: %v", err)
	}
	stalePub := carbon.AddToken("storefront", permission.Published)
	// Rotate storefront token so stalePub becomes expired (reproducing live 401).
	carbon.RemoveToken("storefront")
	_ = carbon.AddToken("storefront", permission.Published)
	adminTok := carbon.AddToken("admin", permission.Admin)
	carbon.RemoveToken("admin") // make adminTok expired to test non-fallback
	if err := carbon.Update(); err != nil {
		t.Fatalf("update carbon org: %v", err)
	}

	carbonDB := datastore.NewNamespaced(carbon.Namespaced(ctx))
	carbonStore := storemodel.New(carbonDB)
	carbonStore.Name = "Carbon District"
	carbonStore.Slug = "default"
	carbonStore.Currency = currency.EUR
	carbonStore.Unpublished = false
	if err := carbonStore.Create(); err != nil {
		t.Fatalf("create carbon store: %v", err)
	}

	ieReg := region.New(carbonDB)
	ieReg.Name = "Ireland & EU"
	ieReg.CurrencyCode = "eur"
	ieReg.AutomaticTaxes = true
	ieReg.Countries = []region.Country{{ISO2: "ie", ISO3: "irl", NumCode: 372, Name: "IRELAND", DisplayName: "Ireland"}}
	if err := ieReg.Create(); err != nil {
		t.Fatalf("create IE region: %v", err)
	}

	ukReg := region.New(carbonDB)
	ukReg.Name = "United Kingdom"
	ukReg.CurrencyCode = "gbp"
	ukReg.AutomaticTaxes = true
	ukReg.Countries = []region.Country{{ISO2: "gb", ISO3: "gbr", NumCode: 826, Name: "UNITED KINGDOM", DisplayName: "United Kingdom"}}
	if err := ukReg.Create(); err != nil {
		t.Fatalf("create UK region: %v", err)
	}

	coll := collection.New(carbonDB)
	coll.Name = "BMW G80 M3"
	coll.Slug = "bmw-g80-m3"
	coll.Published = true
	if err := coll.Create(); err != nil {
		t.Fatalf("create collection: %v", err)
	}

	cat := productcategory.New(carbonDB)
	cat.Name = "Front Lips"
	cat.Handle = "front-lips"
	cat.IsActive = true
	if err := cat.Create(); err != nil {
		t.Fatalf("create category: %v", err)
	}

	shipOpt := shippingoption.New(carbonDB)
	shipOpt.Name = "Free DDP Delivery"
	shipOpt.PriceType = "flat"
	shipOpt.Amount = 0
	if err := shipOpt.Create(); err != nil {
		t.Fatalf("create shipping option: %v", err)
	}

	pubProd := product.New(carbonDB)
	pubProd.Name = "G80 Carbon Front Lip"
	pubProd.Slug = "g80-carbon-front-lip"
	pubProd.SKU = "CD-G80-LIP"
	pubProd.Currency = currency.EUR
	pubProd.Price = 89900
	pubProd.Available = true
	if err := pubProd.Create(); err != nil {
		t.Fatalf("create public product: %v", err)
	}
	pubVar := variant.New(carbonDB)
	pubVar.ProductId = pubProd.Id()
	pubVar.Name = "2x2 Gloss Twill"
	pubVar.SKU = "CD-G80-LIP-2X2"
	pubVar.Currency = currency.EUR
	pubVar.Price = 89900
	if err := pubVar.Create(); err != nil {
		t.Fatalf("create public variant: %v", err)
	}
	coll.ProductIds = []string{pubProd.Id()}
	if err := coll.Update(); err != nil {
		t.Fatalf("link collection product: %v", err)
	}

	hiddenProd := product.New(carbonDB)
	hiddenProd.Name = "Unpublished Supplier Cost Draft"
	hiddenProd.Slug = "unpublished-draft"
	hiddenProd.SKU = "CD-HIDDEN"
	hiddenProd.Hidden = true
	if err := hiddenProd.Create(); err != nil {
		t.Fatalf("create hidden product: %v", err)
	}
	hiddenVar := variant.New(carbonDB)
	hiddenVar.ProductId = hiddenProd.Id()
	hiddenVar.Name = "Hidden Variant"
	hiddenVar.SKU = "CD-HIDDEN-V1"
	hiddenVar.Price = 12300
	if err := hiddenVar.Create(); err != nil {
		t.Fatalf("create hidden variant: %v", err)
	}

	// 2. Unpublished private org (Published = false).
	privOrg := organization.New(sysDB)
	privOrg.Name = "privateorg"
	privOrg.FullName = "Private Unpublished Store"
	privOrg.Enabled = true
	if err := privOrg.Create(); err != nil {
		t.Fatalf("create private org: %v", err)
	}
	privDB := datastore.NewNamespaced(privOrg.Namespaced(ctx))
	privStore := storemodel.New(privDB)
	if err := privStore.GetById(privOrg.DefaultStore); err != nil {
		t.Fatalf("load private default store: %v", err)
	}
	privStore.Name = "Private Store"
	privStore.Currency = currency.EUR
	privStore.Unpublished = true
	if err := privStore.Update(); err != nil {
		t.Fatalf("update private store: %v", err)
	}

	// 3. Disabled org (Enabled = false).
	disabledOrg := organization.New(sysDB)
	disabledOrg.Name = "suspended"
	disabledOrg.FullName = "Suspended Org"
	disabledOrg.Enabled = false
	if err := disabledOrg.Create(); err != nil {
		t.Fatalf("create suspended org: %v", err)
	}
	disabledOrg.Enabled = false
	if err := disabledOrg.Update(); err != nil {
		t.Fatalf("update suspended org: %v", err)
	}

	// 4. Separate tenant org (acme) to assert strict cross-tenant isolation.
	acme := organization.New(sysDB)
	acme.Name = "acme"
	acme.FullName = "Acme Corp"
	acme.Enabled = true
	if err := acme.Create(); err != nil {
		t.Fatalf("create acme org: %v", err)
	}
	acmeDB := datastore.NewNamespaced(acme.Namespaced(ctx))
	acmeProd := product.New(acmeDB)
	acmeProd.Name = "Acme Private Part"
	acmeProd.Slug = "acme-private-part"
	acmeProd.Price = 5000
	if err := acmeProd.Create(); err != nil {
		t.Fatalf("create acme product: %v", err)
	}

	// Install verified storefront host resolver.
	middleware.SetPublicStorefrontResolver(func(_ context.Context, host string) (*organization.Organization, error) {
		switch host {
		case "carbon.hanzo.app", "carbondistrict.ie", "carbondistrict.co.uk":
			cp := *carbon
			return &cp, nil
		case "private.hanzo.app":
			cp := *privOrg
			return &cp, nil
		case "suspended.hanzo.app":
			cp := *disabledOrg
			return &cp, nil
		default:
			return nil, errors.New("unknown storefront host")
		}
	})

	cl := zipclient.New(ctx)
	cl.Use(iammiddleware.IAMTokenRequired())
	Route(cl.Router, middleware.TokenRequired())

	// A. Unauthenticated GET on all 12 public storefront routes returns 200 on
	//    carbon.hanzo.app, carbondistrict.ie (IE), and carbondistrict.co.uk (UK).
	publicPaths := []string{
		"/store/regions",
		"/store/regions/" + ieReg.Id(),
		"/store/regions/" + ukReg.Id(),
		"/store/products",
		"/store/products/" + pubProd.Slug,
		"/store/search-index",
		"/store/collections",
		"/store/collections/" + coll.Slug,
		"/store/product-categories",
		"/store/product-variants/" + pubVar.Id(),
		"/store/locales",
		"/store/payment-providers",
		"/store/shipping-options",
	}
	for _, host := range []string{"carbon.hanzo.app", "carbondistrict.ie", "carbondistrict.co.uk"} {
		for _, p := range publicPaths {
			req := httptest.NewRequest(http.MethodGet, p, nil)
			req.Host = host
			// Attempt to spoof another tenant via X-Org-Id — must be ignored.
			req.Header.Set("X-Org-Id", "acme")
			w := cl.Do(req)
			expectStatus(t, "anon@"+host, "GET "+p, w, http.StatusOK)
			if strings.Contains(w.Body.String(), "Acme Private Part") || strings.Contains(w.Body.String(), "Unpublished Supplier Cost Draft") {
				t.Fatalf("anon@%s GET %s leaked private/cross-tenant data: %s", host, p, w.Body.String())
			}
		}
	}

	// B. Verify IE + UK localization (both regions & en-IE / en-GB locales present).
	req := httptest.NewRequest(http.MethodGet, "/store/locales", nil)
	req.Host = "carbondistrict.co.uk"
	w := cl.Do(req)
	expectStatus(t, "anon@uk", "GET /store/locales", w, http.StatusOK)
	if !strings.Contains(w.Body.String(), "en-IE") || !strings.Contains(w.Body.String(), "en-GB") {
		t.Fatalf("expected en-IE and en-GB locales, got: %s", w.Body.String())
	}

	// C. Stale/rotated storefront token (exact live carbon.hanzo.app failure mode)
	//    degrades cleanly on verified storefront host and keeps CDN isolation headers.
	req = httptest.NewRequest(http.MethodGet, "/store/search-index", nil)
	req.Host = "carbon.hanzo.app"
	req.Header.Set("x-publishable-api-key", stalePub)
	req.Header.Set("Authorization", "Bearer "+stalePub)
	w = cl.Do(req)
	expectStatus(t, "stale-storefront@carbon", "GET /store/search-index", w, http.StatusOK)
	if !strings.Contains(w.Header().Get("Cache-Control"), "private") || w.Header().Get("CDN-Cache-Control") != "no-store" || w.Header().Get("ETag") == "" {
		t.Fatalf("missing tenant-safe cache headers: CC=%q CDN=%q ETag=%q",
			w.Header().Get("Cache-Control"), w.Header().Get("CDN-Cache-Control"), w.Header().Get("ETag"))
	}
	var idx struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &idx); err != nil || idx.Count != 1 {
		t.Fatalf("expected 1 published product in search-index, got %s (%v)", w.Body.String(), err)
	}

	// D. Hidden product and hidden product's variant return 404.
	for _, p := range []string{"/store/products/" + hiddenProd.Id(), "/store/products/" + hiddenProd.Slug, "/store/product-variants/" + hiddenVar.Id()} {
		r := httptest.NewRequest(http.MethodGet, p, nil)
		r.Host = "carbon.hanzo.app"
		expectStatus(t, "anon@carbon", "GET hidden "+p, cl.Do(r), http.StatusNotFound)
	}

	// E. Unknown host / api.hanzo.ai MUST stay 401 (even with spoofed X-Org-Id
	//    or spoofed X-Forwarded-Host).
	for _, host := range []string{"api.hanzo.ai", "evil.example.com", ""} {
		r := httptest.NewRequest(http.MethodGet, "/store/products", nil)
		r.Host = host
		r.Header.Set("X-Org-Id", "carbon")
		if host != "" {
			r.Header.Set("X-Forwarded-Host", "carbon.hanzo.app")
		}
		expectStatus(t, "anon@"+host, "GET /store/products", cl.Do(r), http.StatusUnauthorized)
	}

	// E2. Behind-ingress bare internal Host safely uses left-most X-Forwarded-Host.
	req = httptest.NewRequest(http.MethodGet, "/store/products", nil)
	req.Host = "cloud"
	req.Header.Set("X-Forwarded-Host", "carbon.hanzo.app, internal-ingress")
	expectStatus(t, "behind-ingress@carbon", "GET /store/products", cl.Do(req), http.StatusOK)

	// F. Expired Admin token MUST NOT silently fall back to public storefront (401).
	req = httptest.NewRequest(http.MethodGet, "/store/products", nil)
	req.Host = "carbon.hanzo.app"
	req.Header.Set("Authorization", "Bearer "+adminTok)
	expectStatus(t, "expired-admin@carbon", "GET /store/products", cl.Do(req), http.StatusUnauthorized)

	// G. Unpublished store and disabled org MUST fail closed with 403.
	for _, host := range []string{"private.hanzo.app", "suspended.hanzo.app"} {
		r := httptest.NewRequest(http.MethodGet, "/store/products", nil)
		r.Host = host
		expectStatus(t, "anon@"+host, "GET /store/products", cl.Do(r), http.StatusForbidden)
	}

	// H. Private/merchant store routes and ALL mutations MUST stay 401 unauthenticated
	//    even when addressed to the verified carbon.hanzo.app host.
	protected := []struct {
		method, path, body string
	}{
		{http.MethodGet, "/store", ""},
		{http.MethodGet, "/store/" + carbonStore.Id(), ""},
		{http.MethodGet, "/store/current", ""},
		{http.MethodGet, "/store/access", ""},
		{http.MethodGet, "/store/" + carbonStore.Id() + "/listing", ""},
		{http.MethodPost, "/store", `{"name":"Hack"}`},
		{http.MethodPost, "/store/token", ""},
		{http.MethodPut, "/store/" + carbonStore.Id() + "/listing/g80-carbon-front-lip", `{"name":"Hack"}`},
		{http.MethodDelete, "/store/" + carbonStore.Id() + "/listing/g80-carbon-front-lip", ""},
	}
	for _, tc := range protected {
		r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		r.Host = "carbon.hanzo.app"
		if tc.body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		expectStatus(t, "anon@carbon", tc.method+" "+tc.path, cl.Do(r), http.StatusUnauthorized)
	}
}
