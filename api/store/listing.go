package store

import (
	"errors"
	"fmt"

	"github.com/zap-proto/zip"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/middleware"
	"github.com/hanzoai/commerce/models/bundle"
	"github.com/hanzoai/commerce/models/product"
	"github.com/hanzoai/commerce/models/store"
	"github.com/hanzoai/commerce/models/variant"
	"github.com/hanzoai/commerce/util/json"
	"github.com/hanzoai/commerce/util/json/http"
)

// orgNamespacedDB returns a datastore scoped to the authenticated org's namespace.
// All listing handlers MUST use this instead of raw datastore.New(c) to ensure
// tenant isolation.
func orgNamespacedDB(c *zip.Ctx) *datastore.Datastore {
	org := middleware.GetOrganization(c)
	// Red MED-1: datastore.New binds the shared systemDB regardless of the ctx
	// namespace, so the listing sub-routes (create/update/patch/delete/get/list)
	// read/write systemDB while the store itself is created per-org via
	// NewNamespaced (rest.newEntity) — a mismatch that 404s every listing op on a
	// real per-org store. NewNamespaced routes to the caller org's own SQLite,
	// matching where the store lives.
	return datastore.NewNamespaced(org.Namespaced(c.Context()))
}

// Return all listings
func listListing(c *zip.Ctx) error {
	id := c.Param("storeid")
	db := orgNamespacedDB(c)

	stor := store.New(db)
	if err := stor.GetById(id); err != nil {
		return http.Fail(c, 404, fmt.Sprintf("Failed to retrieve store '%v': %v", id, err), err)
	}

	// Every listing for the org's admin; anyone else, such as a storefront with
	// the Published key, sees those that apply to an item a shopper sees.
	if middleware.IsAdmin(c) {
		return http.Render(c, 200, stor.Listings)
	}
	seen, err := shopperListings(db, stor)
	if err != nil {
		return http.Fail(c, 500, "Failed to read the store's items", err)
	}
	out := store.Listings{}
	for k, l := range stor.Listings {
		if seen[k] {
			out[k] = l
		}
	}
	return http.Render(c, 200, out)
}

// shopperListings is the stored key of every listing that applies to an item a
// shopper sees in stor: a shown product, each variant it holds, a variant record
// of a shown product, and a shown bundle. It applies listings as shown does,
// by Store.ListingKey, so a listing is a shopper's exactly when it prices or
// shows what a shopper buys. It reads the org's products, variant records and
// bundles in full, once per call.
func shopperListings(db *datastore.Datastore, stor *store.Store) (map[string]bool, error) {
	seen := map[string]bool{}
	// Keys are read before shown applies a listing, which may rewrite them.
	mark := func(keys []string) {
		if k, ok := stor.ListingKey(keys...); ok {
			seen[k] = true
		}
	}

	var products []*product.Product
	if _, err := product.Query(db).GetAll(&products); err != nil {
		return nil, err
	}
	parents := map[string]bool{}
	for _, p := range products {
		keys := [][]string{store.KeysOf(p)}
		for _, v := range p.Variants {
			if v != nil {
				keys = append(keys, store.KeysOf(v))
			}
		}
		if !shown(stor, p) {
			continue
		}
		parents[p.Id_] = true
		for _, k := range keys {
			mark(k)
		}
	}

	var variants []*variant.Variant
	if _, err := variant.Query(db).GetAll(&variants); err != nil {
		return nil, err
	}
	for _, v := range variants {
		if keys := store.KeysOf(v); parents[v.ProductId] && shown(stor, v) {
			mark(keys)
		}
	}

	var bundles []*bundle.Bundle
	if _, err := bundle.Query(db).GetAll(&bundles); err != nil {
		return nil, err
	}
	for _, b := range bundles {
		if keys := store.KeysOf(b); shown(stor, b) {
			mark(keys)
		}
	}
	return seen, nil
}

