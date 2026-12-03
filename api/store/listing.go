package store

import (
	"errors"
	"fmt"

	"github.com/zap-proto/zip"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/middleware"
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

	return http.Render(c, 200, visibleListings(c, db, stor))
}

// visibleListings is every listing for the org's admin. Anyone else, such as a
// storefront with the Published key, sees a listing only when a shopper sees
// the item it names.
func visibleListings(c *zip.Ctx, db *datastore.Datastore, stor *store.Store) store.Listings {
	if middleware.IsAdmin(c) {
		return stor.Listings
	}
	out := store.Listings{}
	for k, l := range stor.Listings {
		if listedVisible(db, stor, k, l) {
			out[k] = l
		}
	}
	return out
}

// listedVisible reports whether a shopper sees the item listing l names: the
// variant it names (VariantId); else the product it names (ProductId, else the
// key it is stored under, as a product's id or slug); else a variant by that
// key (its id or SKU). A listing naming none of these, such as a bundle's, is
// the admin's. Each read here is a lookup or two per listing.
func listedVisible(db *datastore.Datastore, stor *store.Store, key string, l store.Listing) bool {
	if l.VariantId != "" {
		v := variant.New(db)
		return v.GetById(l.VariantId) == nil && visible(db, stor, v)
	}
	ref := l.ProductId
	if ref == "" {
		ref = key
	}
	if p := product.New(db); p.GetById(ref) == nil {
		return visible(db, stor, p)
	}
	if l.ProductId != "" {
		return false
	}
	v := variant.New(db)
	return v.GetById(key) == nil && visible(db, stor, v)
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
	listing, ok := stor.Listing(key)

	// A listing whose item a shopper does not see is the admin's to read.
	if ok && !middleware.IsAdmin(c) && !listedVisible(db, stor, key, listing) {
		ok = false
	}

	// Do not override on create, user should explicitly update instead
	if !ok {
		msg := fmt.Sprintf("No listing exists for '%v' in store '%v'", key, id)
		return http.Fail(c, 404, msg, errors.New(msg))
	}

	return http.Render(c, 200, listing)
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
