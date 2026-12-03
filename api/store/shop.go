// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"time"

	"github.com/hanzoai/commerce/models/mixin"
	"github.com/hanzoai/commerce/models/product"
	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/models/variant"
	commercetypes "github.com/hanzoai/commerce/types"
)

// What a shopper sees of an item: the fields a storefront renders, and none of
// its stock counts, reservations, provider refs, costs or metadata. Every read
// a storefront key can make of a product or variant (the catalogue, getItem)
// answers through these, as /store/current answers through shopfront.

type shopVariant struct {
	Id        string                `json:"id,omitempty"`
	ProductId string                `json:"productId,omitempty"`
	SKU       string                `json:"sku"`
	Name      string                `json:"name"`
	Image     commercetypes.Media   `json:"image"`
	Media     []commercetypes.Media `json:"media"`
	Available bool                  `json:"available"`
	Options   []variant.Option      `json:"options"`
	Currency  currency.Type         `json:"currency"`
	Price     currency.Cents        `json:"price"`
	MSRP      currency.Cents        `json:"msrp,omitempty"`
	CreatedAt time.Time             `json:"createdAt"`
	UpdatedAt time.Time             `json:"updatedAt"`
}

type shopProduct struct {
	Id          string                `json:"id"`
	Slug        string                `json:"slug"`
	SKU         string                `json:"sku,omitempty"`
	Name        string                `json:"name"`
	Headline    string                `json:"headline"`
	Description string                `json:"description"`
	Header      commercetypes.Media   `json:"header"`
	Image       commercetypes.Media   `json:"image"`
	Media       []commercetypes.Media `json:"media"`
	Available   bool                  `json:"available"`
	Options     []*product.Option     `json:"options"`
	Variants    []shopVariant         `json:"variants"`
	Currency    currency.Type         `json:"currency"`
	Price       currency.Cents        `json:"price"`
	MSRP        currency.Cents        `json:"msrp,omitempty"`
	CreatedAt   time.Time             `json:"createdAt"`
	UpdatedAt   time.Time             `json:"updatedAt"`
}

// Id_, never Id(): a variant decoded from its product, or a product read by
// GetAll, has no datastore to allocate a key with.
func shopVariantOf(v *variant.Variant) shopVariant {
	return shopVariant{
		Id: v.Id_, ProductId: v.ProductId, SKU: v.SKU, Name: v.Name,
		Image: v.Image, Media: v.Media, Available: v.Available, Options: v.Options,
		Currency: v.Currency, Price: v.Price, MSRP: v.MSRP,
		CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt,
	}
}

func shopProductOf(p *product.Product) shopProduct {
	variants := make([]shopVariant, 0, len(p.Variants))
	for _, v := range p.Variants {
		if v != nil {
			variants = append(variants, shopVariantOf(v))
		}
	}
	return shopProduct{
		Id: p.Id_, Slug: p.Slug, SKU: p.SKU, Name: p.Name,
		Headline: p.Headline, Description: p.Description,
		Header: p.Header, Image: p.Image, Media: p.Media,
		Available: p.Available, Options: p.Options, Variants: variants,
		Currency: p.Currency, Price: p.Price, MSRP: p.MSRP,
		CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
	}
}

// shopOf is item as a shopper sees it. A bundle carries nothing but what a
// shopper sees, so it is served as it is.
func shopOf(item mixin.Entity) any {
	switch it := item.(type) {
	case *product.Product:
		return shopProductOf(it)
	case *variant.Variant:
		return shopVariantOf(it)
	}
	return item
}
