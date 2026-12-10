// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/datastore/query"
	"hanzo.ai/commerce/db"
	"hanzo.ai/commerce/models/organization"
	commercestore "hanzo.ai/commerce/models/store"
	"hanzo.ai/commerce/models/types/currency"
)

// withResolver installs the SAME per-org DB resolver the production commerce
// bootstrap installs (datastore.SetOrgDBResolver(app.DB.Org)), so
// datastore.NewNamespaced routes each org to its OWN physical store — the wiring
// the getCurrent fix depends on. Mirrors test/perorg.
func withResolver(t *testing.T) func() {
	t.Helper()
	dir, err := os.MkdirTemp("", "storecurrent-*")
	if err != nil {
		t.Fatal(err)
	}
	cfg := db.DefaultConfig()
	cfg.DataDir = dir
	cfg.EnableVectorSearch = false
	cfg.EnableDatastore = false
	mgr, err := db.NewManager(cfg)
	if err != nil {
		os.RemoveAll(dir)
		t.Fatalf("NewManager: %v", err)
	}
	sys, err := mgr.Org("system")
	if err != nil {
		mgr.Close()
		os.RemoveAll(dir)
		t.Fatalf("Org(system): %v", err)
	}
	datastore.SetDefaultDB(sys)
	query.SetDefaultDB(sys)
	datastore.SetOrgDBResolver(mgr.Org)

	return func() {
		datastore.SetOrgDBResolver(nil)
		datastore.SetDefaultDB(nil)
		query.SetDefaultDB(nil)
		mgr.Close()
		os.RemoveAll(dir)
	}
}

// patient is how long one in-process request may take. zip's default is one
// second, and a first request provisions an org's database and store, which
// took 1.4s on a loaded CI runner and failed the test as "i/o timeout".
var patient = zip.TestConfig{Timeout: 30 * time.Second, FailOnTimeout: true}

type storeResp struct {
	Store struct {
		ID       string        `json:"id"`
		Name     string        `json:"name"`
		Slug     string        `json:"slug"`
		Currency currency.Type `json:"currency"`
	} `json:"store"`
}

