// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"hanzo.ai/commerce/source/hub"
)

// Writes to a store, for Admin API 2026-10. Each changes only what it names.
// An order is never written: Shopify owns orders. A shipment and a refund are
// recorded against one that exists.

// Deliver dispatches one outbound job.
func (d *Driver) Deliver(ctx context.Context, src *hub.StoreSource, creds hub.SourceCredentials, job *hub.OutboundJob) (hub.OutboundResult, error) {
	if creds.AccessToken == "" {
		return hub.OutboundResult{Queued: true}, nil
	}
	creds, err := d.fresh(ctx, src, creds)
	if err != nil {
		return hub.OutboundResult{}, err
	}
	w := writer{d, ctx, src, creds.AccessToken, job}
	switch job.Operation {
	case hub.OpProductUpsert:
		return decoded(job, w.product)
	case hub.OpInventorySet:
		return decoded(job, w.stock)
	case hub.OpCouponUpsert:
		return decoded(job, w.discount)
	case hub.OpFulfillmentCreate:
		return decoded(job, w.fulfil)
	case hub.OpRefundCreate:
		return decoded(job, w.refund)
	case hub.OpCustomerConsent:
		return decoded(job, w.consent)
	case hub.OpCampaignActivity:
		return decoded(job, func(a hub.CanonicalCampaignActivity) (hub.OutboundResult, error) {
			return d.pushCampaign(ctx, src, w.token, a)
		})
	}
	return hub.OutboundResult{}, fmt.Errorf("shopify: no write for %s", job.Operation)
}

func decoded[T any](job *hub.OutboundJob, write func(T) (hub.OutboundResult, error)) (hub.OutboundResult, error) {
	var payload T
	if err := json.Unmarshal([]byte(job.Payload), &payload); err != nil {
		return hub.OutboundResult{}, err
	}
	return write(payload)
}

