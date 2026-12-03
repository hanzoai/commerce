package store

import (
	"fmt"

	"github.com/zap-proto/zip"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/bundle"
	"github.com/hanzoai/commerce/models/mixin"
	"github.com/hanzoai/commerce/models/product"
	"github.com/hanzoai/commerce/models/store"
	"github.com/hanzoai/commerce/models/variant"
	"github.com/hanzoai/commerce/util/json/http"
)

// items makes an empty item of each kind a store can list, bound to db.
var items = map[string]func(db *datastore.Datastore) mixin.Entity{
	"bundle":  func(db *datastore.Datastore) mixin.Entity { return bundle.New(db) },
	"product": func(db *datastore.Datastore) mixin.Entity { return product.New(db) },
	"variant": func(db *datastore.Datastore) mixin.Entity { return variant.New(db) },
}

// getItem answers GET /store/:storeid/<itemType>/:key (id or slug): one item
// as this store lists it, or 404 when the store does not show it.
func getItem(itemType string) zip.Handler {
	newItem, ok := items[itemType]
	if !ok {
		panic("Unable to get listing with item of that type.")
	}

	return func(c *zip.Ctx) error {
		// The org's own namespace, where its stores and items live. The shared
		// system DB holds neither, so reading it 404ed every real store.
		db := orgNamespacedDB(c)
		id := c.Param("storeid")
		key := c.Param("key")

		// Get store
		stor := store.New(db)
		if err := stor.GetById(id); err != nil {
			return http.Fail(c, 404, fmt.Sprintf("Failed to retrieve store '%v': %v", id, err), err)
		}

		// Try to get entity using key
		entity := newItem(db)
		if err := entity.GetById(key); err != nil {
			return http.Fail(c, 404, fmt.Sprintf("Failed to retrieve '%s' using '%s': %v", itemType, key, err), err)
		}

		// The item as this store lists it; one a shopper may not see is not here.
		if !visible(db, stor.Lookup(), entity) {
			err := fmt.Errorf("no %s '%s' in store '%v'", itemType, key, id)
			return http.Fail(c, 404, err.Error(), err)
		}

		return http.Render(c, 200, shopOf(entity))
	}
}

// visible reports whether a shopper sees item, with a store's listings (lk)
// applied: shown, and a variant only with its product (by id or slug, as
// GetById reads it).
func visible(db *datastore.Datastore, lk *store.Lookup, item mixin.Entity) bool {
	if !shown(lk, item) {
		return false
	}
	if v, ok := item.(*variant.Variant); ok {
		parent := product.New(db)
		return parent.GetById(v.ProductId) == nil && shown(lk, parent)
	}
	return true
}
