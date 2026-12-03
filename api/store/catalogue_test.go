// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zap-proto/zip"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/middleware"
	"github.com/hanzoai/commerce/middleware/iammiddleware"
	"github.com/hanzoai/commerce/models/bundle"
	"github.com/hanzoai/commerce/models/collection"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/product"
	commercestore "github.com/hanzoai/commerce/models/store"
	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/models/variant"
	"github.com/hanzoai/commerce/util/bit"
	"github.com/hanzoai/commerce/util/permission"
	"github.com/hanzoai/commerce/util/test/ae"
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

// get serves one request as this org, through the handler the route binds,
// with the storefront's Published key.
func (s *shop) get(pattern string, h zip.Handler, path string) (int, []byte) {
	s.t.Helper()
	return s.getAs(bit.Field(permission.Published), pattern, h, path)
}

// getAs is get with the given token permissions.
func (s *shop) getAs(perms bit.Field, pattern string, h zip.Handler, path string) (int, []byte) {
	s.t.Helper()
	app := zip.New(zip.Config{DisableStartupMessage: true})
	app.Raw(http.MethodGet, pattern, func(c *zip.Ctx) error {
		c.Locals("organization", s.org)
		c.Locals("permissions", perms)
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

// servedPage is a product page as a client decodes it.
type servedPage struct {
	Models []struct {
		Id       string        `json:"id"`
		Slug     string        `json:"slug"`
		Name     string        `json:"name"`
		Price    int64         `json:"price"`
		Currency currency.Type `json:"currency"`
		Variants []struct {
			SKU      string        `json:"sku"`
			Price    int64         `json:"price"`
			Currency currency.Type `json:"currency"`
		} `json:"variants"`
	} `json:"models"`
	Count    int              `json:"count"`
	Decimals map[string]int32 `json:"decimals"`
}

func (s *shop) products(query string) (int, servedPage) {
	s.t.Helper()
	status, body := s.get("/v1/store/:storeid/product", listCatalogueProducts, "/v1/store/"+s.store.Id()+"/product"+query)
	var page servedPage
	if status == 200 {
		if err := json.Unmarshal(body, &page); err != nil {
			s.t.Fatalf("decode %s: %v", body, err)
		}
	}
	return status, page
}

func slugs(p servedPage) []string {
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
	// The page says how many digits its currency's cents carry, so a client
	// reads 50000 as 500.00 EUR by this API's own rule.
	if len(page.Decimals) != 1 || page.Decimals["eur"] != 2 {
		t.Fatalf("decimals %v, want map[eur:2]", page.Decimals)
	}
}

// A shopper reading one item sees only what the catalogue shows: a product
// hidden on itself, or by the store's listing (stored under its slug, as
// SetListing keys them), is not found.
func TestGetItemShowsOnlyWhatAShopperMaySee(t *testing.T) {
	defer withResolver(t)()
	s := newShop(t, "seeorg")
	s.product("bonnet", "Bonnet", 120000, false, t0)
	s.product("draft", "Draft", 1000, true, t0)
	s.product("wing", "Wing", 1000, false, t0)
	hide := true
	s.store.Listings = commercestore.Listings{"wing": {Hidden: &hide}}
	if err := s.store.Put(); err != nil {
		t.Fatal(err)
	}

	for key, want := range map[string]int{"bonnet": 200, "draft": 404, "wing": 404} {
		status, body := s.get("/v1/store/:storeid/product/:key", getItem("product"), "/v1/store/"+s.store.Id()+"/product/"+key)
		if status != want {
			t.Errorf("product %q: status %d (%s), want %d", key, status, body, want)
		}
	}

	// A variant is seen only with its product.
	for slug, want := range map[string]int{"bonnet": 200, "draft": 404} {
		parent := product.New(s.db)
		if err := parent.GetById(slug); err != nil {
			t.Fatal(err)
		}
		v := variant.New(s.db)
		v.ProductId, v.SKU, v.Name = parent.Id(), "REC-"+slug, slug
		if err := v.Create(); err != nil {
			t.Fatal(err)
		}
		status, body := s.get("/v1/store/:storeid/variant/:key", getItem("variant"), "/v1/store/"+s.store.Id()+"/variant/"+v.Id())
		if status != want {
			t.Errorf("variant of %q: status %d (%s), want %d", slug, status, body, want)
		}
	}
}

// A bundle has no currency of its own; applying its listing must not panic
// setting one. A bundle is shown only once published.
func TestGetItemAppliesABundlesListing(t *testing.T) {
	defer withResolver(t)()
	s := newShop(t, "bundleorg")
	draft := bundle.New(s.db)
	draft.Slug, draft.Name = "draft-kit", "Draft Kit"
	if err := draft.Create(); err != nil {
		t.Fatal(err)
	}
	if status, _ := s.get("/v1/store/:storeid/bundle/:key", getItem("bundle"), "/v1/store/"+s.store.Id()+"/bundle/"+draft.Id()); status != 404 {
		t.Fatalf("unpublished bundle: status %d, want 404", status)
	}

	b := bundle.New(s.db)
	b.Slug, b.Name, b.Published = "kit", "Kit", true
	if err := b.Create(); err != nil {
		t.Fatal(err)
	}
	name := "Track Kit"
	s.store.Listings = commercestore.Listings{b.Id(): {Name: &name}}
	if err := s.store.Put(); err != nil {
		t.Fatal(err)
	}

	status, body := s.get("/v1/store/:storeid/bundle/:key", getItem("bundle"), "/v1/store/"+s.store.Id()+"/bundle/"+b.Id())
	var got struct {
		Name string `json:"name"`
	}
	if status != 200 || json.Unmarshal(body, &got) != nil || got.Name != name {
		t.Fatalf("status %d body %s, want 200 named %q", status, body, name)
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

// Listings are found by any of an item's keys, as getListing finds them: a
// product's by its slug, a variant's by its SKU. A variant's listing prices the
// variant, which is what a shopper buys.
func TestCatalogueFindsListingsByAnyKey(t *testing.T) {
	defer withResolver(t)()
	s := newShop(t, "keyorg")
	s.product("lip", "Front Lip", 50000, false, t0)
	s.product("wing", "Wing", 90000, false, t0.Add(time.Hour))

	hide, price := true, currency.Cents(42000)
	s.store.Listings = commercestore.Listings{
		"wing":    {Hidden: &hide},
		"VAR-lip": {Price: &price},
	}
	if err := s.store.Put(); err != nil {
		t.Fatal(err)
	}

	_, page := s.products("")
	if !same(slugs(page), []string{"lip"}) {
		t.Fatalf("got %v, want the wing hidden by its slug-keyed listing", slugs(page))
	}
	if v := page.Models[0].Variants; len(v) != 1 || v[0].Price != 42000 || v[0].Currency != currency.EUR {
		t.Fatalf("lip variants %+v, want one priced 42000 eur by its listing", v)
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

// The storefront's Published key reads /store/current: it gets the shopfront,
// never the store's integration keys, listings or contacts. The org's admin
// gets the store whole.
func TestCurrentShowsAShopfrontToANonAdmin(t *testing.T) {
	defer withResolver(t)()
	s := newShop(t, "frontorg")
	s.store.Email = "owner@example.com"
	s.store.Mailchimp.APIKey = "mc-secret"
	s.store.Countries = []string{"ie"}
	hide := true
	s.store.Listings = commercestore.Listings{"secret-wing": {Hidden: &hide}}
	if err := s.store.Put(); err != nil {
		t.Fatal(err)
	}

	status, front := s.get("/v1/store/current", getCurrent, "/v1/store/current")
	if status != 200 {
		t.Fatalf("status %d (%s), want 200", status, front)
	}
	for _, leak := range []string{"mc-secret", "owner@example.com", "secret-wing", "listings"} {
		if bytes.Contains(front, []byte(leak)) {
			t.Errorf("shopfront carries %q: %s", leak, front)
		}
	}
	if !bytes.Contains(front, []byte(`"countries":["ie"]`)) || !bytes.Contains(front, []byte(`"id":"`+s.store.Id()+`"`)) {
		t.Errorf("shopfront %s, want its id and countries [ie]", front)
	}

	_, whole := s.getAs(bit.Field(permission.Admin), "/v1/store/current", getCurrent, "/v1/store/current")
	if !bytes.Contains(whole, []byte("mc-secret")) || !bytes.Contains(whole, []byte("secret-wing")) {
		t.Errorf("admin view %s, want the whole store", whole)
	}
}

// A storefront's Published key reads a store as its shopfront, as at
// /store/current: never its listings, contacts or integration keys. Through the
// store's routes it used to get the store whole from GET /store/:storeid, and
// could list stores. The org's admin still gets the store whole.
func TestAStorefrontReadsAStoreAsItsShopfront(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	cl := newStoreAPI(ctx)

	w := sendStore(cl, http.MethodPost, "/store", `{"name":"s","currency":"eur","email":"owner@example.com",`+
		`"mailchimp":{"apiKey":"mc-secret"},"listings":{"secret-wing":{"hidden":true}}}`, "frontgetorg")
	if w.Code != http.StatusCreated {
		t.Fatalf("create: got %d\nbody: %s", w.Code, w.Body.String())
	}
	id := createdID(t, w.Body.Bytes())

	storefront := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Org-Id", "frontgetorg")
		req.Header.Set("X-User-Id", "storefront-frontgetorg")
		req.Header.Set(iammiddleware.HeaderUserPermissions, strconv.FormatInt(int64(permission.Published), 10))
		return cl.Do(req)
	}

	w = storefront("/store/" + id)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"`+id+`"`) {
		t.Fatalf("storefront get: got %d %s, want 200 with the store's id", w.Code, w.Body.String())
	}
	for _, leak := range []string{"mc-secret", "owner@example.com", "secret-wing", "listings"} {
		if strings.Contains(w.Body.String(), leak) {
			t.Errorf("storefront's store carries %q: %s", leak, w.Body.String())
		}
	}
	if w = storefront("/store"); w.Code != http.StatusForbidden {
		t.Errorf("storefront list: got %d %s, want 403", w.Code, w.Body.String())
	}

	if w = sendStore(cl, http.MethodGet, "/store/"+id, "", "frontgetorg"); !strings.Contains(w.Body.String(), "mc-secret") {
		t.Errorf("admin get: got %d %s, want the store whole", w.Code, w.Body.String())
	}
}

// The storefront's minted Published token (POST /store/token) takes the legacy
// token path: TokenRequired verifies it against its org and sets that org and
// the token's permissions, and nothing of IAM. Through the store's routes it
// reads the store's shopfront and cannot list stores; an Admin token of the
// same org gets the store whole, and another org's storefront gets nothing.
func TestAStorefrontTokenReadsAStoreAsItsShopfront(t *testing.T) {
	defer withResolver(t)()
	s := newShop(t, "tokenfrontorg")
	s.store.Email = "owner@example.com"
	s.store.Mailchimp.APIKey = "mc-secret"
	hide := true
	s.store.Listings = commercestore.Listings{"secret-wing": {Hidden: &hide}}
	if err := s.store.Put(); err != nil {
		t.Fatal(err)
	}

	// The org as TokenRequired reads it, with the dashboard's Admin token.
	dashboard := func(name string) string {
		org := organization.New(datastore.New(context.Background()))
		org.Name = name
		org.SecretKey = []byte(name + "-secret")
		if err := org.Put(); err != nil {
			t.Fatal(err)
		}
		token := org.AddToken("dashboard", permission.Admin)
		if err := org.Put(); err != nil {
			t.Fatal(err)
		}
		return token
	}
	admin := dashboard(s.org.Name)

	app := zip.New(zip.Config{DisableStartupMessage: true})
	Route(app.Group(""), middleware.TokenRequired())
	serve := func(method, token, path string) (int, string) {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", token)
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	// The storefront's token, minted as the admin mints it.
	mint := func(token string) string {
		t.Helper()
		status, body := serve(http.MethodPost, token, "/store/token")
		var got struct {
			Token string `json:"token"`
		}
		if status != 200 || json.Unmarshal([]byte(body), &got) != nil || got.Token == "" {
			t.Fatalf("mint: got %d %s, want 200 with a token", status, body)
		}
		return got.Token
	}
	published := mint(admin)
	// The storefront's own token cannot rotate itself: minting is the admin's.
	if status, body := serve(http.MethodPost, published, "/store/token"); status != 403 {
		t.Fatalf("storefront minting: got %d %s, want 403", status, body)
	}

	status, front := serve(http.MethodGet, published, "/store/"+s.store.Id())
	if status != 200 || !strings.Contains(front, `"id":"`+s.store.Id()+`"`) {
		t.Fatalf("storefront get: got %d %s, want 200 with the store's id", status, front)
	}
	for _, leak := range []string{"mc-secret", "owner@example.com", "secret-wing", "listings"} {
		if strings.Contains(front, leak) {
			t.Errorf("storefront's store carries %q: %s", leak, front)
		}
	}
	if status, body := serve(http.MethodGet, published, "/store"); status != 403 {
		t.Errorf("storefront list: got %d %s, want 403", status, body)
	}
	if status, whole := serve(http.MethodGet, admin, "/store/"+s.store.Id()); status != 200 || !strings.Contains(whole, "mc-secret") {
		t.Errorf("admin get: got %d %s, want the store whole", status, whole)
	}

	// Another org's storefront reads its own store, never this one.
	theirs := newShop(t, "tokenotherorg")
	other := mint(dashboard(theirs.org.Name))
	if status, body := serve(http.MethodGet, other, "/store/"+theirs.store.Id()); status != 200 ||
		!strings.Contains(body, `"id":"`+theirs.store.Id()+`"`) || strings.Contains(body, "listings") {
		t.Errorf("another org's storefront, its own store: got %d %s, want 200 with its shopfront", status, body)
	}
	status, body := serve(http.MethodGet, other, "/store/"+s.store.Id())
	if status != 404 {
		t.Errorf("another org's storefront: got %d %s, want 404", status, body)
	}
	for _, leak := range []string{"mc-secret", "owner@example.com", "secret-wing", "listings"} {
		if strings.Contains(body, leak) {
			t.Errorf("another org's storefront reads %q: %s", leak, body)
		}
	}
}

// A listing is the storefront's to read only when a shopper sees the item it
// names: not one that hides its item, nor one for an item hidden on its own
// record. The org's admin reads them all.
func TestListingsFollowTheirItems(t *testing.T) {
	defer withResolver(t)()
	s := newShop(t, "hidelistorg")
	s.product("lip", "Front Lip", 50000, false, t0)
	s.product("wing", "Wing", 90000, false, t0)
	s.product("draft", "Draft", 1000, true, t0)
	hide, price := true, currency.Cents(1000)
	s.store.Listings = commercestore.Listings{
		"wing":  {Hidden: &hide},
		"lip":   {Price: &price},
		"draft": {Price: &price},
	}
	if err := s.store.Put(); err != nil {
		t.Fatal(err)
	}
	base := "/v1/store/" + s.store.Id() + "/listing"

	_, list := s.get("/v1/store/:storeid/listing", listListing, base)
	for key, want := range map[string]bool{"lip": true, "wing": false, "draft": false} {
		if got := bytes.Contains(list, []byte(`"`+key+`":`)); got != want {
			t.Errorf("storefront listings %s: %q listed %v, want %v", list, key, got, want)
		}
	}
	for key, want := range map[string]int{"lip": 200, "wing": 404, "draft": 404} {
		if status, _ := s.get("/v1/store/:storeid/listing/:key", getListing, base+"/"+key); status != want {
			t.Errorf("storefront reading listing %q: status %d, want %d", key, status, want)
		}
	}
	admin := bit.Field(permission.Admin)
	if status, _ := s.getAs(admin, "/v1/store/:storeid/listing/:key", getListing, base+"/draft"); status != 200 {
		t.Errorf("admin reading the draft's listing: status %d, want 200", status)
	}
	if _, all := s.getAs(admin, "/v1/store/:storeid/listing", listListing, base); !bytes.Contains(all, []byte(`"wing":`)) {
		t.Errorf("admin listings %s, want wing too", all)
	}
}

// A storefront sees a listing exactly when it applies to an item a shopper
// sees, found as shown and an order find it (Lookup.Key): a variant's by
// its SKU or id, whether its product holds it or it is a record of its own
// (naming its product by id or slug, as the variant route reads it); a published
// bundle's; never one that names a shown product's slug but applies to a hidden
// product; and never one that would move a hidden product's record under a
// shown one.
func TestAShopperSeesTheListingsThatApplyToWhatTheyBuy(t *testing.T) {
	defer withResolver(t)()
	s := newShop(t, "seenorg")
	lip := s.product("lip", "Front Lip", 50000, false, t0)
	draft := s.product("draft", "Draft", 1000, true, t0)
	record := func(productId, sku string) *variant.Variant {
		v := variant.New(s.db)
		v.ProductId, v.SKU, v.Name = productId, sku, sku
		if err := v.Create(); err != nil {
			t.Fatal(err)
		}
		return v
	}
	gloss := record(lip.Id(), "REC-gloss")
	record(lip.Id(), "REC-matte")
	// A record may name its product by slug: GetById reads either.
	bySlug := record("lip", "REC-slug")
	hidden := record(draft.Id(), "REC-draft")
	kit := bundle.New(s.db)
	kit.Slug, kit.Name, kit.Published = "kit", "Kit", true
	if err := kit.Create(); err != nil {
		t.Fatal(err)
	}

	price, other := currency.Cents(42000), currency.Cents(1)
	s.store.Listings = commercestore.Listings{
		lip.Id():    {Price: &price},
		"VAR-lip":   {Price: &price},
		gloss.Id():  {Price: &price},
		"matte":     {SKU: "REC-matte", Price: &price},
		bySlug.Id(): {Price: &price},
		// A listing never renames its item: this one does not move the draft's
		// record under the lip.
		hidden.Id(): {ProductId: lip.Id(), Price: &price},
		"VAR-draft": {Price: &price},
		kit.Id():    {Price: &price},
		draft.Id():  {Slug: "lip", Price: &other},
	}
	if err := s.store.Put(); err != nil {
		t.Fatal(err)
	}
	base := "/v1/store/" + s.store.Id() + "/listing"

	for key, want := range map[string]int{
		lip.Id(): 200, "VAR-lip": 200, gloss.Id(): 200, "matte": 200, "REC-matte": 200, kit.Id(): 200, bySlug.Id(): 200,
		hidden.Id(): 404, "VAR-draft": 404, draft.Id(): 404,
		// "lip" is stored under no key; it names the draft's listing by slug.
		"lip": 404,
	} {
		if status, body := s.get("/v1/store/:storeid/listing/:key", getListing, base+"/"+key); status != want {
			t.Errorf("storefront reading listing %q: status %d (%s), want %d", key, status, body, want)
		}
	}
	for id, want := range map[string]int{bySlug.Id(): 200, gloss.Id(): 200, hidden.Id(): 404} {
		if status, body := s.get("/v1/store/:storeid/variant/:key", getItem("variant"), "/v1/store/"+s.store.Id()+"/variant/"+id); status != want {
			t.Errorf("storefront reading variant %q: status %d (%s), want %d", id, status, body, want)
		}
	}
	_, list := s.get("/v1/store/:storeid/listing", listListing, base)
	for key, want := range map[string]bool{
		lip.Id(): true, "VAR-lip": true, gloss.Id(): true, "matte": true, kit.Id(): true, bySlug.Id(): true,
		hidden.Id(): false, "VAR-draft": false, draft.Id(): false,
	} {
		if got := bytes.Contains(list, []byte(`"`+key+`":`)); got != want {
			t.Errorf("storefront listings %s: %q listed %v, want %v", list, key, got, want)
		}
	}
}

// A storefront reads a product as a shopper sees it: never its stock count,
// reservation or metadata.
func TestCatalogueServesOnlyWhatAShopperSees(t *testing.T) {
	defer withResolver(t)()
	s := newShop(t, "projorg")
	p := product.New(s.db)
	p.Slug, p.Name, p.Price, p.Currency = "lip", "Front Lip", 50000, currency.EUR
	p.Inventory = 7
	p.Reservation.ReservedBy = "reserver-JB-7f"
	p.Metadata = map[string]interface{}{"supplier": "secret-factory"}
	if err := p.Create(); err != nil {
		t.Fatal(err)
	}

	_, list := s.get("/v1/store/:storeid/product", listCatalogueProducts, "/v1/store/"+s.store.Id()+"/product")
	_, one := s.get("/v1/store/:storeid/product/:key", getItem("product"), "/v1/store/"+s.store.Id()+"/product/lip")
	for name, body := range map[string][]byte{"list": list, "item": one} {
		if !bytes.Contains(body, []byte(`"slug":"lip"`)) {
			t.Fatalf("%s: %s, want the lip", name, body)
		}
		for _, leak := range []string{"inventory", "reservation", "reserver-JB-7f", "metadata", "secret-factory"} {
			if bytes.Contains(body, []byte(leak)) {
				t.Errorf("%s carries %q: %s", name, leak, body)
			}
		}
	}
}

// The admin dashboard reads /store/current as an IAM org admin, whose token
// carries no Admin permission bit: it must still get the store whole.
func TestCurrentIsWholeForAnIAMOrgAdmin(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	cl := newStoreAPI(ctx)

	w := sendStore(cl, http.MethodPost, "/store", `{"name":"s","currency":"eur","email":"owner@example.com"}`, "iamadminorg")
	if w.Code != http.StatusCreated {
		t.Fatalf("create: got %d\nbody: %s", w.Code, w.Body.String())
	}
	w = sendStore(cl, http.MethodGet, "/store/current", "", "iamadminorg")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "owner@example.com") {
		t.Fatalf("current: got %d %s, want 200 with the whole store", w.Code, w.Body.String())
	}
}

// An id names one entity of one kind. A bundle's or a collection's id is no
// product's: read as a product it is not found, so an unpublished bundle is not
// served through the product route, nor a collection as a product.
func TestAnIdOfAnotherKindIsNotFound(t *testing.T) {
	defer withResolver(t)()
	s := newShop(t, "kindorg")
	b := bundle.New(s.db)
	b.Slug, b.Name = "draft-kit", "Draft Kit"
	if err := b.Create(); err != nil {
		t.Fatal(err)
	}
	col := s.collection("bmw", "BMW", false)

	for name, id := range map[string]string{"bundle": b.Id(), "collection": col.Id()} {
		if err := product.New(s.db).GetById(id); err == nil {
			t.Errorf("product read by a %s's id %q: found, want not found", name, id)
		}
		if status, body := s.get("/v1/store/:storeid/product/:key", getItem("product"), "/v1/store/"+s.store.Id()+"/product/"+id); status != 404 {
			t.Errorf("product route with a %s's id: status %d (%s), want 404", name, status, body)
		}
	}

	// An id of no kind (a string id) names a row of one kind too: a bundle
	// stored under "kit-by-name" is no product's.
	named := bundle.New(s.db)
	named.Name = "Named Kit"
	if err := named.SetKey("kit-by-name"); err != nil {
		t.Fatal(err)
	}
	if err := named.Put(); err != nil {
		t.Fatal(err)
	}
	if err := bundle.New(s.db).GetById("kit-by-name"); err != nil {
		t.Fatalf("bundle by its own string id: %v, want found", err)
	}
	if err := product.New(s.db).GetById("kit-by-name"); err == nil {
		t.Errorf("product read by a bundle's string id: found, want not found")
	}

	// A listing stored under the unpublished bundle's id applies to it alone:
	// the storefront does not see it.
	price := currency.Cents(1000)
	s.store.Listings = commercestore.Listings{b.Id(): {Price: &price}}
	if err := s.store.Put(); err != nil {
		t.Fatal(err)
	}
	if status, _ := s.get("/v1/store/:storeid/listing/:key", getListing, "/v1/store/"+s.store.Id()+"/listing/"+b.Id()); status != 404 {
		t.Errorf("storefront reading the bundle's listing: status %d, want 404", status)
	}
}
