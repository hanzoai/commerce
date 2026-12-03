// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/zap-proto/zip"

	"github.com/hanzoai/commerce/models/collection"
	"github.com/hanzoai/commerce/models/mixin"
	"github.com/hanzoai/commerce/models/product"
	"github.com/hanzoai/commerce/models/store"
	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/util/json/http"
)

// The published catalogue: what a storefront shows a shopper, read with the
// org's Published storefront key (POST /store/token). It is one store's view of
// the org's products and collections:
//
//   - a product is shown unless it is hidden or deleted, after the store's
//     listing for it is applied, so a listing can hide or reprice a product in
//     this store alone;
//   - a collection is shown only when it is published.
//
// Both answer { "models": [...], "count": n }, the page shape every list on this
// API uses, where count is the number of matches before paging; a product page
// adds "decimals", the minor-unit digits of each currency it prices in.

const (
	catalogueDefaultLimit = 12
	catalogueMaxLimit     = 100
)

type cataloguePage struct {
	Models any `json:"models"`
	Count  int `json:"count"`
}

// productPage is a page of products, and the minor-unit digits of every
// currency it prices in, so a client reads its cents exactly as this API does
// (currency.Type.Decimals) rather than by a table of its own.
type productPage struct {
	Models   []shopProduct           `json:"models"`
	Count    int                     `json:"count"`
	Decimals map[currency.Type]int32 `json:"decimals"`
}

// decimalsOf is the minor-unit digits of every currency the products and their
// variants price in.
func decimalsOf(products []*product.Product) map[currency.Type]int32 {
	out := map[currency.Type]int32{}
	add := func(t currency.Type) {
		if t != "" {
			out[t] = t.Decimals()
		}
	}
	for _, p := range products {
		add(p.Currency)
		for _, v := range p.Variants {
			if v != nil {
				add(v.Currency)
			}
		}
	}
	return out
}

// productQuery is what GET /store/:storeid/product filters by. Every filter
// narrows; together they all must hold.
type productQuery struct {
	// terms: every term must appear, case-blind, in the name, slug or a SKU.
	terms []string
	// slug: exactly this product.
	slug string
	// ids: only these products.
	ids map[string]bool
	// collection: only products this published collection holds (id or slug).
	collection string

	limit, offset int
}

var errBadQuery = errors.New("bad catalogue query")

func parseProductQuery(c *zip.Ctx) (productQuery, error) {
	q := productQuery{
		terms:      strings.Fields(strings.ToLower(c.Query("q"))),
		slug:       strings.TrimSpace(c.Query("slug")),
		collection: strings.TrimSpace(c.Query("collection")),
		limit:      catalogueDefaultLimit,
	}
	if raw := strings.TrimSpace(c.Query("id")); raw != "" {
		q.ids = map[string]bool{}
		for _, id := range strings.Split(raw, ",") {
			if id = strings.TrimSpace(id); id != "" {
				q.ids[id] = true
			}
		}
	}
	var err error
	if q.limit, err = intParam(c, "limit", catalogueDefaultLimit, 1, catalogueMaxLimit); err != nil {
		return q, err
	}
	if q.offset, err = intParam(c, "offset", 0, 0, -1); err != nil {
		return q, err
	}
	return q, nil
}

// intParam reads a whole-number query value in [lo, hi] (hi < 0: no upper bound).
func intParam(c *zip.Ctx, name string, def, lo, hi int) (int, error) {
	raw := strings.TrimSpace(c.Query(name))
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < lo || (hi >= 0 && n > hi) {
		if hi >= 0 {
			return 0, fmt.Errorf("%w: %s must be a whole number from %d to %d", errBadQuery, name, lo, hi)
		}
		return 0, fmt.Errorf("%w: %s must be a whole number of at least %d", errBadQuery, name, lo)
	}
	return n, nil
}

