// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/middleware/iammiddleware"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/util/test/ae"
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
