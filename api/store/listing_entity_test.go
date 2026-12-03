// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"testing"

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
	s.UpdateFromListing(v)

	if v.Price != 42000 || v.Currency != currency.EUR {
		t.Fatalf("variant priced %d %s, want the listing's 42000 eur", v.Price, v.Currency)
	}
}
