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
	"sync"
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/region"
	"hanzo.ai/commerce/models/shippingoption"
	storemodel "hanzo.ai/commerce/models/store"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/secrets"
	"hanzo.ai/commerce/util/test/ae"
	"hanzo.ai/commerce/util/test/identity"
	"hanzo.ai/commerce/util/test/zipclient"
)

type cartTestEnv struct {
	ctx           ae.Context
	carbon        *organization.Organization
	acme          *organization.Organization
	privOrg       *organization.Organization
	disabledOrg   *organization.Organization
	carbonStore   *storemodel.Store
	ieRegion      *region.Region
	ukRegion      *region.Region
	pubProd       *product.Product
	pubVar        *variant.Variant
	noVarProd     *product.Product
	hiddenProd    *product.Product
	hiddenVar     *variant.Variant
	acmeProd      *product.Product
	acmeVar       *variant.Variant
	acmeShip      *shippingoption.ShippingOption
	freeShip      *shippingoption.ShippingOption
	paidShip      *shippingoption.ShippingOption
	stalePubTok   string
	activePubTok  string
	expiredAdmTok string
}

func setupCartTestEnv(t *testing.T) *cartTestEnv {
	t.Helper()
	InvalidateStoreCatalogCache("")
	t.Cleanup(func() {
		InvalidateStoreCatalogCache("")
		middleware.SetPublicStorefrontResolver(nil)
	})

	ctx := ae.NewContext()
	t.Cleanup(func() { ctx.Close() })

	sysDB := datastore.New(ctx)

	// 1. Carbon District org (enabled, published store, IE EUR + UK GBP).
	carbon := organization.New(sysDB)
	carbon.Name = "carbon"
	carbon.FullName = "Carbon District"
	carbon.Enabled = true
	carbon.PlatformServices = []string{"mail"}
	if err := carbon.Create(); err != nil {
		t.Fatalf("create carbon org: %v", err)
	}
	middleware.SetPublishableKeyResolver(identity.Org)
	t.Cleanup(func() { middleware.SetPublishableKeyResolver(nil) })
	stalePub, activePub, expiredAdm := "old-token", identity.Key("carbon"), "old-token"
	if err := carbon.Update(); err != nil {
		t.Fatalf("update carbon org: %v", err)
	}

	carbonDB := datastore.NewNamespaced(carbon.Namespaced(ctx))
	carbonStore := storemodel.New(carbonDB)
	if err := carbonStore.GetById(carbon.DefaultStore); err != nil {
		carbonStore = storemodel.New(carbonDB)
		carbonStore.Name = "Carbon District"
		carbonStore.Slug = "default"
		carbonStore.Currency = currency.EUR
		carbonStore.Unpublished = false
		carbonStore.Listings = map[string]storemodel.Listing{"lip": {SKU: "ORIG-SKU"}}
		if cerr := carbonStore.Create(); cerr != nil {
			t.Fatalf("create carbon store: %v", cerr)
		}
		carbon.DefaultStore = carbonStore.Id()
		_ = carbon.Update()
	} else {
		carbonStore.Name = "Carbon District"
		carbonStore.Currency = currency.EUR
		carbonStore.Unpublished = false
		carbonStore.Listings = map[string]storemodel.Listing{"lip": {SKU: "ORIG-SKU"}}
		if uerr := carbonStore.Update(); uerr != nil {
			t.Fatalf("update carbon store: %v", uerr)
		}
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

	noVarProd := product.New(carbonDB)
	noVarProd.Name = "Carbon Key Fob Cover"
	noVarProd.Slug = "carbon-key-fob-cover"
	noVarProd.SKU = "CD-KEY-FOB"
	noVarProd.Currency = currency.EUR
	noVarProd.Price = 4900
	noVarProd.Available = true
	if err := noVarProd.Create(); err != nil {
		t.Fatalf("create single-variant product: %v", err)
	}

	hiddenProd := product.New(carbonDB)
	hiddenProd.Name = "Internal Draft"
	hiddenProd.Slug = "internal-draft"
	hiddenProd.Price = 10000
	hiddenProd.Hidden = true
	if err := hiddenProd.Create(); err != nil {
		t.Fatalf("create hidden product: %v", err)
	}
	hiddenVar := variant.New(carbonDB)
	hiddenVar.ProductId = hiddenProd.Id()
	hiddenVar.Name = "Draft Variant"
	hiddenVar.Price = 10000
	if err := hiddenVar.Create(); err != nil {
		t.Fatalf("create hidden variant: %v", err)
	}

	freeShip := shippingoption.New(carbonDB)
	freeShip.Name = "Free DDP Delivery"
	freeShip.PriceType = shippingoption.FlatRate
	freeShip.Amount = 0
	if err := freeShip.Create(); err != nil {
		t.Fatalf("create free shipping option: %v", err)
	}

	paidShip := shippingoption.New(carbonDB)
	paidShip.Name = "Express Courier"
	paidShip.PriceType = shippingoption.FlatRate
	paidShip.Amount = 2500
	if err := paidShip.Create(); err != nil {
		t.Fatalf("create paid shipping option: %v", err)
	}

	// 2. Second tenant org (acme) with published store + variant + shipping option.
	acme := organization.New(sysDB)
	acme.Name = "acme"
	acme.FullName = "Acme Corp"
	acme.Enabled = true
	if err := acme.Create(); err != nil {
		t.Fatalf("create acme org: %v", err)
	}
	acmeDB := datastore.NewNamespaced(acme.Namespaced(ctx))
	acmeStore := storemodel.New(acmeDB)
	if err := acmeStore.GetById(acme.DefaultStore); err == nil {
		acmeStore.Currency = currency.USD
		acmeStore.Unpublished = false
		_ = acmeStore.Update()
	}
	acmeProd := product.New(acmeDB)
	acmeProd.Name = "Acme Secret Gadget"
	acmeProd.Slug = "acme-secret-gadget"
	acmeProd.Currency = currency.USD
	acmeProd.Price = 5000
	if err := acmeProd.Create(); err != nil {
		t.Fatalf("create acme product: %v", err)
	}
	acmeVar := variant.New(acmeDB)
	acmeVar.ProductId = acmeProd.Id()
	acmeVar.Name = "Standard"
	acmeVar.Currency = currency.USD
	acmeVar.Price = 5000
	if err := acmeVar.Create(); err != nil {
		t.Fatalf("create acme variant: %v", err)
	}
	acmeShip := shippingoption.New(acmeDB)
	acmeShip.Name = "Acme Overnight"
	acmeShip.PriceType = shippingoption.FlatRate
	acmeShip.Amount = 1500
	if err := acmeShip.Create(); err != nil {
		t.Fatalf("create acme shipping option: %v", err)
	}

	// 3. Unpublished store org.
	privOrg := organization.New(sysDB)
	privOrg.Name = "privateorg"
	privOrg.Enabled = true
	if err := privOrg.Create(); err != nil {
		t.Fatalf("create private org: %v", err)
	}
	privDB := datastore.NewNamespaced(privOrg.Namespaced(ctx))
	privStore := storemodel.New(privDB)
	if err := privStore.GetById(privOrg.DefaultStore); err != nil {
		t.Fatalf("load private store: %v", err)
	}
	privStore.Unpublished = true
	if err := privStore.Update(); err != nil {
		t.Fatalf("unpublish private store: %v", err)
	}

	// 4. Disabled org.
	disabledOrg := organization.New(sysDB)
	disabledOrg.Name = "suspended"
	disabledOrg.Enabled = false
	if err := disabledOrg.Create(); err != nil {
		t.Fatalf("create disabled org: %v", err)
	}
	disabledOrg.Enabled = false
	if err := disabledOrg.Update(); err != nil {
		t.Fatalf("disable org: %v", err)
	}

	middleware.SetPublicStorefrontResolver(func(_ context.Context, host string) (*organization.Organization, error) {
		switch host {
		case "carbon.hanzo.app", "carbondistrict.ie", "carbondistrict.co.uk":
			cp := *carbon
			return &cp, nil
		case "acme.hanzo.app":
			cp := *acme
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

	// A webhook secret is read from the secret plane, never stored on the org.
	prevSecrets := secrets.Get()
	secrets.Set(webhookSecrets("carbon", "acme"))
	t.Cleanup(func() { secrets.Set(prevSecrets) })
	publishRequiredPages(t, ctx, carbon)
	publishRequiredPages(t, ctx, acme)

	return &cartTestEnv{
		ctx:           ctx,
		carbon:        carbon,
		acme:          acme,
		privOrg:       privOrg,
		disabledOrg:   disabledOrg,
		carbonStore:   carbonStore,
		ieRegion:      ieReg,
		ukRegion:      ukReg,
		pubProd:       pubProd,
		pubVar:        pubVar,
		noVarProd:     noVarProd,
		hiddenProd:    hiddenProd,
		hiddenVar:     hiddenVar,
		acmeProd:      acmeProd,
		acmeVar:       acmeVar,
		acmeShip:      acmeShip,
		freeShip:      freeShip,
		paidShip:      paidShip,
		stalePubTok:   stalePub,
		activePubTok:  activePub,
		expiredAdmTok: expiredAdm,
	}
}

func newCartClient(ctx ae.Context, coreOnly bool) *zipclient.Client {
	cl := zipclient.New(ctx)
	cl.Use(iammiddleware.IAMTokenRequired())
	if coreOnly {
		RouteCore(cl.Router, middleware.TokenRequired())
	} else {
		Route(cl.Router, middleware.TokenRequired())
	}
	return cl
}

// cartTokens holds the guest secret each created cart was issued, so a request
// to /store/carts/<id>/... presents it as the shopper's browser would. A request
// that sets X-Cart-Token itself (even to "") presents exactly that instead.
var cartTokens sync.Map

// hostShops is the organization whose publishable key each storefront sends. A
// request's own headers override it.
var hostShops = map[string]string{
	"carbon.hanzo.app": "carbon", "carbondistrict.ie": "carbon", "carbondistrict.co.uk": "carbon",
	"acme.hanzo.app": "acme",
}

func doJSONReq(cl *zipclient.Client, method, path, host, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Host = host
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if _, explicit := headers[cartTokenHeader]; !explicit {
		if rest, ok := strings.CutPrefix(path, "/store/carts/"); ok {
			id, _, _ := strings.Cut(rest, "/")
			if tok, ok := cartTokens.Load(id); ok {
				req.Header.Set(cartTokenHeader, tok.(string))
			}
		}
	}
	if shop, ok := hostShops[host]; ok {
		req.Header.Set("x-publishable-api-key", identity.Key(shop))
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := cl.Do(req)
	if tok := w.Header().Get(cartTokenHeader); tok != "" && method == http.MethodPost && path == "/store/carts" {
		var r struct {
			Cart struct {
				ID string `json:"id"`
			} `json:"cart"`
		}
		if json.Unmarshal(w.Body.Bytes(), &r) == nil && r.Cart.ID != "" {
			cartTokens.Store(r.Cart.ID, tok)
		}
	}
	return w
}

func TestStorefrontCartLifecycle_RouteAndRouteCore(t *testing.T) {
	env := setupCartTestEnv(t)

	for _, tc := range []struct {
		name     string
		coreOnly bool
		host     string
		headers  map[string]string
	}{
		{
			name:     "Route_anonymous_carbon",
			coreOnly: false,
			host:     "carbon.hanzo.app",
			headers:  map[string]string{"X-Org-Id": "acme"}, // spoofed X-Org-Id ignored
		},
		{
			name:     "RouteCore_active_publishable_key_api_host",
			coreOnly: true,
			host:     "api.hanzo.ai",
			headers:  map[string]string{"x-publishable-api-key": env.activePubTok},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cl := newCartClient(env.ctx, tc.coreOnly)

			// 1. POST /store/carts
			w := doJSONReq(cl, http.MethodPost, "/store/carts", tc.host,
				`{"region_id":"`+env.ieRegion.Id()+`","locale":"en-IE","email":"driver@example.ie"}`,
				tc.headers)
			expectStatus(t, tc.name, "POST /store/carts", w, http.StatusOK)
			if !strings.Contains(w.Header().Get("Cache-Control"), "no-store") || w.Header().Get("CDN-Cache-Control") != "no-store" {
				t.Fatalf("expected private no-store cache headers, got CC=%q CDN=%q",
					w.Header().Get("Cache-Control"), w.Header().Get("CDN-Cache-Control"))
			}

			var createResp struct {
				Cart StoreCartDTO `json:"cart"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &createResp); err != nil {
				t.Fatalf("decode create cart: %v\nbody: %s", err, w.Body.String())
			}
			cartID := createResp.Cart.ID
			if cartID == "" {
				t.Fatalf("expected non-empty cart id")
			}
			if createResp.Cart.RegionID != env.ieRegion.Id() || createResp.Cart.CurrencyCode != "eur" {
				t.Fatalf("unexpected region/currency: %+v", createResp.Cart)
			}
			if createResp.Cart.Locale != "en-IE" || createResp.Cart.Email != "driver@example.ie" {
				t.Fatalf("unexpected locale/email: %+v", createResp.Cart)
			}
			if createResp.Cart.Items == nil || len(createResp.Cart.Items) != 0 {
				t.Fatalf("expected empty non-nil items slice, got %#v", createResp.Cart.Items)
			}

			// 2. GET /store/carts/:cartid
			w = doJSONReq(cl, http.MethodGet, "/store/carts/"+cartID, tc.host, "", tc.headers)
			expectStatus(t, tc.name, "GET /store/carts/:id", w, http.StatusOK)

			// 3. POST /store/carts/:cartid/line-items (variant)
			w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/line-items", tc.host,
				`{"variant_id":"`+env.pubVar.Id()+`","quantity":1}`, tc.headers)
			expectStatus(t, tc.name, "POST line-items", w, http.StatusOK)
			var addResp struct {
				Cart StoreCartDTO `json:"cart"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &addResp); err != nil {
				t.Fatalf("decode add line item: %v", err)
			}
			if len(addResp.Cart.Items) != 1 {
				t.Fatalf("expected 1 line item, got %d", len(addResp.Cart.Items))
			}
			item0 := addResp.Cart.Items[0]
			if item0.Quantity != 1 || item0.UnitPrice != 899 || item0.Total != 899 || item0.ProductHandle != "g80-carbon-front-lip" {
				t.Fatalf("unexpected line item: %+v", item0)
			}
			if addResp.Cart.Subtotal != 899 || addResp.Cart.ItemSubtotal != 899 || addResp.Cart.Total != 899 {
				t.Fatalf("unexpected cart totals: subtotal=%v item_subtotal=%v total=%v",
					addResp.Cart.Subtotal, addResp.Cart.ItemSubtotal, addResp.Cart.Total)
			}

			// 4. Adding same variant increments quantity.
			w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/line-items", tc.host,
				`{"variant_id":"`+env.pubVar.Id()+`","quantity":1}`, tc.headers)
			expectStatus(t, tc.name, "POST line-items increment", w, http.StatusOK)
			if err := json.Unmarshal(w.Body.Bytes(), &addResp); err != nil {
				t.Fatalf("decode increment: %v", err)
			}
			if len(addResp.Cart.Items) != 1 || addResp.Cart.Items[0].Quantity != 2 || addResp.Cart.Total != 1798 {
				t.Fatalf("expected quantity 2 total 1798, got items=%+v total=%v", addResp.Cart.Items, addResp.Cart.Total)
			}

			// 5. Adding single-variant product via product ID fallback works.
			w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/line-items", tc.host,
				`{"variant_id":"`+env.noVarProd.Id()+`","quantity":1}`, tc.headers)
			expectStatus(t, tc.name, "POST line-items product fallback", w, http.StatusOK)

			// 6. Hidden product / hidden variant / wrong-kind IDs MUST return 404.
			for _, badID := range []string{env.hiddenProd.Id(), env.hiddenVar.Id(), env.freeShip.Id(), "nonexistent-var"} {
				w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/line-items", tc.host,
					`{"variant_id":"`+badID+`","quantity":1}`, tc.headers)
				expectStatus(t, tc.name, "POST hidden/unknown line-item "+badID, w, http.StatusNotFound)
			}
			// Cross-kind ID passed as cartid or shipping option_id MUST return 404.
			w = doJSONReq(cl, http.MethodGet, "/store/carts/"+env.pubProd.Id(), tc.host, "", tc.headers)
			expectStatus(t, tc.name, "GET cart with product id", w, http.StatusNotFound)
			w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/shipping-methods", tc.host,
				`{"option_id":"`+env.pubProd.Id()+`"}`, tc.headers)
			expectStatus(t, tc.name, "POST shipping-methods with product id", w, http.StatusNotFound)

			// 7. POST /store/carts/:cartid/line-items/:lineid (set quantity)
			w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/line-items/"+item0.ID, tc.host,
				`{"quantity":3}`, tc.headers)
			expectStatus(t, tc.name, "POST update line-item", w, http.StatusOK)
			var updLineResp struct {
				Cart StoreCartDTO `json:"cart"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &updLineResp); err != nil {
				t.Fatalf("decode update line-item: %v", err)
			}
			// 3 * 899 + 1 * 49 = 2746
			if updLineResp.Cart.Subtotal != 2746 || updLineResp.Cart.Total != 2746 {
				t.Fatalf("expected subtotal/total 2746, got subtotal=%v total=%v",
					updLineResp.Cart.Subtotal, updLineResp.Cart.Total)
			}

			// 8. POST /store/carts/:cartid (update region, email, addresses, metadata)
			w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID, tc.host, `{
				"region_id": "`+env.ukRegion.Id()+`",
				"email": "uk@example.co.uk",
				"shipping_address": {
					"first_name": "Alex",
					"last_name": "Driver",
					"address_1": "10 Downing St",
					"city": "London",
					"postal_code": "SW1A 2AA",
					"country_code": "gb",
					"phone": "+441234567890"
				},
				"billing_address": {
					"first_name": "Alex",
					"last_name": "Driver",
					"address_1": "10 Downing St",
					"city": "London",
					"postal_code": "SW1A 2AA",
					"country_code": "gb"
				},
				"metadata": {"note": "leave at gate", "_region_id": "spoofed"}
			}`, tc.headers)
			expectStatus(t, tc.name, "POST /store/carts/:id", w, http.StatusOK)
			var updCartResp struct {
				Cart StoreCartDTO `json:"cart"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &updCartResp); err != nil {
				t.Fatalf("decode update cart: %v", err)
			}
			if updCartResp.Cart.RegionID != env.ukRegion.Id() || updCartResp.Cart.CurrencyCode != "gbp" {
				t.Fatalf("expected UK GBP region after update, got region=%q cur=%q",
					updCartResp.Cart.RegionID, updCartResp.Cart.CurrencyCode)
			}
			if updCartResp.Cart.ShippingAddress == nil || updCartResp.Cart.ShippingAddress.FirstName != "Alex" ||
				updCartResp.Cart.ShippingAddress.CountryCode != "gb" || updCartResp.Cart.ShippingAddress.Phone != "+441234567890" {
				t.Fatalf("unexpected shipping_address: %+v", updCartResp.Cart.ShippingAddress)
			}
			if updCartResp.Cart.Metadata["note"] != "leave at gate" {
				t.Fatalf("expected public metadata preserved, got %#v", updCartResp.Cart.Metadata)
			}
			if _, leaked := updCartResp.Cart.Metadata["_region_id"]; leaked {
				t.Fatalf("internal _region_id leaked into public cart metadata: %#v", updCartResp.Cart.Metadata)
			}

			// 9. POST /store/carts/:cartid/shipping-methods
			w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/shipping-methods", tc.host,
				`{"option_id":"`+env.paidShip.Id()+`"}`, tc.headers)
			expectStatus(t, tc.name, "POST shipping-methods", w, http.StatusOK)
			var shipResp struct {
				Cart StoreCartDTO `json:"cart"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &shipResp); err != nil {
				t.Fatalf("decode shipping-methods: %v", err)
			}
			if len(shipResp.Cart.ShippingMethods) != 1 || shipResp.Cart.ShippingMethods[0].ShippingOptionID != env.paidShip.Id() {
				t.Fatalf("unexpected shipping_methods: %+v", shipResp.Cart.ShippingMethods)
			}
			// 2746 + 25 = 2771
			if shipResp.Cart.ShippingTotal != 25 || shipResp.Cart.ShippingSubtotal != 25 || shipResp.Cart.Total != 2771 {
				t.Fatalf("expected shipping=25 total=2771, got shipping=%v total=%v",
					shipResp.Cart.ShippingTotal, shipResp.Cart.Total)
			}

			// 10. POST /store/carts/:cartid/complete is refused while the org has not
			// switched native checkout on: checkout stays where it runs today.
			w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/complete", tc.host, "", tc.headers)
			expectStatus(t, tc.name, "POST complete", w, http.StatusForbidden)
			if !strings.Contains(w.Body.String(), "native_checkout_disabled") {
				t.Fatalf("expected native_checkout_disabled, got %s", w.Body.String())
			}

			// 11. DELETE /store/carts/:cartid/line-items/:lineid
			w = doJSONReq(cl, http.MethodDelete, "/store/carts/"+cartID+"/line-items/"+item0.ID, tc.host, "", tc.headers)
			expectStatus(t, tc.name, "DELETE line-item", w, http.StatusOK)
			var delResp struct {
				ID      string       `json:"id"`
				Object  string       `json:"object"`
				Deleted bool         `json:"deleted"`
				Parent  StoreCartDTO `json:"parent"`
				Cart    StoreCartDTO `json:"cart"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &delResp); err != nil {
				t.Fatalf("decode delete line-item: %v", err)
			}
			if !delResp.Deleted || delResp.ID != item0.ID || len(delResp.Parent.Items) != 1 || len(delResp.Cart.Items) != 1 {
				t.Fatalf("unexpected delete response: %+v", delResp)
			}
			// Remaining: 1 * 49 + 25 shipping = 74
			if delResp.Cart.Subtotal != 49 || delResp.Cart.Total != 74 {
				t.Fatalf("expected subtotal=49 total=74 after delete, got subtotal=%v total=%v",
					delResp.Cart.Subtotal, delResp.Cart.Total)
			}
		})
	}
}

