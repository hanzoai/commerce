// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/types"
)

// Webhooks get lost. A comparison reads the orders changed since the last one
// and the stock of every variant, applies what is missing through the same
// handlers, and puts back subscriptions Shopify dropped.

// overlap is re-read each time, so nothing falls between two comparisons.
const overlap = 5 * time.Minute

type orderNode struct {
	ID, Name, Email, CurrencyCode, CreatedAt, UpdatedAt string
	Number                                              int
	CancelledAt                                         *string
	Test                                                bool
	Financial                                           string `json:"displayFinancialStatus"`
	Fulfillment                                         string `json:"displayFulfillmentStatus"`
	Total                                               money  `json:"totalPriceSet"`
	Subtotal                                            money  `json:"subtotalPriceSet"`
	Tax                                                 money  `json:"totalTaxSet"`
	Shipping                                            money  `json:"totalShippingPriceSet"`
	Discounts                                           money  `json:"totalDiscountsSet"`
	Refunded                                            money  `json:"totalRefundedSet"`
	Customer                                            *struct{ ID string }
	Attributes                                          []struct{ Key, Value string } `json:"customAttributes"`
	Address                                             *struct {
		Name, FirstName, LastName, Address1, Address2, City, ProvinceCode, Zip, CountryCodeV2 string
	} `json:"shippingAddress"`
	ShippingLine *struct{ Title string }
}

type lineNode struct {
	ID, SKU, Title, VariantTitle string
	Quantity                     int
	Product                      *struct{ ID string }
	Variant                      *struct{ ID string }
	Price                        money `json:"originalUnitPriceSet"`
}

func (o orderNode) canonical(lines []lineNode) hub.CanonicalOrder {
	cur := o.CurrencyCode
	cents := func(m money) int64 { return int64(ParseMoneyCents(m.ShopMoney.Amount, cur)) }
	fin := strings.ToUpper(o.Financial)
	out := hub.CanonicalOrder{
		ExternalId: stripGID(o.ID), Number: orderNumber(o.Number, o.Name), Email: strings.ToLower(o.Email),
		Currency: cur, CreatedAt: parseTime(o.CreatedAt), UpdatedAt: parseTime(o.UpdatedAt), Status: "open", Test: o.Test,
		Paid:          fin == "PAID" || fin == "PARTIALLY_REFUNDED" || fin == "REFUNDED",
		TotalCents:    centsOf(int(cents(o.Total))),
		SubtotalCents: centsOf(int(cents(o.Subtotal))),
		TaxCents:      centsOf(int(cents(o.Tax))),
		ShippingCents: centsOf(int(cents(o.Shipping))),
		DiscountCents: centsOf(int(cents(o.Discounts))),
		RefundedCents: centsOf(int(cents(o.Refunded))),
	}
	switch {
	case o.CancelledAt != nil || fin == "VOIDED":
		out.Status = "cancelled"
	case strings.EqualFold(o.Fulfillment, "FULFILLED"):
		out.Status = "completed"
	}
	if o.Customer != nil {
		out.CustomerExternal = stripGID(o.Customer.ID)
	}
	for _, a := range o.Attributes {
		if a.Key == CartAttribute {
			out.CartId = a.Value
		}
	}
	if a := o.Address; a != nil {
		out.FirstName, out.LastName = a.FirstName, a.LastName
		out.ShippingAddress = types.Address{Name: a.Name, Line1: a.Address1, Line2: a.Address2, City: a.City, State: a.ProvinceCode, PostalCode: a.Zip, Country: a.CountryCodeV2}
	}
	if o.ShippingLine != nil {
		out.ShippingMethod = o.ShippingLine.Title
	}
	for _, l := range lines {
		line := hub.CanonicalOrderLine{ExternalId: stripGID(l.ID), SKU: l.SKU, Name: l.Title, VariantName: l.VariantTitle, Quantity: l.Quantity,
			UnitPriceCents: ParseMoneyCents(l.Price.ShopMoney.Amount, cur)}
		if l.Product != nil {
			line.ExternalProductId = stripGID(l.Product.ID)
		}
		if l.Variant != nil {
			line.ExternalVariantId = stripGID(l.Variant.ID)
		}
		out.Lines = append(out.Lines, line)
	}
	return out
}