func (q productQuery) matches(p *product.Product) bool {
	if q.slug != "" && p.Slug != q.slug {
		return false
	}
	// Id_, not Id(): a product read by GetAll has no datastore to allocate with.
	if q.ids != nil && !q.ids[p.Id_] {
		return false
	}
	if len(q.terms) == 0 {
		return true
	}
	hay := []string{strings.ToLower(p.Name), strings.ToLower(p.Slug), strings.ToLower(p.SKU)}
	for _, v := range p.Variants {
		if v != nil {
			hay = append(hay, strings.ToLower(v.SKU))
		}
	}
	for _, t := range q.terms {
		found := false
		for _, h := range hay {
			if strings.Contains(h, t) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// storeFor reads the addressed store from the caller org's own namespace, or
// renders 404 and returns nil.
func storeFor(c *zip.Ctx) *store.Store {
	id := c.Param("storeid")
	stor := store.New(orgNamespacedDB(c))
	if err := stor.GetById(id); err != nil {
		http.Fail(c, 404, fmt.Sprintf("Failed to retrieve store '%v': %v", id, err), err)
		return nil
	}
	return stor
}

// shown applies a store's listings (lk, one Lookup per read) to item (a
// product, variant or bundle) and, for a product, to each of its variants, as
// an order prices them (models/order UpdateEntitiesFromStore). It reports
// whether a shopper sees item: not deleted, not hidden once its listing is
// applied, and, for a kind that is published (a bundle), published.
func shown(lk *store.Lookup, item mixin.Entity) bool {
	lk.Apply(item)
	if p, ok := item.(*product.Product); ok {
		for _, v := range p.Variants {
			if v != nil {
				lk.Apply(v)
			}
		}
	}
	v := reflect.Indirect(reflect.ValueOf(item))
	flag := func(name string) (set, has bool) {
		f := v.FieldByName(name)
		if !f.IsValid() || f.Kind() != reflect.Bool {
			return false, false
		}
		return f.Bool(), true
	}
	if deleted, _ := flag("Deleted"); deleted {
		return false
	}
	if hidden, _ := flag("Hidden"); hidden {
		return false
	}
	// A bundle is shown only once published.
	if published, has := flag("Published"); has && !published {
		return false
	}
	return true
}

// publishedCollection reads a collection by id or slug, or nil when the org has
// none by that key or it is not published.
func publishedCollection(c *zip.Ctx, key string) *collection.Collection {
	col := collection.New(orgNamespacedDB(c))
	if err := col.GetById(key); err != nil || col.Deleted || !col.Published {
		return nil
	}
	return col
}

// listCatalogueProducts answers GET /store/:storeid/product: the products a
// shopper sees in this store, newest first, filtered by q, slug, id (comma
// separated) and collection, paged by limit (1–100, default 12) and offset.
func listCatalogueProducts(c *zip.Ctx) error {
	stor := storeFor(c)
	if stor == nil {
		return nil
	}
	q, err := parseProductQuery(c)
	if err != nil {
		return http.Fail(c, 400, err.Error(), err)
	}
	if q.collection != "" {
		col := publishedCollection(c, q.collection)
		if col == nil {
			err := fmt.Errorf("no published collection %q", q.collection)
			return http.Fail(c, 404, err.Error(), err)
		}
		held := map[string]bool{}
		for _, id := range col.ProductIds {
			held[id] = true
		}
		if q.ids != nil {
			for id := range q.ids {
				if !held[id] {
					delete(q.ids, id)
				}
			}
		} else {
			q.ids = held
		}
	}

	var all []*product.Product
	if _, err := product.Query(orgNamespacedDB(c)).Order("-CreatedAt").GetAll(&all); err != nil {
		return http.Fail(c, 500, "Failed to list products", err)
	}

	lk := stor.Lookup()
	matched := make([]*product.Product, 0, len(all))
	for _, p := range all {
		if shown(lk, p) && q.matches(p) {
			matched = append(matched, p)
		}
	}

	page := []*product.Product{}
	if q.offset < len(matched) {
		end := q.offset + q.limit
		if end > len(matched) {
			end = len(matched)
		}
		page = matched[q.offset:end]
	}
	models := make([]shopProduct, len(page))
	for i, p := range page {
		models[i] = shopProductOf(p)
	}
	return http.Render(c, 200, productPage{Models: models, Count: len(matched), Decimals: decimalsOf(page)})
}

// listCatalogueCollections answers GET /store/:storeid/collection: every
// published collection, by name.
func listCatalogueCollections(c *zip.Ctx) error {
	if storeFor(c) == nil {
		return nil
	}
	var all []*collection.Collection
	if _, err := collection.Query(orgNamespacedDB(c)).GetAll(&all); err != nil {
		return http.Fail(c, 500, "Failed to list collections", err)
	}
	published := make([]*collection.Collection, 0, len(all))
	for _, col := range all {
		if col.Published && !col.Deleted {
			published = append(published, col)
		}
	}
	sort.SliceStable(published, func(i, j int) bool {
		return strings.ToLower(published[i].Name) < strings.ToLower(published[j].Name)
	})
	return http.Render(c, 200, cataloguePage{Models: published, Count: len(published)})
}

// getCatalogueCollection answers GET /store/:storeid/collection/:key (id or
// slug): one published collection, else 404.
func getCatalogueCollection(c *zip.Ctx) error {
	if storeFor(c) == nil {
		return nil
	}
	key := c.Param("key")
	col := publishedCollection(c, key)
	if col == nil {
		err := fmt.Errorf("no published collection %q", key)
		return http.Fail(c, 404, err.Error(), err)
	}
	return http.Render(c, 200, col)
}
