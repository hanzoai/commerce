// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"hanzo.ai/commerce/source/hub"
)

// Reads of the store's current state: the catalog for a reconcile, and what a
// webhook only signals.

const productFields = `id title handle descriptionHtml status updatedAt
			options { name values }
			media(first: 10) { nodes { preview { image { url } } } }
			variants(first: 100) {
				pageInfo { hasNextPage }
				nodes { id title selectedOptions { name value } sku barcode price compareAtPrice inventoryQuantity inventoryPolicy inventoryItem { tracked } }
			}`

const productsQuery = `query products($after: String) {
	shop { currencyCode }
	products(first: 5, after: $after) {
		pageInfo { hasNextPage endCursor }
		nodes { ` + productFields + ` }
	}
}`

type pageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

type productNode struct {
	ID, Title, Handle, DescriptionHTML, Status, UpdatedAt string
	Options                                               []struct {
		Name   string
		Values []string
	}
	Media struct {
		Nodes []struct {
			Preview *struct {
				Image *struct{ URL string } `json:"image"`
			} `json:"preview"`
		} `json:"nodes"`
	}
	Variants struct {
		PageInfo pageInfo `json:"pageInfo"`
		Nodes    []struct {
			ID, Title, SKU, Barcode, Price string
			CompareAtPrice                 *string
			InventoryPolicy                string
			SelectedOptions                []struct{ Name, Value string }
			InventoryQuantity              *int
			InventoryItem                  struct{ Tracked bool }
		} `json:"nodes"`
	}
}

func (n productNode) canonical(cur string) hub.CanonicalProduct {
	status := strings.ToLower(n.Status)
	out := hub.CanonicalProduct{
		ExternalId: stripGID(n.ID), Slug: n.Handle, Name: n.Title, Description: n.DescriptionHTML,
		Currency: cur, Available: status == "active", Hidden: status != "active", UpdatedAt: parseTime(n.UpdatedAt),
	}
	for _, m := range n.Media.Nodes {
		if m.Preview != nil && m.Preview.Image != nil {
			out.Images = append(out.Images, m.Preview.Image.URL)
		}
	}
	out.Mapping = Mapping
	out.Options = []hub.CanonicalOption{}
	for _, o := range n.Options {
		out.Options = append(out.Options, hub.CanonicalOption{Name: o.Name, Values: o.Values})
	}
	out.Options = chosen(out.Options)
	for i, v := range n.Variants.Nodes {
		qty := 0
		managed := v.InventoryItem.Tracked && v.InventoryQuantity != nil && v.InventoryPolicy != "CONTINUE"
		if managed {
			qty = *v.InventoryQuantity
			out.ManageStock = true
			out.Inventory += qty
		}
		price := ParseMoneyCents(v.Price, cur)
		cv := hub.CanonicalVariant{
			ExternalId: stripGID(v.ID), SKU: strings.TrimSpace(v.SKU), Name: v.Title, Barcode: v.Barcode,
			PriceCents: price, ManageStock: managed, Inventory: qty, Available: out.Available && (!managed || qty > 0),
		}
		if v.CompareAtPrice != nil {
			cv.MSRPCents = ParseMoneyCents(*v.CompareAtPrice, cur)
		}
		if len(out.Options) > 0 {
			cv.Options = map[string]string{}
			for _, o := range v.SelectedOptions {
				cv.Options[o.Name] = o.Value
			}
		}
		if i == 0 || price < out.PriceCents {
			out.PriceCents = price
		}
		if out.SKU == "" {
			out.SKU = cv.SKU
		}
		out.Variants = append(out.Variants, cv)
	}
	return out
}

