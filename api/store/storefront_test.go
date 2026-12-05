// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"encoding/json"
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
	"hanzo.ai/commerce/models/region"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/test/ae"
	"hanzo.ai/commerce/util/test/zipclient"
)

func TestStorefrontReadAndTenantIsolation(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	sysDB := datastore.New(ctx)

	// Create two orgs: carbon (EUR) and acme (USD).
	carbon := organization.New(sysDB)
	carbon.Name = "carbon"
	carbon.FullName = "Carbon District"
	if err := carbon.Create(); err != nil {
		t.Fatalf("create carbon org: %v", err)
	}
	carbonPub := carbon.AddToken("storefront", permission.Published)
	if err := carbon.Update(); err != nil {
		t.Fatalf("save carbon token: %v", err)
	}

	acme := organization.New(sysDB)
	acme.Name = "acme"
	acme.FullName = "Acme Corp"
	if err := acme.Create(); err != nil {
		t.Fatalf("create acme org: %v", err)
	}
	acmePub := acme.AddToken("storefront", permission.Published)
	if err := acme.Update(); err != nil {
		t.Fatalf("save acme token: %v", err)
	}

	// Seed carbon EUR region, collection, and product.
	carbonDB := datastore.NewNamespaced(carbon.Namespaced(ctx))
	reg := region.New(carbonDB)
	reg.Name = "Europe"
	reg.CurrencyCode = "eur"
	reg.AutomaticTaxes = true
	reg.Countries = []region.Country{{ISO2: "ie", ISO3: "irl", NumCode: 372, Name: "IRELAND", DisplayName: "Ireland"}}
	if err := reg.Create(); err != nil {
		t.Fatalf("create carbon region: %v", err)
	}

	coll := collection.New(carbonDB)
	coll.Name = "BMW G80 Aero"
	coll.Slug = "bmw-g80-aero"
	coll.Published = true
	if err := coll.Create(); err != nil {
		t.Fatalf("create carbon collection: %v", err)
	}

	prod := product.New(carbonDB)
	prod.Name = "G80 Carbon Front Lip"
	prod.Slug = "g80-carbon-front-lip"
	prod.SKU = "CD-G80-LIP"
	prod.Currency = currency.EUR
	prod.Price = 89900
	prod.Inventory = 5
	prod.Available = true
	if err := prod.Create(); err != nil {
		t.Fatalf("create carbon product: %v", err)
	}
	coll.ProductIds = []string{prod.Id()}
	if err := coll.Update(); err != nil {
		t.Fatalf("link collection product: %v", err)
	}

	// Hidden product must never leak.
	hidden := product.New(carbonDB)
	hidden.Name = "Internal Draft"
	hidden.Slug = "internal-draft"
	hidden.SKU = "CD-DRAFT"
	hidden.Hidden = true
	if err := hidden.Create(); err != nil {
		t.Fatalf("create hidden product: %v", err)
	}

	// Seed acme product to prove cross-tenant isolation.
	acmeDB := datastore.NewNamespaced(acme.Namespaced(ctx))
	acmeProd := product.New(acmeDB)
	acmeProd.Name = "Acme Secret Widget"
	acmeProd.Slug = "acme-secret-widget"
	acmeProd.SKU = "ACME-1"
	acmeProd.Currency = currency.USD
	acmeProd.Price = 1000
	if err := acmeProd.Create(); err != nil {
		t.Fatalf("create acme product: %v", err)
	}

	cl := zipclient.New(ctx)
	cl.Use(iammiddleware.IAMTokenRequired())
	Route(cl.Router, middleware.TokenRequired())

	// 1. Unauthenticated request is rejected with 401.
	w := cl.Do(httptest.NewRequest(http.MethodGet, "/store/regions", nil))
	expectStatus(t, "anon", "GET /store/regions", w, http.StatusUnauthorized)

	// 2. Carbon publishable key via x-publishable-api-key returns carbon's EUR region,
	//    even if a caller attempts to forge X-Org-Id: acme.
	req := httptest.NewRequest(http.MethodGet, "/store/regions", nil)
	req.Header.Set("x-publishable-api-key", carbonPub)
	req.Header.Set("X-Org-Id", "acme")
	w = cl.Do(req)
	expectStatus(t, "carbon pub", "GET /store/regions", w, http.StatusOK)
	var regResp struct {
		Regions []storeRegionDTO `json:"regions"`
		Count   int              `json:"count"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &regResp); err != nil {
		t.Fatalf("decode regions: %v", err)
	}
	if regResp.Count != 1 || regResp.Regions[0].CurrencyCode != "eur" || len(regResp.Regions[0].Countries) != 1 || regResp.Regions[0].Countries[0].ISO2 != "ie" {
		t.Fatalf("unexpected carbon regions: %+v", regResp)
	}

	// 3. Carbon products return visible product with EUR major-unit price and nested calculated_price;
	//    hidden and acme products are excluded.
	req = httptest.NewRequest(http.MethodGet, "/store/products?region_id="+regResp.Regions[0].ID, nil)
	req.Header.Set("x-publishable-api-key", carbonPub)
	w = cl.Do(req)
	expectStatus(t, "carbon pub", "GET /store/products", w, http.StatusOK)
	var prodResp struct {
		Products []storeProductDTO `json:"products"`
		Count    int               `json:"count"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &prodResp); err != nil {
		t.Fatalf("decode products: %v", err)
	}
	if prodResp.Count != 1 || prodResp.Products[0].Handle != "g80-carbon-front-lip" {
		t.Fatalf("unexpected carbon products: %+v", prodResp)
	}
	if got := prodResp.Products[0].Variants[0].CalculatedPrice; got == nil || got.CalculatedAmount != 899 || got.CurrencyCode != "eur" || got.CalculatedPrice.PriceListType != "default" {
		t.Fatalf("unexpected calculated_price: %+v", got)
	}

	// 4. Collections, categories, locales return 200.
	for _, path := range []string{"/store/collections", "/store/product-categories", "/store/locales", "/store/payment-providers", "/store/shipping-options"} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("x-publishable-api-key", carbonPub)
		expectStatus(t, "carbon pub", "GET "+path, cl.Do(r), http.StatusOK)
	}

	// 5. Cross-tenant isolation: acme's key cannot see carbon's products or regions.
	req = httptest.NewRequest(http.MethodGet, "/store/products", nil)
	req.Header.Set("x-publishable-api-key", acmePub)
	req.Header.Set("X-Org-Id", "carbon")
	w = cl.Do(req)
	expectStatus(t, "acme pub", "GET /store/products", w, http.StatusOK)
	if strings.Contains(w.Body.String(), "g80-carbon-front-lip") || !strings.Contains(w.Body.String(), "acme-secret-widget") {
		t.Fatalf("cross-tenant leak in acme products: %s", w.Body.String())
	}

	// 6. Published key cannot write stores (403).
	req = httptest.NewRequest(http.MethodPost, "/store", strings.NewReader(`{"name":"hack"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-publishable-api-key", carbonPub)
	expectStatus(t, "carbon pub", "POST /store", cl.Do(req), http.StatusForbidden)
}
