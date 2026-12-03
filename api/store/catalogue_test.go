// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/zap-proto/zip"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/collection"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/product"
	commercestore "github.com/hanzoai/commerce/models/store"
	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/models/variant"
)

// shop is one org with one EUR store, seeded through the org's own namespace.
type shop struct {
	t     *testing.T
	org   *organization.Organization
	db    *datastore.Datastore
	store *commercestore.Store
}

func newShop(t *testing.T, name string) *shop {
	t.Helper()
	org := &organization.Organization{Name: name}
	db := datastore.NewNamespaced(org.Namespaced(context.Background()))
	stor, err := commercestore.EnsureDefault(db, currency.EUR)
	if err != nil {
		t.Fatal(err)
	}
	return &shop{t: t, org: org, db: db, store: stor}
}

// product stores a product; created orders them, newest last.
func (s *shop) product(slug, name string, price currency.Cents, hidden bool, created time.Time) *product.Product {
	s.t.Helper()
	p := product.New(s.db)
	p.Slug, p.Name, p.Price, p.Currency, p.Hidden = slug, name, price, currency.EUR, hidden
	p.SKU = "SKU-" + slug
	p.Variants = []*variant.Variant{{SKU: "VAR-" + slug, Name: name}}
	p.CreatedAt = created
	if err := p.Create(); err != nil {
		s.t.Fatal(err)
	}
	return p
}

func (s *shop) collection(slug, name string, published bool, products ...*product.Product) *collection.Collection {
	s.t.Helper()
	col := collection.New(s.db)
	col.Slug, col.Name, col.Published = slug, name, published
	for _, p := range products {
		col.ProductIds = append(col.ProductIds, p.Id())
	}
	if err := col.Create(); err != nil {
		s.t.Fatal(err)
	}
	return col
}

// get serves one request as this org, through the handler the route binds.
func (s *shop) get(pattern string, h zip.Handler, path string) (int, []byte) {
	s.t.Helper()
	app := zip.New(zip.Config{DisableStartupMessage: true})
	app.Raw(http.MethodGet, pattern, func(c *zip.Ctx) error {
		c.Locals("organization", s.org)
		return h(c)
	})
	resp, err := app.Test(httptest.NewRequest(http.MethodGet, path, nil))
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body
}

type productPage struct {
	Models []struct {
		Id       string        `json:"id"`
		Slug     string        `json:"slug"`
		Name     string        `json:"name"`
		Price    int64         `json:"price"`
		Currency currency.Type `json:"currency"`
		Variants []struct {
			SKU string `json:"sku"`
		} `json:"variants"`
	} `json:"models"`
	Count int `json:"count"`
}

func (s *shop) products(query string) (int, productPage) {
	s.t.Helper()
	status, body := s.get("/v1/store/:storeid/product", listCatalogueProducts, "/v1/store/"+s.store.Id()+"/product"+query)
	var page productPage
	if status == 200 {
		if err := json.Unmarshal(body, &page); err != nil {
			s.t.Fatalf("decode %s: %v", body, err)
		}
	}
	return status, page
}

func slugs(p productPage) []string {
	out := []string{}
	for _, m := range p.Models {
		out = append(out, m.Slug)
	}
	return out
}