func TestStorefrontCart_CrossTenantIsolation(t *testing.T) {
	env := setupCartTestEnv(t)
	cl := newCartClient(env.ctx, true)

	// Create a cart in acme and add an acme line item.
	w := doJSONReq(cl, http.MethodPost, "/store/carts", "acme.hanzo.app", `{"email":"alice@acme.test"}`, nil)
	expectStatus(t, "acme", "create cart", w, http.StatusOK)
	var acmeCartResp struct {
		Cart StoreCartDTO `json:"cart"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &acmeCartResp); err != nil {
		t.Fatalf("decode acme cart: %v", err)
	}
	acmeCartID := acmeCartResp.Cart.ID

	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+acmeCartID+"/line-items", "acme.hanzo.app",
		`{"variant_id":"`+env.acmeVar.Id()+`","quantity":2}`, nil)
	expectStatus(t, "acme", "add line-item", w, http.StatusOK)
	if err := json.Unmarshal(w.Body.Bytes(), &acmeCartResp); err != nil {
		t.Fatalf("decode acme cart after add: %v", err)
	}
	acmeLineID := acmeCartResp.Cart.Items[0].ID

	// Create a cart in carbon to test cross-tenant variant/shipping injection.
	w = doJSONReq(cl, http.MethodPost, "/store/carts", "carbon.hanzo.app", `{}`, nil)
	expectStatus(t, "carbon", "create cart", w, http.StatusOK)
	var carbonCartResp struct {
		Cart StoreCartDTO `json:"cart"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &carbonCartResp); err != nil {
		t.Fatalf("decode carbon cart: %v", err)
	}
	carbonCartID := carbonCartResp.Cart.ID

	// From carbon.hanzo.app (even with spoofed X-Org-Id: acme), EVERY operation
	// against acme's cart MUST return 404 (never 403, never 200, never mutate).
	spoofHdr := map[string]string{"X-Org-Id": "acme"}
	crossCalls := []struct {
		method, path, body string
	}{
		{http.MethodGet, "/store/carts/" + acmeCartID, ""},
		{http.MethodPost, "/store/carts/" + acmeCartID, `{"email":"hacked@evil.test"}`},
		{http.MethodPost, "/store/carts/" + acmeCartID + "/line-items", `{"variant_id":"` + env.pubVar.Id() + `","quantity":1}`},
		{http.MethodPost, "/store/carts/" + acmeCartID + "/line-items/" + acmeLineID, `{"quantity":99}`},
		{http.MethodDelete, "/store/carts/" + acmeCartID + "/line-items/" + acmeLineID, ""},
		{http.MethodPost, "/store/carts/" + acmeCartID + "/shipping-methods", `{"option_id":"` + env.freeShip.Id() + `"}`},
		{http.MethodPost, "/store/carts/" + acmeCartID + "/complete", ""},
	}
	for _, tc := range crossCalls {
		w := doJSONReq(cl, tc.method, tc.path, "carbon.hanzo.app", tc.body, spoofHdr)
		expectStatus(t, "cross-tenant", tc.method+" "+tc.path, w, http.StatusNotFound)
	}

	// Carbon cart cannot add acme's variant or acme's shipping option (404).
	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+carbonCartID+"/line-items", "carbon.hanzo.app",
		`{"variant_id":"`+env.acmeVar.Id()+`","quantity":1}`, spoofHdr)
	expectStatus(t, "cross-tenant-variant", "POST line-items", w, http.StatusNotFound)

	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+carbonCartID+"/shipping-methods", "carbon.hanzo.app",
		`{"option_id":"`+env.acmeShip.Id()+`"}`, spoofHdr)
	expectStatus(t, "cross-tenant-shipping", "POST shipping-methods", w, http.StatusNotFound)

	// Verify acme's cart is completely unmodified.
	w = doJSONReq(cl, http.MethodGet, "/store/carts/"+acmeCartID, "acme.hanzo.app", "", nil)
	expectStatus(t, "acme-verify", "GET acme cart", w, http.StatusOK)
	var verifyResp struct {
		Cart StoreCartDTO `json:"cart"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &verifyResp); err != nil {
		t.Fatalf("decode verify acme cart: %v", err)
	}
	if verifyResp.Cart.Email != "alice@acme.test" || len(verifyResp.Cart.Items) != 1 || verifyResp.Cart.Items[0].Quantity != 2 {
		t.Fatalf("acme cart was mutated across tenant boundary: %+v", verifyResp.Cart)
	}
}

func TestStorefrontCart_NegativeAuthzNoStorePatchingAuthority(t *testing.T) {
	env := setupCartTestEnv(t)

	for _, coreOnly := range []bool{false, true} {
		mode := "Route"
		if coreOnly {
			mode = "RouteCore"
		}
		t.Run(mode, func(t *testing.T) {
			cl := newCartClient(env.ctx, coreOnly)

			callers := []struct {
				name       string
				headers    map[string]string
				wantStatus []int
			}{
				{
					name:       "anonymous@carbon.hanzo.app",
					headers:    map[string]string{"x-publishable-api-key": ""},
					wantStatus: []int{http.StatusUnauthorized},
				},
				{
					name: "stale-storefront-token@carbon.hanzo.app",
					headers: map[string]string{
						"x-publishable-api-key": env.stalePubTok,
						"Authorization":         "Bearer " + env.stalePubTok,
					},
					wantStatus: []int{http.StatusUnauthorized},
				},
				{
					name: "active-published-token@carbon.hanzo.app",
					headers: map[string]string{
						"x-publishable-api-key": env.activePubTok,
					},
					wantStatus: []int{http.StatusForbidden},
				},
				{
					name: "plain-iam-customer@carbon.hanzo.app",
					headers: map[string]string{
						"X-Org-Id":  "carbon",
						"X-User-Id": "shopper-42",
					},
					wantStatus: []int{http.StatusForbidden},
				},
			}

			storeID := env.carbonStore.Id()
			storeMutationTargets := []struct {
				method, path, body string
				allow404OnAuthed   bool
			}{
				{http.MethodPatch, "/store/" + storeID, `{"name":"Pwned"}`, false},
				{http.MethodPut, "/store/" + storeID, `{"name":"Pwned"}`, false},
				{http.MethodPost, "/store/" + storeID, `{"name":"Pwned"}`, true},
				{http.MethodPost, "/store", `{"name":"Rogue Store"}`, false},
				{http.MethodDelete, "/store/" + storeID, "", false},
				{http.MethodPatch, "/store/" + storeID + "/listing/lip", `{"sku":"PWNED"}`, false},
				{http.MethodPut, "/store/" + storeID + "/listing/lip", `{"sku":"PWNED"}`, false},
				{http.MethodPost, "/store/" + storeID + "/listing/lip", `{"sku":"PWNED"}`, false},
				{http.MethodDelete, "/store/" + storeID + "/listing/lip", "", false},
				{http.MethodPut, "/store/carts", `{"name":"Pwned"}`, false},
				{http.MethodPatch, "/store/carts", `{"name":"Pwned"}`, false},
				{http.MethodDelete, "/store/carts", "", false},
				{http.MethodPut, "/store/payment-collections", `{"name":"Pwned"}`, false},
				{http.MethodPatch, "/store/payment-collections", `{"name":"Pwned"}`, false},
				{http.MethodDelete, "/store/payment-collections", "", false},
			}

			for _, caller := range callers {
				for _, target := range storeMutationTargets {
					w := doJSONReq(cl, target.method, target.path, "carbon.hanzo.app", target.body, caller.headers)
					allowed := false
					for _, s := range caller.wantStatus {
						if w.Code == s {
							allowed = true
							break
						}
					}
					if !allowed && target.allow404OnAuthed && caller.wantStatus[0] == http.StatusForbidden && w.Code == http.StatusNotFound {
						allowed = true
					}
					if !allowed {
						t.Fatalf("%s %s %s %s: got %d, want %v\nbody: %s",
							mode, caller.name, target.method, target.path, w.Code, caller.wantStatus, w.Body.String())
					}
				}
			}

			// Anonymous GET /store/carts MUST stay 401 (no anonymous cart listing).
			w := doJSONReq(cl, http.MethodGet, "/store/carts", "carbon.hanzo.app", "", map[string]string{"x-publishable-api-key": ""})
			expectStatus(t, mode+"-anon", "GET /store/carts", w, http.StatusUnauthorized)

			// Unknown host, spoofed X-Forwarded-Host, disabled org, unpublished store,
			// and expired admin token MUST fail closed on POST /store/carts.
			for _, host := range []string{"api.hanzo.ai", "evil.example.com", ""} {
				hdrs := map[string]string{"X-Org-Id": "carbon"}
				if host != "" {
					hdrs["X-Forwarded-Host"] = "carbon.hanzo.app"
				}
				w := doJSONReq(cl, http.MethodPost, "/store/carts", host, `{}`, hdrs)
				expectStatus(t, mode+"-unknown-"+host, "POST /store/carts", w, http.StatusUnauthorized)
			}
			for _, host := range []string{"private.hanzo.app", "suspended.hanzo.app"} {
				w := doJSONReq(cl, http.MethodPost, "/store/carts", host, `{}`, nil)
				expectStatus(t, mode+"-unpub-"+host, "POST /store/carts", w, http.StatusUnauthorized)
			}
			w = doJSONReq(cl, http.MethodPost, "/store/carts", "carbon.hanzo.app", `{}`, map[string]string{
				"Authorization": "Bearer " + env.expiredAdmTok,
			})
			expectStatus(t, mode+"-expired-admin", "POST /store/carts", w, http.StatusUnauthorized)

			// Verify carbon store and its listing were NEVER modified in datastore.
			carbonDB := datastore.NewNamespaced(env.carbon.Namespaced(env.ctx))
			got := storemodel.New(carbonDB)
			if err := got.GetById(storeID); err != nil {
				t.Fatalf("reload carbon store: %v", err)
			}
			if got.Name != "Carbon District" || got.Listings["lip"].SKU != "ORIG-SKU" {
				t.Fatalf("carbon store was mutated by unauthorized caller: name=%q sku=%q",
					got.Name, got.Listings["lip"].SKU)
			}
		})
	}
}
