// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/middleware/iammiddleware"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/util/test/ae"
	"github.com/hanzoai/commerce/util/test/zipclient"
)

// orgAdmin is the edge-minted identity of an admin acting in its own org.
func orgAdmin(org string) map[string]string {
	return map[string]string{
		iammiddleware.HeaderUserIsOrgAdmin: "true",
		iammiddleware.HeaderUserOwner:      org,
		"X-Org-Id":                         org,
		"X-User-Id":                        "user-" + org + "-owner",
	}
}

func createdCurrency(t *testing.T, raw []byte) currency.Type {
	t.Helper()
	var out struct {
		Currency currency.Type `json:"currency"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	return out.Currency
}

// POST /v1/store with no currency, in an org with none, is refused. It used to
// create a USD store: Defaults() filled the empty currency in, and nothing said so.
func TestCreateStore_NoCurrencyAnywhereIsRefused(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	w := postStoreBody(newStoreAPI(ctx), `{"name":"onboarding-store"}`, orgAdmin("nocurrency"))
	if w.Code != http.StatusConflict {
		t.Fatalf("got %d, want 409\nbody: %s", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", w.Body.String(), err)
	}
	if body["error"] != "currency_required" {
		t.Fatalf("body = %s, want error \"currency_required\"", w.Body.String())
	}
}

// A store created with no currency takes the org's configured one.
func TestCreateStore_TakesTheOrgCurrency(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	org := organization.New(datastore.New(ctx))
	org.Name = "eurshop"
	org.Enabled = true
	org.Currency = currency.EUR
	if err := org.Create(); err != nil {
		t.Fatalf("create org: %v", err)
	}

	w := postStoreBody(newStoreAPI(ctx), `{"name":"onboarding-store"}`, orgAdmin("eurshop"))
	if w.Code != http.StatusCreated {
		t.Fatalf("got %d, want 201\nbody: %s", w.Code, w.Body.String())
	}
	if got := createdCurrency(t, w.Body.Bytes()); got != currency.EUR {
		t.Fatalf("store currency = %q, want %q", got, currency.EUR)
	}
}

// A currency the request names is the store's.
func TestCreateStore_TheRequestCurrencyIsKept(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	w := postStoreBody(newStoreAPI(ctx), `{"name":"onboarding-store","currency":"gbp"}`, orgAdmin("gbpshop"))
	if w.Code != http.StatusCreated {
		t.Fatalf("got %d, want 201\nbody: %s", w.Code, w.Body.String())
	}
	if got := createdCurrency(t, w.Body.Bytes()); got != currency.GBP {
		t.Fatalf("store currency = %q, want %q", got, currency.GBP)
	}
}

// sendStore sends one store write with the org admin's identity.
func sendStore(cl *zipclient.Client, method, path, body, org string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range orgAdmin(org) {
		req.Header.Set(k, v)
	}
	return cl.Do(req)
}

func createdID(t *testing.T, raw []byte) string {
	t.Helper()
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.ID == "" {
		t.Fatalf("decode id from %q: %v", raw, err)
	}
	return out.ID
}

// A PUT replaces the store, so one that names no currency, in an org with none,
// is refused rather than writing a store with no currency (it used to write USD).
// A PATCH that clears the currency is refused the same way.
func TestUpdateStore_NoCurrencyIsRefused(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	cl := newStoreAPI(ctx)

	w := sendStore(cl, http.MethodPost, "/store", `{"name":"s","currency":"eur"}`, "putshop")
	if w.Code != http.StatusCreated {
		t.Fatalf("create: got %d\nbody: %s", w.Code, w.Body.String())
	}
	id := createdID(t, w.Body.Bytes())

	for _, tc := range []struct{ method, body string }{
		{http.MethodPut, `{"name":"s"}`},
		{http.MethodPatch, `{"currency":""}`},
	} {
		w := sendStore(cl, tc.method, "/store/"+id, tc.body, "putshop")
		if w.Code != http.StatusConflict {
			t.Fatalf("%s %s: got %d, want 409\nbody: %s", tc.method, tc.body, w.Code, w.Body.String())
		}
	}

	// The store still prices in what it was created with.
	if got := readCurrency(t, cl, id, "putshop"); got != currency.EUR {
		t.Fatalf("store currency after refused writes = %q, want %q", got, currency.EUR)
	}
}

// An update never picks a currency for the store: a PUT that leaves it out is
// refused even in an org that has one, so it cannot reprice a GBP store in the
// org's EUR, and the store keeps the currency it was created with.
func TestUpdateStore_NeverTakesTheOrgCurrency(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	org := organization.New(datastore.New(ctx))
	org.Name = "eurputshop"
	org.Enabled = true
	org.Currency = currency.EUR
	if err := org.Create(); err != nil {
		t.Fatalf("create org: %v", err)
	}
	cl := newStoreAPI(ctx)

	w := sendStore(cl, http.MethodPost, "/store", `{"name":"s","currency":"gbp"}`, "eurputshop")
	if w.Code != http.StatusCreated {
		t.Fatalf("create: got %d\nbody: %s", w.Code, w.Body.String())
	}
	id := createdID(t, w.Body.Bytes())

	for _, tc := range []struct{ method, body string }{
		{http.MethodPut, `{"name":"s"}`},
		{http.MethodPatch, `{"currency":""}`},
	} {
		w := sendStore(cl, tc.method, "/store/"+id, tc.body, "eurputshop")
		if w.Code != http.StatusConflict {
			t.Fatalf("%s %s: got %d, want 409\nbody: %s", tc.method, tc.body, w.Code, w.Body.String())
		}
	}
	if got := readCurrency(t, cl, id, "eurputshop"); got != currency.GBP {
		t.Fatalf("store currency = %q, want %q", got, currency.GBP)
	}

	// A PUT naming its currency is kept.
	w = sendStore(cl, http.MethodPut, "/store/"+id, `{"name":"s","currency":"eur"}`, "eurputshop")
	if w.Code != http.StatusOK {
		t.Fatalf("put: got %d, want 200\nbody: %s", w.Code, w.Body.String())
	}
	if got := createdCurrency(t, w.Body.Bytes()); got != currency.EUR {
		t.Fatalf("store currency = %q, want %q", got, currency.EUR)
	}
}

// readCurrency reads a store back as the org admin, refusing anything but a 200
// so a failed read is never mistaken for an empty currency.
func readCurrency(t *testing.T, cl *zipclient.Client, id, org string) currency.Type {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/store/"+id, nil)
	for k, v := range orgAdmin(org) {
		req.Header.Set(k, v)
	}
	w := cl.Do(req)
	if w.Code != http.StatusOK {
		t.Fatalf("get store: got %d, want 200\nbody: %s", w.Code, w.Body.String())
	}
	return createdCurrency(t, w.Body.Bytes())
}
