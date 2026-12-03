// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"testing"

	"github.com/hanzoai/commerce/models/lineitem"
	"github.com/hanzoai/commerce/models/order"
	"github.com/hanzoai/commerce/models/product"
	commercestore "github.com/hanzoai/commerce/models/store"
	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/models/variant"
)

// A product's variants are decoded from its stored JSON with no datastore, and
// may carry no id. Asking such a variant for its id allocates a key through a
// nil datastore and panics, so applying a listing to it must read the stored id
// only, and find the listing by its other keys.
func TestListingAppliesToAVariantWithNoID(t *testing.T) {
	price := currency.Cents(42000)
	s := &commercestore.Store{
		Currency: currency.EUR,
		Listings: commercestore.Listings{"VAR-LIP": {Price: &price}},
	}

	v := &variant.Variant{SKU: "VAR-LIP"}
	s.Lookup().Apply(v)

	if v.Price != 42000 || v.Currency != currency.EUR {
		t.Fatalf("variant priced %d %s, want the listing's 42000 eur", v.Price, v.Currency)
	}
}

// An order prices a line by the store's listing for its product, found by the
// product's slug as SetListing stores listings: the price a shopper is charged
// is the price the catalogue shows. It used to look only under the product's
// id, so a slug-keyed listing priced the catalogue and not the order.
func TestOrderPricesBySlugKeyedListing(t *testing.T) {
	price := currency.Cents(45000)
	s := &commercestore.Store{
		Currency: currency.EUR,
		Listings: commercestore.Listings{"lip": {Price: &price}},
	}
	s.Id_ = "store-1"

	p := &product.Product{Slug: "lip", SKU: "SKU-LIP"}
	p.Id_ = "prod-1"
	p.Price = 50000
	o := &order.Order{Items: []lineitem.LineItem{{Product: p}}}
	o.UpdateEntitiesFromStore(s)

	if p.Price != 45000 || p.Currency != currency.EUR {
		t.Fatalf("ordered lip priced %d %s, want the listing's 45000 eur", p.Price, p.Currency)
	}
	if o.StoreId != "store-1" {
		t.Fatalf("order store %q, want store-1", o.StoreId)
	}
}

// A listing's ProductId, Slug, VariantId and SKU name its item; they are not
// customizable. Applying a listing used to copy them onto the item, so a listing
// could rename an item, or move a variant under another product.
func TestAListingNeverRenamesItsItem(t *testing.T) {
	price := currency.Cents(42000)
	s := &commercestore.Store{
		Currency: currency.EUR,
		Listings: commercestore.Listings{"VAR-LIP": {
			ProductId: "other-product", VariantId: "other-variant", Slug: "other", SKU: "OTHER",
			Price: &price,
		}},
	}

	v := &variant.Variant{SKU: "VAR-LIP", ProductId: "lip"}
	s.Lookup().Apply(v)

	if v.SKU != "VAR-LIP" || v.ProductId != "lip" {
		t.Fatalf("variant is %q of %q, want VAR-LIP of lip", v.SKU, v.ProductId)
	}
	if v.Price != 42000 {
		t.Fatalf("variant priced %d, want the listing's 42000", v.Price)
	}
}