// serveCurrent drives the real getCurrent handler with the given org bound in
// context exactly as middleware.TokenRequired does (c.Locals("organization", …)),
// and returns the status and raw body. A nil org omits the binding.
func serveCurrent(t *testing.T, org *organization.Organization) (int, []byte) {
	t.Helper()
	app := zip.New(zip.Config{DisableStartupMessage: true})
	app.Raw(http.MethodGet, "/v1/store/current",
		func(c *zip.Ctx) error {
			if org != nil {
				c.Locals("organization", org)
			}
			return c.Next()
		},
		getCurrent,
	)
	resp, err := app.Test(httptest.NewRequest(http.MethodGet, "/v1/store/current", nil), patient)
	if err != nil {
		t.Fatalf("Test: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

// callCurrent is serveCurrent for an org with a configured currency, which must
// answer 200 with its store.
func callCurrent(t *testing.T, org string) storeResp {
	t.Helper()
	status, raw := serveCurrent(t, &organization.Organization{Name: org, Currency: currency.EUR})
	if status != http.StatusOK {
		t.Fatalf("org %q: getCurrent status = %d, want 200 (body %s)", org, status, raw)
	}
	var out storeResp
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("org %q: decode body %q: %v", org, string(raw), err)
	}
	return out
}

// TestGetCurrentProvisionsOrgScopedStore is the round-trip proof: an authenticated
// org's GET /v1/store/current resolves (and lazily provisions) a REAL org-scoped
// store id — never the phantom shared "default" — the id the content storefront
// edge needs to publish product imagery.
func TestGetCurrentProvisionsOrgScopedStore(t *testing.T) {
	defer withResolver(t)()

	karma := callCurrent(t, "karma")
	if karma.Store.ID == "" || karma.Store.ID == "default" {
		t.Fatalf("karma store id = %q, want a real provisioned id (not empty/\"default\")", karma.Store.ID)
	}
	if karma.Store.Slug != commercestore.DefaultSlug {
		t.Fatalf("karma store slug = %q, want %q", karma.Store.Slug, commercestore.DefaultSlug)
	}

	karma2 := callCurrent(t, "karma")
	if karma2.Store.ID != karma.Store.ID {
		t.Fatalf("second GET /store/current provisioned a new store: %q != %q", karma2.Store.ID, karma.Store.ID)
	}

	other := callCurrent(t, "acme")
	if other.Store.ID == "" || other.Store.ID == "default" {
		t.Fatalf("acme store id = %q, want a real provisioned id", other.Store.ID)
	}
	if other.Store.ID == karma.Store.ID {
		t.Fatalf("CROSS-TENANT LEAK: acme resolved karma's store id %q", karma.Store.ID)
	}
}

// A request with no org is unauthenticated. It used to answer 200 with a store
// named "Default Store", id "default", in USD: a store that looked real and was
// nobody's.
func TestGetCurrentNoOrgIsUnauthorized(t *testing.T) {
	defer withResolver(t)()

	status, raw := serveCurrent(t, nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("no-org status = %d, want 401 (body %s)", status, raw)
	}
	if strings.Contains(string(raw), `"default"`) {
		t.Fatalf("no-org answer carries the phantom store: %s", raw)
	}
}

// When the org's store cannot be read or provisioned, the answer is 503
// {"status":"unavailable"}, never a 200 carrying a made-up store.
func TestGetCurrentProvisioningFailureIsUnavailable(t *testing.T) {
	defer withResolver(t)()
	datastore.SetOrgDBResolver(func(string) (db.DB, error) {
		return nil, errors.New("store down")
	})

	status, raw := serveCurrent(t, &organization.Organization{Name: "karma", Currency: currency.EUR})
	if status != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 (body %s)", status, raw)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	if body["status"] != "unavailable" {
		t.Fatalf("body = %s, want status \"unavailable\"", raw)
	}
	if strings.Contains(string(raw), `"default"`) {
		t.Fatalf("unavailable answer carries the phantom store: %s", raw)
	}
}

// An org with no configured currency has no currency to give a new store, so
// provisioning one is refused (409 currency_required), never a silent USD.
func TestGetCurrentOrgWithoutCurrencyIsRefused(t *testing.T) {
	defer withResolver(t)()

	status, raw := serveCurrent(t, &organization.Organization{Name: "karma"})
	if status != http.StatusConflict {
		t.Fatalf("status = %d, want 409 (body %s)", status, raw)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	if body["error"] != "currency_required" {
		t.Fatalf("body = %s, want error \"currency_required\"", raw)
	}
}

// A provisioned store takes the org's configured currency.
func TestGetCurrentStoreTakesTheOrgCurrency(t *testing.T) {
	defer withResolver(t)()

	got := callCurrent(t, "carbon")
	if got.Store.Currency != currency.EUR {
		t.Fatalf("store currency = %q, want %q", got.Store.Currency, currency.EUR)
	}
}

// TestEnsureDefaultIsIdempotent proves the canonical provisioning primitive is
// idempotent at the datastore layer: repeated calls in one org's namespace return
// the SAME store, and a second org gets a distinct one.
func TestEnsureDefaultIsIdempotent(t *testing.T) {
	defer withResolver(t)()

	ctxA := (&organization.Organization{Name: "org-a"}).Namespaced(context.Background())
	a1, err := commercestore.EnsureDefault(datastore.NewNamespaced(ctxA), currency.EUR)
	if err != nil {
		t.Fatalf("EnsureDefault org-a: %v", err)
	}
	a2, err := commercestore.EnsureDefault(datastore.NewNamespaced(ctxA), currency.EUR)
	if err != nil {
		t.Fatalf("EnsureDefault org-a (2): %v", err)
	}
	if a1.Id() == "" || a1.Id() != a2.Id() {
		t.Fatalf("EnsureDefault not idempotent: %q vs %q", a1.Id(), a2.Id())
	}

	ctxB := (&organization.Organization{Name: "org-b"}).Namespaced(context.Background())
	b1, err := commercestore.EnsureDefault(datastore.NewNamespaced(ctxB), currency.EUR)
	if err != nil {
		t.Fatalf("EnsureDefault org-b: %v", err)
	}
	if b1.Id() == a1.Id() {
		t.Fatalf("CROSS-TENANT: org-b store id == org-a store id (%q)", a1.Id())
	}
}
