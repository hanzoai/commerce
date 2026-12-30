package store

import (
	"fmt"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/bundle"
	"hanzo.ai/commerce/models/mixin"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/store"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/util/json/http"
)

var types = map[string]func(*datastore.Datastore) mixin.Entity{
	"bundle":  func(db *datastore.Datastore) mixin.Entity { return bundle.New(db) },
	"product": func(db *datastore.Datastore) mixin.Entity { return product.New(db) },
	"variant": func(db *datastore.Datastore) mixin.Entity { return variant.New(db) },
}

// Return product/variant updated against store listing
func getItem(itemType string) zip.Handler {
	newItem, ok := types[itemType]
	if !ok {
		panic("Unable to get listing with item of that type.")
	}

	return func(c *zip.Ctx) error {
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

		// Update product/variant using listing for said item
		stor.UpdateFromListing(entity)

		if publicCaller(c) {
			if !published(db, entity) {
				return http.Fail(c, 404, fmt.Sprintf("Failed to retrieve '%s' using '%s'", itemType, key), nil)
			}
			if p, ok := entity.(*product.Product); ok {
				p.Metadata = publicMetadata(p.Metadata)
			}
		}

		return http.Render(c, 200, entity)
	}
}

// published reports whether a shopper may see the item: a product that is not
// hidden, a variant of such a product, a bundle that is shown and not hidden.
func published(db *datastore.Datastore, item mixin.Entity) bool {
	switch v := item.(type) {
	case *product.Product:
		return !v.Deleted && !v.Hidden
	case *variant.Variant:
		parent := product.New(db)
		return parent.GetById(v.ProductId) == nil && published(db, parent)
	case *bundle.Bundle:
		return !v.Deleted && !v.Hidden && v.Published
	}
	return false
}