func (r bulkRecord) order() (hub.CanonicalOrder, error) {
	var o orderNode
	if err := json.Unmarshal(r.root, &o); err != nil {
		return hub.CanonicalOrder{}, err
	}
	lines := make([]lineNode, len(r.children))
	for i, c := range r.children {
		if err := json.Unmarshal(c, &lines[i]); err != nil {
			return hub.CanonicalOrder{}, err
		}
	}
	return o.canonical(lines), nil
}

type customerNode struct {
	ID, FirstName, LastName string
	Email                   *struct {
		Address   string `json:"emailAddress"`
		State     string `json:"marketingState"`
		UpdatedAt string `json:"marketingUpdatedAt"`
	} `json:"defaultEmailAddress"`
}

func (c customerNode) canonical() hub.CanonicalCustomer {
	out := hub.CanonicalCustomer{ExternalId: stripGID(c.ID), FirstName: c.FirstName, LastName: c.LastName, MarketingConsent: "unknown"}
	if e := c.Email; e != nil {
		out.Email, out.ConsentUpdatedAt = strings.ToLower(strings.TrimSpace(e.Address)), e.UpdatedAt
		switch strings.ToUpper(e.State) {
		case "SUBSCRIBED":
			out.MarketingConsent = "subscribed"
		case "UNSUBSCRIBED":
			out.MarketingConsent = "unsubscribed"
		}
	}
	return out
}

// Compare repairs what never arrived and returns how much it repaired.
func (d *Driver) Compare(ctx context.Context, e *hub.Engine, src *hub.StoreSource, counts map[string]int) (int, error) {
	creds, err := hub.OpenCredentials(ctx, src.OrgId, src.SourceId, src.SealedCredential)
	if err != nil {
		return 0, err
	}
	if creds, err = d.fresh(ctx, src, creds); err != nil {
		return 0, err
	}
	started := d.now().UTC()
	orders, err := d.compareOrders(ctx, e, src, creds.AccessToken)
	if err != nil {
		return orders, err
	}
	stock, err := d.compareStock(ctx, e, src, creds.AccessToken)
	if err != nil {
		return orders + stock, err
	}
	backfilled, err := d.backfill(ctx, e, src, creds.AccessToken)
	counts["backfilled"] = backfilled
	if backfilled > 0 {
		if err := hub.Update(ctx, src.OrgId, src.SourceId, func(s *hub.StoreSource) { s.Backfilled += backfilled }); err != nil {
			return orders + stock, err
		}
	}
	if err != nil {
		return orders + stock, err
	}
	hooks, err := d.ensureWebhooks(ctx, src, creds.AccessToken)
	if err != nil {
		log.Warn("shopify: subscriptions of %s: %v", src.Shop, err, ctx)
	}
	counts["repaired_orders"], counts["repaired_stock"], counts["repaired_subscriptions"] = orders, stock, hooks
	return orders + stock + hooks, hub.Update(ctx, src.OrgId, src.SourceId, func(s *hub.StoreSource) { s.Cursor = started })
}

// backfillPass is how many products one reconcile reads again; the rest follow
// at the next.
const backfillPass = 100