// Get single store listing for given product/variant
func getListing(c *zip.Ctx) error {
	db := orgNamespacedDB(c)
	id := c.Param("storeid")
	key := c.Param("key")

	// Get store
	stor := store.New(db)
	if err := stor.GetById(id); err != nil {
		return http.Fail(c, 404, fmt.Sprintf("Failed to retrieve store '%v': %v", id, err), err)
	}

	// The listing stored under key, else one naming key as its slug or SKU.
	stored, ok := stor.ListingKey(key)

	// A listing that applies to no item a shopper sees is the admin's to read.
	if ok && !middleware.IsAdmin(c) {
		seen, err := shopperListings(db, stor)
		if err != nil {
			return http.Fail(c, 500, "Failed to read the store's items", err)
		}
		ok = seen[stored]
	}

	// Do not override on create, user should explicitly update instead
	if !ok {
		msg := fmt.Sprintf("No listing exists for '%v' in store '%v'", key, id)
		return http.Fail(c, 404, msg, errors.New(msg))
	}

	return http.Render(c, 200, stor.Listings[stored])
}

func createListing(c *zip.Ctx) error {
	id := c.Param("storeid")
	key := c.Param("key")
	db := orgNamespacedDB(c)

	stor := store.New(db)
	if err := stor.GetById(id); err != nil {
		msg := fmt.Sprintf("Failed to retrieve store '%v'", id)
		return http.Fail(c, 404, msg, err)
	}

	// Try and grab listing
	listing, ok := stor.Listings[key]

	// Do not override on create, user should explicitly update instead
	if ok {
		msg := fmt.Sprintf("'%v' already exists in store '%v' listing", key, id)
		return http.Fail(c, 400, msg, errors.New(msg))
	}

	// Decode response body for listing
	if err := json.DecodeBytes(c.Body(), &listing); err != nil {
		return http.Fail(c, 400, "Failed decode request body", err)
	}

	// Update include listing in listings
	stor.AddListing(key, listing)

	// Save store
	if err := stor.Put(); err != nil {
		return http.Fail(c, 500, "Failed to save store listings", err)
	} else {
		c.SetHeader("Location", c.Path())
		return http.Render(c, 201, stor.Listings)
	}
}

func updateListing(c *zip.Ctx) error {
	id := c.Param("storeid")
	key := c.Param("key")

	org, ok := middleware.GetOrganizationOK(c)
	if !ok || org == nil {
		return http.Fail(c, 403, "no organization on the request", errors.New("no org"))
	}
	// The one core the plane op also asks, so a listing written through either
	// surface is written the same way — decoded ONTO the existing listing, never
	// replacing it.
	listings, existed, err := SetListing(c.Context(), org, id, key, c.Body())
	if err != nil {
		return http.Fail(c, 500, "Failed to save store listings", err)
	}
	if existed {
		return http.Render(c, 200, listings)
	}
	c.SetHeader("Location", c.Path())
	return http.Render(c, 201, listings)
}

func patchListing(c *zip.Ctx) error {
	id := c.Param("storeid")
	key := c.Param("key")
	db := orgNamespacedDB(c)

	stor := store.New(db)
	if err := stor.GetById(id); err != nil {
		return http.Fail(c, 404, fmt.Sprintf("Failed to retrieve store '%v': %v", id, err), err)
	}

	listing, ok := stor.Listings[key]
	// Can't patch an object that doesn't exist!
	if !ok {
		msg := fmt.Sprintf("No listing exists for '%v' in store '%v'", key, id)
		return http.Fail(c, 404, msg, errors.New(msg))
	}

	// Decode response body to update listings
	if err := json.DecodeBytes(c.Body(), &listing); err != nil {
		return http.Fail(c, 400, "Failed decode request body", err)
	}
	stor.Listings[key] = listing

	// Try to save store
	if err := stor.Put(); err != nil {
		return http.Fail(c, 500, "Failed to save store listings", err)
	} else {
		return http.Render(c, 200, stor.Listings)
	}
}

func deleteListing(c *zip.Ctx) error {
	id := c.Param("storeid")
	key := c.Param("key")
	db := orgNamespacedDB(c)

	stor := store.New(db)
	if err := stor.GetById(id); err != nil {
		return http.Fail(c, 404, fmt.Sprintf("Failed to retrieve store '%v': %v", id, err), err)
	}

	// Check if file even exists
	_, ok := stor.Listings[key]
	if !ok {
		msg := fmt.Sprintf("No listing exists for '%v' in store '%v'", key, id)
		return http.Fail(c, 404, msg, errors.New(msg))
	}

	// Delete key from map
	delete(stor.Listings, key)

	// Try to save store
	if err := stor.Put(); err != nil {
		return http.Fail(c, 500, "Failed to save store listings", err)
	} else {
		c.SetHeader("Content-Type", "application/json")
		return c.Bytes(204, make([]byte, 0))
	}
}