// consent writes back that a customer withdrew from email. A subscription is
// not written: Shopify asks how they opted in, which Hanzo does not record.
func (w writer) consent(c hub.CanonicalCustomer) (hub.OutboundResult, error) {
	if c.MarketingConsent != "unsubscribed" {
		return hub.OutboundResult{}, nil
	}
	id := c.ExternalId
	if id == "" {
		// The address is a search term inside quotes, so it may hold none.
		if c.Email == "" || strings.ContainsAny(c.Email, `"\`) {
			return hub.OutboundResult{}, nil
		}
		var res struct {
			Customers struct{ Nodes []struct{ ID string } }
		}
		if err := w.do(`query customerByEmail($q: String!) { customers(first: 1, query: $q) { nodes { id } } }`,
			map[string]any{"q": `email:"` + c.Email + `"`}, &res); err != nil {
			return hub.OutboundResult{}, err
		}
		if len(res.Customers.Nodes) == 0 {
			return hub.OutboundResult{}, nil
		}
		id = stripGID(res.Customers.Nodes[0].ID)
	}
	consent := map[string]any{"marketingState": "UNSUBSCRIBED"}
	if at, err := time.Parse(time.RFC3339, c.ConsentUpdatedAt); err == nil && !at.After(w.d.now()) {
		consent["consentUpdatedAt"] = at.UTC().Format(time.RFC3339)
	}
	var res struct {
		CustomerEmailMarketingConsentUpdate struct {
			UserErrors []struct{ Message string }
		}
	}
	err := w.do(`mutation customerEmailMarketingConsentUpdate($input: CustomerEmailMarketingConsentUpdateInput!) {
		customerEmailMarketingConsentUpdate(input: $input) { userErrors { field message } }
	}`, map[string]any{"input": map[string]any{"customerId": "gid://shopify/Customer/" + id, "emailMarketingConsent": consent}}, &res)
	if err != nil {
		return hub.OutboundResult{}, err
	}
	if errs := res.CustomerEmailMarketingConsentUpdate.UserErrors; len(errs) > 0 {
		return hub.OutboundResult{}, errors.New("shopify: " + errs[0].Message)
	}
	return hub.OutboundResult{ExternalId: id}, nil
}

type writer struct {
	d     *Driver
	ctx   context.Context
	src   *hub.StoreSource
	token string
	job   *hub.OutboundJob
}

func (w writer) do(query string, variables map[string]any, out any) error {
	return w.d.GraphQL(w.ctx, w.src, w.token, query, variables, out)
}

type userErrors []struct {
	Message string `json:"message"`
}

func (u userErrors) err() error {
	if len(u) == 0 {
		return nil
	}
	return errors.New("shopify: " + u[0].Message)
}

type money struct {
	ShopMoney struct {
		Amount string `json:"amount"`
	} `json:"shopMoney"`
}

func orderGID(id string) string { return "gid://shopify/Order/" + stripGID(id) }

// ---- stock ----------------------------------------------------------------

const stockAt = `query stockAt($id: ID!) {
	productVariant(id: $id) {
		inventoryQuantity
		inventoryItem { id inventoryLevels(first: 20) { nodes { location { id } quantities(names: ["available"]) { quantity } } } }
	}
	locations(first: 2) { nodes { id } }
}`

const setStock = `mutation inventorySetQuantities($input: InventorySetQuantitiesInput!, $key: String!) {
	inventorySetQuantities(input: $input) @idempotent(key: $key) {
		inventoryAdjustmentGroup { reason }
		userErrors { code field message }
	}
}`

// location is where writes go: the one chosen, else the store's only one.
func (w writer) location(all []struct{ ID string }) (string, error) {
	if chosen := w.src.ExternalLocationId; chosen != "" {
		return "gid://shopify/Location/" + stripGID(chosen), nil
	}
	if len(all) != 1 {
		return "", errors.New("shopify: the store has more than one location; choose one (externalLocationId)")
	}
	return all[0].ID, nil
}

// stock sets what the store can sell of a variant to in.Quantity, by changing
// the chosen location and leaving the others. It fails, changing nothing, when
// the store moved meanwhile.
func (w writer) stock(in hub.CanonicalInventoryUpdate) (hub.OutboundResult, error) {
	var res struct {
		ProductVariant *struct {
			InventoryQuantity int `json:"inventoryQuantity"`
			InventoryItem     struct {
				ID     string `json:"id"`
				Levels struct {
					Nodes []struct {
						Location   struct{ ID string }      `json:"location"`
						Quantities []struct{ Quantity int } `json:"quantities"`
					} `json:"nodes"`
				} `json:"inventoryLevels"`
			} `json:"inventoryItem"`
		} `json:"productVariant"`
		Locations struct{ Nodes []struct{ ID string } } `json:"locations"`
	}
	if in.ExternalVariantId == "" {
		return hub.OutboundResult{}, errors.New("shopify: not a variant of this store")
	}
	if err := w.do(stockAt, map[string]any{"id": variantGID(in.ExternalVariantId)}, &res); err != nil {
		return hub.OutboundResult{}, err
	}
	if res.ProductVariant == nil {
		return hub.OutboundResult{}, errors.New("shopify: the variant is gone")
	}
	at, err := w.location(res.Locations.Nodes)
	if err != nil {
		return hub.OutboundResult{}, err
	}
	for _, level := range res.ProductVariant.InventoryItem.Levels.Nodes {
		if level.Location.ID != at || len(level.Quantities) == 0 {
			continue
		}
		here := level.Quantities[0].Quantity
		want := in.Quantity - (res.ProductVariant.InventoryQuantity - here)
		if want < 0 {
			return hub.OutboundResult{}, fmt.Errorf("shopify: other locations already hold more than %d", in.Quantity)
		}
		var out struct {
			Set struct {
				UserErrors userErrors `json:"userErrors"`
			} `json:"inventorySetQuantities"`
		}
		err := w.do(setStock, map[string]any{"key": w.job.JobId, "input": map[string]any{
			"name": "available", "reason": "correction",
			"quantities": []map[string]any{{"inventoryItemId": res.ProductVariant.InventoryItem.ID, "locationId": at, "quantity": want, "changeFromQuantity": here}},
		}}, &out)
		if err == nil {
			err = out.Set.UserErrors.err()
		}
		return hub.OutboundResult{ExternalId: stripGID(in.ExternalVariantId)}, err
	}
	return hub.OutboundResult{}, errors.New("shopify: the variant is not stocked at that location")
}

// ---- products and prices --------------------------------------------------

// product creates a product the store has never had, or changes the title,
// description and prices of one commerce imported or created. Options and
// variants that exist are never replaced or dropped.
func (w writer) product(cp hub.CanonicalProduct) (hub.OutboundResult, error) {
	cur := cp.Currency
	if cur == "" {
		cur = w.src.Currency
	}
	if cp.ExternalId == "" {
		return w.createProduct(cp, cur)
	}
	id := "gid://shopify/Product/" + stripGID(cp.ExternalId)
	out := hub.OutboundResult{ExternalId: stripGID(cp.ExternalId)}
	if slices.Contains(w.src.Writes, hub.WriteProducts) {
		product := map[string]any{"id": id, "title": cp.Name, "descriptionHtml": cp.Description}
		if cp.Hidden || !cp.Available {
			product["status"] = "DRAFT"
		}
		var res struct {
			Update struct {
				UserErrors userErrors `json:"userErrors"`
			} `json:"productUpdate"`
		}
		const q = `mutation productUpdate($product: ProductUpdateInput!) { productUpdate(product: $product) { product { id } userErrors { field message } } }`
		if err := w.do(q, map[string]any{"product": product}, &res); err != nil {
			return out, err
		}
		if err := res.Update.UserErrors.err(); err != nil {
			return out, err
		}
	}
	if !slices.Contains(w.src.Writes, hub.WritePrices) {
		return out, nil
	}
	prices := []map[string]any{}
	for _, v := range cp.Variants {
		if v.ExternalId != "" {
			prices = append(prices, map[string]any{"id": variantGID(v.ExternalId), "price": FormatMoneyDecimal(v.PriceCents, cur)})
		}
	}
	if len(prices) == 0 {
		return out, nil
	}
	var res struct {
		Update struct {
			UserErrors userErrors `json:"userErrors"`
		} `json:"productVariantsBulkUpdate"`
	}
	const q = `mutation productVariantsBulkUpdate($productId: ID!, $variants: [ProductVariantsBulkInput!]!) {
		productVariantsBulkUpdate(productId: $productId, variants: $variants) { productVariants { id } userErrors { field message } } }`
	if err := w.do(q, map[string]any{"productId": id, "variants": prices}, &res); err != nil {
		return out, err
	}
	return out, res.Update.UserErrors.err()
}

func (w writer) createProduct(cp hub.CanonicalProduct, cur string) (hub.OutboundResult, error) {
	if !slices.Contains(w.src.Writes, hub.WriteProducts) || !slices.Contains(w.src.Writes, hub.WritePrices) {
		return hub.OutboundResult{}, errors.New("shopify: creating a product needs products and prices switched on")
	}
	vars := cp.Variants
	if len(vars) == 0 {
		vars = []hub.CanonicalVariant{{SKU: cp.SKU, Name: "Default Title", PriceCents: cp.PriceCents}}
	}
	values, variants := []map[string]string{}, []map[string]any{}
	for _, v := range vars {
		name := v.Name
		if name == "" || slices.ContainsFunc(values, func(m map[string]string) bool { return m["name"] == name }) {
			name = strings.TrimSpace(name + " " + v.SKU)
		}
		values = append(values, map[string]string{"name": name})
		variants = append(variants, map[string]any{"sku": v.SKU, "price": FormatMoneyDecimal(v.PriceCents, cur),
			"optionValues": []map[string]string{{"optionName": "Title", "name": name}}})
	}
	status := "ACTIVE"
	if cp.Hidden || !cp.Available {
		status = "DRAFT"
	}
	var res struct {
		Set struct {
			Product *struct {
				ID       string
				Variants struct{ Nodes []struct{ ID, SKU string } } `json:"variants"`
			} `json:"product"`
			UserErrors userErrors `json:"userErrors"`
		} `json:"productSet"`
	}
	const q = `mutation productSet($input: ProductSetInput!, $synchronous: Boolean!) {
		productSet(input: $input, synchronous: $synchronous) { product { id variants(first: 100) { nodes { id sku } } } userErrors { field message } } }`
	err := w.do(q, map[string]any{"synchronous": true, "input": map[string]any{
		"title": cp.Name, "handle": cp.Slug, "descriptionHtml": cp.Description, "status": status,
		"productOptions": []map[string]any{{"name": "Title", "values": values}}, "variants": variants,
	}}, &res)
	if err == nil {
		err = res.Set.UserErrors.err()
	}
	if err != nil || res.Set.Product == nil {
		return hub.OutboundResult{}, errors.Join(err, errors.New("shopify: the product was not created"))
	}
	out := hub.OutboundResult{ExternalId: stripGID(res.Set.Product.ID), Variants: map[string]string{}}
	for _, v := range res.Set.Product.Variants.Nodes {
		out.Variants[v.SKU] = stripGID(v.ID)
	}
	return out, nil
}

// ---- discount codes -------------------------------------------------------

// discount creates a code, or disables one. The terms of a code that exists are
// changed in Shopify, not from here.
func (w writer) discount(cc hub.CanonicalCoupon) (hub.OutboundResult, error) {
	if cc.ExternalId != "" {
		if cc.Enabled {
			return hub.OutboundResult{}, errors.New("shopify: change an existing code in Shopify")
		}
		var res struct {
			Off struct {
				UserErrors userErrors `json:"userErrors"`
			} `json:"discountCodeDeactivate"`
		}
		const q = `mutation discountCodeDeactivate($id: ID!) { discountCodeDeactivate(id: $id) { codeDiscountNode { id } userErrors { field code message } } }`
		if err := w.do(q, map[string]any{"id": "gid://shopify/DiscountCodeNode/" + stripGID(cc.ExternalId)}, &res); err != nil {
			return hub.OutboundResult{}, err
		}
		return hub.OutboundResult{ExternalId: cc.ExternalId}, res.Off.UserErrors.err()
	}
	if !cc.Enabled {
		return hub.OutboundResult{}, nil // the store never had it
	}
	var value map[string]any
	switch cc.Type {
	case "flat":
		value = map[string]any{"discountAmount": map[string]any{
			"amount": FormatMoneyDecimal(centsOf(cc.Amount), w.src.Currency), "appliesOnEachItem": false}}
	case "percent", "":
		value = map[string]any{"percentage": float64(cc.Amount) / 100}
	default:
		return hub.OutboundResult{}, fmt.Errorf("shopify: a %s code is made in Shopify", cc.Type)
	}
	code := map[string]any{
		"title": cc.Name, "code": cc.Code, "startsAt": w.d.now().UTC().Format(time.RFC3339),
		"context": map[string]any{"all": "ALL"}, "customerGets": map[string]any{"value": value, "items": map[string]any{"all": true}},
		"appliesOncePerCustomer": cc.Once,
	}
	if cc.Limit > 0 {
		code["usageLimit"] = cc.Limit
	}
	var res struct {
		Create struct {
			Node       *struct{ ID string } `json:"codeDiscountNode"`
			UserErrors userErrors           `json:"userErrors"`
		} `json:"discountCodeBasicCreate"`
	}
	const q = `mutation discountCodeBasicCreate($basicCodeDiscount: DiscountCodeBasicInput!) {
		discountCodeBasicCreate(basicCodeDiscount: $basicCodeDiscount) { codeDiscountNode { id } userErrors { field code message } } }`
	if err := w.do(q, map[string]any{"basicCodeDiscount": code}, &res); err != nil {
		return hub.OutboundResult{}, err
	}
	if err := res.Create.UserErrors.err(); err != nil || res.Create.Node == nil {
		return hub.OutboundResult{}, errors.Join(err, errors.New("shopify: the code was not created"))
	}
	return hub.OutboundResult{ExternalId: stripGID(res.Create.Node.ID)}, nil
}