// backfill reads again the products copied with an older mapping, through the
// handler a webhook uses, and returns how many it brought up to date.
func (d *Driver) backfill(ctx context.Context, e *hub.Engine, src *hub.StoreSource, token string) (int, error) {
	db, err := hub.OrgDB(ctx, src.OrgId)
	if err != nil {
		return 0, err
	}
	stale, err := hub.Stale(db, src.SourceId, Mapping, backfillPass)
	if err != nil || len(stale) == 0 {
		return 0, err
	}
	const q = `query mapped($ids: [ID!]!) { shop { currencyCode } nodes(ids: $ids) { ... on Product { ` + productFields + ` } } }`
	done := 0
	for batch := range slices.Chunk(stale, 5) {
		ids := make([]string, len(batch))
		for i, l := range batch {
			ids[i] = "gid://shopify/Product/" + l.ExternalId
		}
		var res struct {
			Shop  struct{ CurrencyCode string }
			Nodes []*productNode
		}
		// The client waits out a throttle by the cost Shopify reports.
		if err := d.GraphQL(ctx, src, token, q, map[string]any{"ids": ids}, &res); err != nil {
			return done, err
		}
		found := map[string]*productNode{}
		for _, n := range res.Nodes {
			if n != nil && n.ID != "" {
				found[stripGID(n.ID)] = n
			}
		}
		for _, l := range batch {
			n := found[l.ExternalId]
			switch {
			case n == nil: // gone from the store: nothing to read, ever
				err = hub.SetMapped(db, src.SourceId, l.CanonicalId, Mapping)
			case n.Variants.PageInfo.HasNextPage:
				log.Warn("shopify: product %s of %s has more than 100 variants", n.Handle, src.Shop, ctx)
				continue
			default:
				again := n.canonical(res.Shop.CurrencyCode)
				again.Remap = true
				if _, _, err = e.IngestProduct(ctx, src.OrgId, src.SourceId, again); err == nil {
					done++
				}
			}
			if err != nil {
				return done, err
			}
		}
	}
	return done, nil
}

// orderState is what a delivery can change about an order.
func (d *Driver) orderState(ctx context.Context, src *hub.StoreSource, external string) (string, error) {
	db, err := hub.OrgDB(ctx, src.OrgId)
	if err != nil {
		return "", err
	}
	id, ok := hub.ResolveCanonicalID(db, src.SourceId, hub.EntityOrder, external)
	if !ok {
		return "", nil
	}
	o := order.New(db)
	if err := o.Get(db.NewKey(o.Kind(), id, 0, nil)); err != nil {
		return "", err
	}
	return hub.HashValue([]any{o.Status, o.PaymentStatus, o.Refunded}), nil
}

func (d *Driver) compareOrders(ctx context.Context, e *hub.Engine, src *hub.StoreSource, token string) (int, error) {
	const q = `query changed($query: String!, $after: String) {
		orders(first: 10, after: $after, query: $query, sortKey: UPDATED_AT) {
			pageInfo { hasNextPage endCursor }
			nodes { ` + orderFields + ` lineItems(first: 50) { pageInfo { hasNextPage endCursor } nodes { ` + lineFields + ` } } }
		}
	}`
	since := "updated_at:>='" + src.Cursor.Add(-overlap).UTC().Format(time.RFC3339) + "'"
	repaired, after := 0, any(nil)
	for {
		var res struct {
			Orders struct {
				PageInfo pageInfo `json:"pageInfo"`
				Nodes    []struct {
					orderNode
					Lines struct {
						PageInfo pageInfo   `json:"pageInfo"`
						Nodes    []lineNode `json:"nodes"`
					} `json:"lineItems"`
				} `json:"nodes"`
			} `json:"orders"`
		}
		if err := d.GraphQL(ctx, src, token, q, map[string]any{"query": since, "after": after}, &res); err != nil {
			return repaired, err
		}
		for _, n := range res.Orders.Nodes {
			lines, page := slices.Clone(n.Lines.Nodes), n.Lines.PageInfo
			for page.HasNextPage {
				var more struct {
					Order struct {
						Lines struct {
							PageInfo pageInfo   `json:"pageInfo"`
							Nodes    []lineNode `json:"nodes"`
						} `json:"lineItems"`
					} `json:"order"`
				}
				const rest = `query lines($id: ID!, $after: String) { order(id: $id) { lineItems(first: 100, after: $after) { pageInfo { hasNextPage endCursor } nodes { ` + lineFields + ` } } } }`
				if err := d.GraphQL(ctx, src, token, rest, map[string]any{"id": n.ID, "after": page.EndCursor}, &more); err != nil {
					return repaired, err
				}
				lines, page = append(lines, more.Order.Lines.Nodes...), more.Order.Lines.PageInfo
			}
			in := n.canonical(lines)
			before, err := d.orderState(ctx, src, in.ExternalId)
			if err != nil {
				return repaired, err
			}
			if _, _, err := e.IngestOrder(ctx, src.OrgId, src.SourceId, in); err != nil {
				return repaired, err
			}
			now, err := d.orderState(ctx, src, in.ExternalId)
			if err != nil {
				return repaired, err
			}
			if now != before {
				repaired++
			}
		}
		if !res.Orders.PageInfo.HasNextPage {
			return repaired, nil
		}
		after = res.Orders.PageInfo.EndCursor
	}
}