// untracked asks Shopify which of cp's variants that look sold out it does not
// count at all, and leaves those for sale. A products/* webhook does not say.
func (d *Driver) untracked(ctx context.Context, src *hub.StoreSource, token string, cp *hub.CanonicalProduct) error {
	ids := []string{}
	for _, v := range cp.Variants {
		if v.ManageStock && v.Inventory <= 0 {
			ids = append(ids, "gid://shopify/ProductVariant/"+v.ExternalId)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	const q = `query tracking($ids: [ID!]!) { nodes(ids: $ids) { ... on ProductVariant { id inventoryItem { tracked } } } }`
	var res struct {
		Nodes []*struct {
			ID            string
			InventoryItem struct{ Tracked bool }
		}
	}
	if err := d.GraphQL(ctx, src, token, q, map[string]any{"ids": ids}, &res); err != nil {
		return err
	}
	free := map[string]bool{}
	for _, n := range res.Nodes {
		if n != nil && !n.InventoryItem.Tracked {
			free[stripGID(n.ID)] = true
		}
	}
	cp.ManageStock = false
	for i := range cp.Variants {
		v := &cp.Variants[i]
		if free[v.ExternalId] {
			v.ManageStock, v.Available = false, cp.Available && !cp.Hidden
		}
		cp.ManageStock = cp.ManageStock || v.ManageStock
	}
	return nil
}

// Pull reads the store's whole catalog: products, variants and collections.
func (d *Driver) Pull(ctx context.Context, src *hub.StoreSource, creds hub.SourceCredentials) ([]hub.CanonicalProduct, []hub.CanonicalCollection, error) {
	creds, err := d.fresh(ctx, src, creds)
	if err != nil {
		return nil, nil, err
	}
	var products []hub.CanonicalProduct
	after := any(nil)
	for {
		var res struct {
			Shop     struct{ CurrencyCode string } `json:"shop"`
			Products struct {
				PageInfo pageInfo      `json:"pageInfo"`
				Nodes    []productNode `json:"nodes"`
			} `json:"products"`
		}
		if err := d.GraphQL(ctx, src, creds.AccessToken, productsQuery, map[string]any{"after": after}, &res); err != nil {
			return nil, nil, err
		}
		if res.Shop.CurrencyCode != "" {
			src.Currency = res.Shop.CurrencyCode
		}
		for _, n := range res.Products.Nodes {
			if n.Variants.PageInfo.HasNextPage {
				return nil, nil, fmt.Errorf("shopify: product %s has more than 100 variants", n.Handle)
			}
			products = append(products, n.canonical(src.Currency))
		}
		if !res.Products.PageInfo.HasNextPage {
			break
		}
		after = res.Products.PageInfo.EndCursor
	}

	var collections []hub.CanonicalCollection
	after = nil
	for {
		var res struct {
			Collections struct {
				PageInfo pageInfo              `json:"pageInfo"`
				Nodes    []struct{ ID string } `json:"nodes"`
			} `json:"collections"`
		}
		const q = `query collections($after: String) { collections(first: 50, after: $after) { pageInfo { hasNextPage endCursor } nodes { id } } }`
		if err := d.GraphQL(ctx, src, creds.AccessToken, q, map[string]any{"after": after}, &res); err != nil {
			return nil, nil, err
		}
		for _, n := range res.Collections.Nodes {
			c, err := d.collection(ctx, src, creds.AccessToken, n.ID)
			if err != nil {
				return nil, nil, err
			}
			collections = append(collections, c)
		}
		if !res.Collections.PageInfo.HasNextPage {
			return products, collections, nil
		}
		after = res.Collections.PageInfo.EndCursor
	}
}

// collection reads one collection with every member.
func (d *Driver) collection(ctx context.Context, src *hub.StoreSource, token, id string) (hub.CanonicalCollection, error) {
	if !strings.HasPrefix(id, "gid://") {
		id = "gid://shopify/Collection/" + id
	}
	const q = `query collection($id: ID!, $after: String) {
		collection(id: $id) {
			id title handle descriptionHtml
			products(first: 100, after: $after) { pageInfo { hasNextPage endCursor } nodes { id } }
		}
	}`
	out := hub.CanonicalCollection{ExternalId: stripGID(id), Published: true, ProductExternalIds: []string{}}
	after := any(nil)
	for {
		var res struct {
			Collection *struct {
				ID, Title, Handle, DescriptionHTML string
				Products                           struct {
					PageInfo pageInfo              `json:"pageInfo"`
					Nodes    []struct{ ID string } `json:"nodes"`
				} `json:"products"`
			} `json:"collection"`
		}
		if err := d.GraphQL(ctx, src, token, q, map[string]any{"id": id, "after": after}, &res); err != nil {
			return out, err
		}
		if res.Collection == nil {
			return out, errors.New("shopify: collection not found")
		}
		out.Slug, out.Name, out.Description = res.Collection.Handle, res.Collection.Title, res.Collection.DescriptionHTML
		for _, n := range res.Collection.Products.Nodes {
			out.ProductExternalIds = append(out.ProductExternalIds, stripGID(n.ID))
		}
		if !res.Collection.Products.PageInfo.HasNextPage {
			return out, nil
		}
		after = res.Collection.Products.PageInfo.EndCursor
	}
}

// stockOfItem reads the variant behind an inventory item and the stock it can
// sell, over every location. A webhook carries one location's count, possibly
// an old one; this is the current total.
func (d *Driver) stockOfItem(ctx context.Context, src *hub.StoreSource, token, itemID string) (string, int, error) {
	const q = `query stock($id: ID!) { inventoryItem(id: $id) { variant { id inventoryQuantity } } }`
	var res struct {
		InventoryItem *struct {
			Variant *struct {
				ID                string
				InventoryQuantity *int
			} `json:"variant"`
		} `json:"inventoryItem"`
	}
	if err := d.GraphQL(ctx, src, token, q, map[string]any{"id": "gid://shopify/InventoryItem/" + stripGID(itemID)}, &res); err != nil {
		return "", 0, err
	}
	if res.InventoryItem == nil || res.InventoryItem.Variant == nil || res.InventoryItem.Variant.InventoryQuantity == nil {
		return "", 0, nil
	}
	return stripGID(res.InventoryItem.Variant.ID), *res.InventoryItem.Variant.InventoryQuantity, nil
}