func same(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

var t0 = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// GET /store/:storeid/product/:key read the store from the SHARED system DB while
// every org's store lives in the org's own namespace, so it 404ed on every real
// store. It must find the org's store and product.
func TestGetItemReadsTheOrgsOwnStore(t *testing.T) {
	defer withResolver(t)()
	s := newShop(t, "itemorg")
	p := s.product("bonnet", "Bonnet", 120000, false, t0)

	status, body := s.get("/v1/store/:storeid/product/:key", getItem("product"), "/v1/store/"+s.store.Id()+"/product/"+p.Slug)
	if status != 200 {
		t.Fatalf("status %d (%s), want 200", status, body)
	}
	var got struct {
		Slug string `json:"slug"`
	}
	if err := json.Unmarshal(body, &got); err != nil || got.Slug != "bonnet" {
		t.Fatalf("got %s, want the bonnet", body)
	}
}

func TestCatalogueShowsWhatAShopperMaySee(t *testing.T) {
	defer withResolver(t)()
	s := newShop(t, "showorg")
	s.product("lip", "Front Lip", 50000, false, t0)
	s.product("draft", "Draft Wing", 90000, true, t0.Add(time.Hour))
	s.product("mirror", "Mirror Caps", 30000, false, t0.Add(2*time.Hour))

	status, page := s.products("")
	if status != 200 {
		t.Fatalf("status %d, want 200", status)
	}
	if want := []string{"mirror", "lip"}; !same(slugs(page), want) || page.Count != 2 {
		t.Fatalf("got %v count %d, want %v (newest first, hidden left out) count 2", slugs(page), page.Count, want)
	}
}

// A listing is this store's view of a product: it can hide it, or reprice it in
// the store's currency, without touching the product itself.
func TestCatalogueAppliesTheStoresListing(t *testing.T) {
	defer withResolver(t)()
	s := newShop(t, "listorg")
	lip := s.product("lip", "Front Lip", 50000, false, t0)
	wing := s.product("wing", "Wing", 90000, false, t0.Add(time.Hour))

	hide, price := true, currency.Cents(45000)
	s.store.Listings = commercestore.Listings{
		wing.Id(): {Hidden: &hide},
		lip.Id():  {Price: &price},
	}
	if err := s.store.Put(); err != nil {
		t.Fatal(err)
	}

	_, page := s.products("")
	if !same(slugs(page), []string{"lip"}) {
		t.Fatalf("got %v, want the wing hidden by its listing", slugs(page))
	}
	if m := page.Models[0]; m.Price != 45000 || m.Currency != currency.EUR {
		t.Fatalf("lip priced %d %s, want the listing's 45000 eur", m.Price, m.Currency)
	}

	stored := product.New(s.db)
	if err := stored.GetById(lip.Id()); err != nil || stored.Price != 50000 {
		t.Fatalf("stored lip price %d (%v), want 50000 untouched", stored.Price, err)
	}
}

func TestCatalogueFilters(t *testing.T) {
	defer withResolver(t)()
	s := newShop(t, "filterorg")
	lip := s.product("m3-front-lip", "M3 Front Lip", 50000, false, t0)
	diff := s.product("m3-diffuser", "M3 Rear Diffuser", 80000, false, t0.Add(time.Hour))
	caps := s.product("rs3-mirror-caps", "RS3 Mirror Caps", 30000, false, t0.Add(2*time.Hour))
	s.collection("bmw", "BMW", true, lip, diff)
	s.collection("hidden", "Unpublished", false, caps)

	cases := []struct {
		name, query string
		want        []string
	}{
		{"every term must match, case-blind", "?q=m3%20LIP", []string{"m3-front-lip"}},
		{"a variant SKU matches", "?q=var-rs3", []string{"rs3-mirror-caps"}},
		{"slug is exact", "?slug=m3-diffuser", []string{"m3-diffuser"}},
		{"slug that is not there", "?slug=m3", []string{}},
		{"ids", "?id=" + lip.Id() + "," + caps.Id(), []string{"rs3-mirror-caps", "m3-front-lip"}},
		{"collection by slug", "?collection=bmw", []string{"m3-diffuser", "m3-front-lip"}},
		{"collection by id", "?collection=" + s.collectionID("bmw"), []string{"m3-diffuser", "m3-front-lip"}},
		{"collection and ids intersect", "?collection=bmw&id=" + caps.Id() + "," + lip.Id(), []string{"m3-front-lip"}},
		{"collection and q", "?collection=bmw&q=diffuser", []string{"m3-diffuser"}},
	}
	for _, tc := range cases {
		status, page := s.products(tc.query)
		if status != 200 || !same(slugs(page), tc.want) || page.Count != len(tc.want) {
			t.Errorf("%s: status %d got %v count %d, want %v", tc.name, status, slugs(page), page.Count, tc.want)
		}
	}

	if status, _ := s.products("?collection=hidden"); status != 404 {
		t.Errorf("unpublished collection: status %d, want 404", status)
	}
	if status, _ := s.products("?collection=nope"); status != 404 {
		t.Errorf("unknown collection: status %d, want 404", status)
	}
}

func (s *shop) collectionID(slug string) string {
	s.t.Helper()
	col := collection.New(s.db)
	if err := col.GetById(slug); err != nil {
		s.t.Fatal(err)
	}
	return col.Id()
}

func TestCataloguePages(t *testing.T) {
	defer withResolver(t)()
	s := newShop(t, "pageorg")
	for i, slug := range []string{"a", "b", "c", "d", "e"} {
		s.product(slug, slug, 1000, false, t0.Add(time.Duration(i)*time.Hour))
	}

	cases := []struct {
		query string
		want  []string
	}{
		{"?limit=2", []string{"e", "d"}},
		{"?limit=2&offset=2", []string{"c", "b"}},
		{"?limit=2&offset=4", []string{"a"}},
		{"?limit=2&offset=9", []string{}},
	}
	for _, tc := range cases {
		status, page := s.products(tc.query)
		if status != 200 || !same(slugs(page), tc.want) || page.Count != 5 {
			t.Errorf("%s: status %d got %v count %d, want %v count 5", tc.query, status, slugs(page), page.Count, tc.want)
		}
	}

	for _, bad := range []string{"?limit=0", "?limit=101", "?limit=x", "?offset=-1"} {
		if status, _ := s.products(bad); status != 400 {
			t.Errorf("%s: status %d, want 400", bad, status)
		}
	}
}

// An org reads only its own catalogue: another org's store id is not found, and
// another org's products never appear in its own.
func TestCatalogueStaysInsideTheOrg(t *testing.T) {
	defer withResolver(t)()
	mine := newShop(t, "mineorg")
	theirs := newShop(t, "theirsorg")
	mine.product("mine", "Mine", 1000, false, t0)
	theirs.product("theirs", "Theirs", 1000, false, t0)

	_, page := mine.products("")
	if !same(slugs(page), []string{"mine"}) {
		t.Fatalf("got %v, want only this org's product", slugs(page))
	}

	status, _ := mine.get("/v1/store/:storeid/product", listCatalogueProducts, "/v1/store/"+theirs.store.Id()+"/product")
	if status != 404 {
		t.Fatalf("another org's store: status %d, want 404", status)
	}
}

func TestCatalogueCollections(t *testing.T) {
	defer withResolver(t)()
	s := newShop(t, "colorg")
	s.collection("porsche", "Porsche", true)
	s.collection("audi", "audi", true)
	s.collection("draft", "Draft", false)

	status, body := s.get("/v1/store/:storeid/collection", listCatalogueCollections, "/v1/store/"+s.store.Id()+"/collection")
	if status != 200 {
		t.Fatalf("status %d (%s), want 200", status, body)
	}
	var page struct {
		Models []struct {
			Slug string `json:"slug"`
		} `json:"models"`
		Count int `json:"count"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, m := range page.Models {
		got = append(got, m.Slug)
	}
	if !same(got, []string{"audi", "porsche"}) || page.Count != 2 {
		t.Fatalf("got %v count %d, want [audi porsche] (published only, by name)", got, page.Count)
	}

	for key, want := range map[string]int{"porsche": 200, "draft": 404, "nope": 404} {
		status, _ := s.get("/v1/store/:storeid/collection/:key", getCatalogueCollection, "/v1/store/"+s.store.Id()+"/collection/"+key)
		if status != want {
			t.Errorf("collection %q: status %d, want %d", key, status, want)
		}
	}
}