func (d *Driver) compareStock(ctx context.Context, e *hub.Engine, src *hub.StoreSource, token string) (int, error) {
	db, err := hub.OrgDB(ctx, src.OrgId)
	if err != nil {
		return 0, err
	}
	const q = `query stock($after: String) { productVariants(first: 250, after: $after) {
		pageInfo { hasNextPage endCursor } nodes { id inventoryQuantity inventoryItem { tracked } } } }`
	repaired, after := 0, any(nil)
	for {
		var res struct {
			Variants struct {
				PageInfo pageInfo `json:"pageInfo"`
				Nodes    []struct {
					ID       string
					Quantity *int                   `json:"inventoryQuantity"`
					Item     struct{ Tracked bool } `json:"inventoryItem"`
				} `json:"nodes"`
			} `json:"productVariants"`
		}
		if err := d.GraphQL(ctx, src, token, q, map[string]any{"after": after}, &res); err != nil {
			return repaired, err
		}
		for _, n := range res.Variants.Nodes {
			if !n.Item.Tracked || n.Quantity == nil {
				continue
			}
			id, ok := hub.ResolveCanonicalID(db, src.SourceId, hub.EntityVariant, stripGID(n.ID))
			if !ok {
				continue
			}
			v := variant.New(db)
			if v.GetById(id) != nil || v.Inventory == max(*n.Quantity, 0) {
				continue
			}
			if err := e.SetStockFromSource(ctx, src.OrgId, src.SourceId, stripGID(n.ID), *n.Quantity); err != nil {
				return repaired, err
			}
			repaired++
		}
		if !res.Variants.PageInfo.HasNextPage {
			return repaired, nil
		}
		after = res.Variants.PageInfo.EndCursor
	}
}

// ---- subscriptions --------------------------------------------------------

// ensureWebhooks subscribes the store to every topic it does not have at
// src.WebhookURL, and returns how many it created. Shopify removes a
// subscription whose endpoint keeps failing. The privacy topics cannot be
// subscribed here; the app's configuration names them.
func (d *Driver) ensureWebhooks(ctx context.Context, src *hub.StoreSource, token string) (int, error) {
	if src.WebhookURL == "" {
		return 0, nil
	}
	var res struct {
		Subscriptions struct {
			Nodes []struct{ Topic, URI string }
		} `json:"webhookSubscriptions"`
	}
	const q = `query subscriptions { webhookSubscriptions(first: 100) { nodes { topic uri } } }`
	if err := d.GraphQL(ctx, src, token, q, nil, &res); err != nil {
		return 0, err
	}
	have := map[string]bool{}
	for _, s := range res.Subscriptions.Nodes {
		if s.URI == src.WebhookURL {
			have[s.Topic] = true
		}
	}
	const create = `mutation webhookSubscriptionCreate($topic: WebhookSubscriptionTopic!, $webhookSubscription: WebhookSubscriptionInput!) {
		webhookSubscriptionCreate(topic: $topic, webhookSubscription: $webhookSubscription) { webhookSubscription { id } userErrors { field message } } }`
	made := 0
	var first error
	for _, topic := range Topics {
		if have[topic] {
			continue
		}
		var out struct {
			Create struct {
				UserErrors userErrors `json:"userErrors"`
			} `json:"webhookSubscriptionCreate"`
		}
		err := d.GraphQL(ctx, src, token, create, map[string]any{"topic": topic, "webhookSubscription": map[string]any{"uri": src.WebhookURL}}, &out)
		if err == nil {
			err = out.Create.UserErrors.err()
		}
		if err != nil { // a topic whose scope is not granted
			if first == nil {
				first = err
			}
			continue
		}
		made++
	}
	return made, first
}

// orderNumber is the number a shop shows an order by; its name carries the
// shop's prefix and suffix.
func orderNumber(n int, name string) string {
	if n > 0 {
		return strconv.Itoa(n)
	}
	return strings.TrimPrefix(name, "#")
}
