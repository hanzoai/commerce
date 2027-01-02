// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package fitment

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/models/fitment"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/vehicle"
	"hanzo.ai/commerce/util/test/ae"
	"hanzo.ai/commerce/util/test/identity"
	"hanzo.ai/commerce/util/test/zipclient"
)

func TestPublicStorefrontFitmentReadsAndAuthBoundaries(t *testing.T) {
	t.Cleanup(func() { middleware.SetPublishableKeyResolver(nil) })

	ctx := ae.NewContext()
	defer ctx.Close()

	sysDB := datastore.New(ctx)
	carbon := organization.New(sysDB)
	carbon.Name = "carbon"
	carbon.FullName = "Carbon District"
	carbon.Enabled = true
	if err := carbon.Create(); err != nil {
		t.Fatalf("create carbon org: %v", err)
	}

	db := datastore.NewNamespaced(carbon.Namespaced(ctx))
	v, err := vehicle.Create(db, vehicle.Spec{
		Make:          "BMW",
		Model:         "M3",
		Generation:    "G80",
		BodyStyle:     "Saloon",
		Trim:          "Competition",
		BumperVariant: "M",
		Market:        "EU",
		YearFrom:      2021,
	}, time.Now())
	if err != nil {
		t.Fatalf("create vehicle: %v", err)
	}

	pubProd := product.New(db)
	pubProd.Name = "G80 Carbon Lip"
	pubProd.Slug = "g80-carbon-lip"
	pubProd.Available = true
	if err := pubProd.Create(); err != nil {
		t.Fatalf("create pub product: %v", err)
	}

	hiddenProd := product.New(db)
	hiddenProd.Name = "Hidden Draft Lip"
	hiddenProd.Slug = "hidden-draft-lip"
	hiddenProd.Hidden = true
	if err := hiddenProd.Create(); err != nil {
		t.Fatalf("create hidden product: %v", err)
	}

	pubFit, err := fitment.Record(db, fitment.Input{
		ProductId: pubProd.Id(),
		VehicleId: v.Id(),
		Verdict:   "verified",
		Evidence: []fitment.Evidence{{
			Kind:   "supplier_spec",
			Source: "https://private-supplier.internal/secret-sheet",
			Note:   "internal factory note",
		}},
	}, "merchant-alice", time.Now())
	if err != nil {
		t.Fatalf("record pub fitment: %v", err)
	}

	_, err = fitment.Record(db, fitment.Input{
		ProductId: hiddenProd.Id(),
		VehicleId: v.Id(),
		Verdict:   "verified",
		Evidence: []fitment.Evidence{{
			Kind:   "supplier_spec",
			Source: "https://private-supplier.internal/hidden",
			Note:   "secret draft",
		}},
	}, "merchant-alice", time.Now())
	if err != nil {
		t.Fatalf("record hidden fitment: %v", err)
	}

	middleware.SetPublishableKeyResolver(identity.Org)

	cl := zipclient.New(ctx)
	cl.Use(iammiddleware.IAMTokenRequired())
	Route(cl.Router, middleware.TokenRequired())

	// 1. Unauthenticated GET /vehicle and /vehicle/:id return 200 on verified host.
	for _, p := range []string{"/vehicle", "/vehicle/" + v.Id()} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.Host = "carbon.hanzo.app"
		req.Header.Set("x-publishable-api-key", identity.Key("carbon"))
		w := cl.Do(req)
		if w.Code != http.StatusOK {
			t.Fatalf("anon GET %s = %d %s, want 200", p, w.Code, w.Body.String())
		}
	}

	// 2. Unauthenticated GET /fitment/eligible supports both vehicle_id/include_unknown
	//    (used by live storefront) and excludes hidden products.
	req := httptest.NewRequest(http.MethodGet, "/fitment/eligible?vehicle_id="+v.Id()+"&include_unknown=false", nil)
	req.Host = "carbon.hanzo.app"
	req.Header.Set("x-publishable-api-key", identity.Key("carbon"))
	w := cl.Do(req)
	if w.Code != http.StatusOK {
		t.Fatalf("anon GET /fitment/eligible = %d %s, want 200", w.Code, w.Body.String())
	}
	var elig EligibleResponse
	if err := json.Unmarshal(w.Body.Bytes(), &elig); err != nil {
		t.Fatalf("decode eligible: %v", err)
	}
	if elig.Count != 1 || elig.Items[0].ProductId != pubProd.Id() {
		t.Fatalf("expected only published product in eligible response, got: %+v", elig)
	}

	// 3. Unauthenticated GET /fitment/verdict works for published product and 404s hidden.
	req = httptest.NewRequest(http.MethodGet, "/fitment/verdict?vehicle="+v.Id()+"&product="+pubProd.Slug, nil)
	req.Host = "carbondistrict.ie"
	req.Header.Set("x-publishable-api-key", identity.Key("carbon"))
	w = cl.Do(req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"verified"`) {
		t.Fatalf("anon GET /fitment/verdict pub = %d %s", w.Code, w.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/fitment/verdict?vehicle="+v.Id()+"&product="+hiddenProd.Id(), nil)
	req.Host = "carbondistrict.ie"
	req.Header.Set("x-publishable-api-key", identity.Key("carbon"))
	w = cl.Do(req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("anon GET /fitment/verdict hidden = %d %s, want 404", w.Code, w.Body.String())
	}

	// 4. Unauthenticated GET /fitment?productId=... returns shopper-safe view
	//    (no merchant evidence sources, notes, recordedBy, or revisions).
	req = httptest.NewRequest(http.MethodGet, "/fitment?productId="+pubProd.Id(), nil)
	req.Host = "carbon.hanzo.app"
	req.Header.Set("x-publishable-api-key", identity.Key("carbon"))
	w = cl.Do(req)
	if w.Code != http.StatusOK {
		t.Fatalf("anon GET /fitment = %d %s, want 200", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, secret := range []string{"private-supplier.internal", "internal factory note", "merchant-alice"} {
		if strings.Contains(body, secret) {
			t.Fatalf("public GET /fitment leaked merchant internal field %q: %s", secret, body)
		}
	}

	// 5. Unknown host fails closed with 401.
	req = httptest.NewRequest(http.MethodGet, "/vehicle", nil)
	req.Host = "api.hanzo.ai"
	if w := cl.Do(req); w.Code != http.StatusUnauthorized {
		t.Fatalf("anon@api.hanzo.ai GET /vehicle = %d, want 401", w.Code)
	}

	// 6. Internal audit record GET /fitment/:id and ALL writes stay 401 unauthenticated.
	protected := []struct {
		method, path, body string
	}{
		{http.MethodGet, "/fitment/" + pubFit.Id(), ""},
		{http.MethodPost, "/vehicle", g80},
		{http.MethodPatch, "/vehicle/" + v.Id(), `{"yearFrom":2022}`},
		{http.MethodPost, "/fitment", `{"productId":"x","vehicleId":"y","verdict":"verified"}`},
		{http.MethodPost, "/fitment/" + pubFit.Id() + "/evidence", `{"kind":"supplier_spec","source":"x"}`},
		{http.MethodPost, "/fitment/" + pubFit.Id() + "/assess", `{"verdict":"incompatible"}`},
	}
	for _, tc := range protected {
		r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		r.Host = "carbon.hanzo.app"
		if tc.body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		if w := cl.Do(r); w.Code != http.StatusUnauthorized {
			t.Fatalf("anon@carbon %s %s = %d %s, want 401", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
}
