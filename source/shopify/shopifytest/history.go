// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopifytest

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"hanzo.ai/commerce/source/shopify"
)

type bulk struct {
	query string
	polls int
}

func (s *Shop) sorted() []*Order {
	out := slices.Collect(maps.Values(s.orders))
	slices.SortFunc(out, func(a, b *Order) int { return a.ID - b.ID })
	return out
}

func customerNode(c Customer) obj {
	return obj{"id": gid("Customer", c.ID), "firstName": c.FirstName, "lastName": c.LastName,
		"defaultEmailAddress": obj{"emailAddress": c.Email, "marketingState": "SUBSCRIBED"}}
}

func (s *Shop) orderNode(o *Order) obj {
	m := func(c int) obj { return obj{"shopMoney": obj{"amount": money(c)}} }
	financial := strings.ToUpper(o.Financial)
	switch {
	case o.RefundedCents > 0 && o.RefundedCents >= s.total(o):
		financial = "REFUNDED"
	case o.RefundedCents > 0:
		financial = "PARTIALLY_REFUNDED"
	case financial == "":
		financial = "PAID"
	}
	node := obj{"id": gid("Order", o.ID), "number": o.number(), "name": "#" + strconv.Itoa(o.number()), "email": o.Email, "currencyCode": s.data.Currency,
		"test": o.Test, "createdAt": o.Updated.Format(rfc), "updatedAt": o.Updated.Format(rfc), "cancelledAt": nil, "displayFinancialStatus": financial, "displayFulfillmentStatus": "UNFULFILLED",
		"totalPriceSet": m(s.total(o)), "subtotalPriceSet": m(s.total(o) - shippingCents), "totalTaxSet": m(0),
		"totalShippingPriceSet": m(shippingCents), "totalDiscountsSet": m(0), "totalRefundedSet": m(o.RefundedCents),
		"customAttributes": []any{}, "shippingLine": obj{"title": ShippingTitle}, "shippingAddress": obj{"name": o.To.orDefault().FirstName + " " + o.To.orDefault().LastName,
			"firstName": o.To.orDefault().FirstName, "lastName": o.To.orDefault().LastName,
			"address1": o.To.orDefault().Address1, "city": o.To.orDefault().City, "countryCodeV2": o.To.orDefault().CountryCode}}
	if !o.Cancelled.IsZero() {
		node["cancelledAt"] = o.Cancelled.Format(rfc)
	}
	if o.Customer != 0 {
		node["customer"] = obj{"id": gid("Customer", o.Customer)}
	}
	if o.Cart != "" {
		node["customAttributes"] = []any{obj{"key": shopify.CartAttribute, "value": o.Cart}}
	}
	return node
}

func (s *Shop) lineNodes(o *Order) []any {
	out := []any{}
	for _, l := range o.Lines {
		line := obj{"id": gid("LineItem", o.ID*1000+l.Variant), "quantity": l.Quantity, "variant": obj{"id": gid("ProductVariant", l.Variant)}}
		if v, p := s.variant(l.Variant), s.productOf(l.Variant); v != nil && p != nil {
			line["sku"], line["title"], line["variantTitle"] = v.SKU, p.Title, v.Title
			line["product"], line["originalUnitPriceSet"] = obj{"id": gid("Product", p.ID)}, obj{"shopMoney": obj{"amount": v.Price}}
		}
		out = append(out, line)
	}
	return out
}

func (s *Shop) runBulk(query string) obj {
	s.seq++
	id := gid("BulkOperation", s.seq)
	s.bulks[id] = &bulk{query: query, polls: s.BulkPolls}
	return obj{"bulkOperationRunQuery": payload("bulkOperation", obj{"id": id, "status": "CREATED"}, nil)}
}

func (s *Shop) pollBulk(id string, r *http.Request) obj {
	b := s.bulks[id]
	if b == nil {
		return obj{"bulkOperation": nil}
	}
	if b.polls > 0 {
		b.polls--
		return obj{"bulkOperation": obj{"status": "RUNNING", "url": nil}}
	}
	return obj{"bulkOperation": obj{"status": "COMPLETED", "url": "http://" + r.Host + s.At + "/bulk/" + strconv.Itoa(number(id)) + ".jsonl"}}
}

// result is a finished bulk operation's JSONL: each record, then its children.
func (s *Shop) result(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.bulks["gid://shopify/BulkOperation/"+strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/bulk/"), ".jsonl")]
	if b == nil {
		http.NotFound(w, r)
		return
	}
	out := json.NewEncoder(w)
	if strings.Contains(b.query, "customers") && !strings.Contains(b.query, "orders") {
		for _, c := range s.data.Customers {
			_ = out.Encode(customerNode(c))
		}
		return
	}
	for _, o := range s.sorted() {
		node := s.orderNode(o)
		_ = out.Encode(node)
		for _, line := range s.lineNodes(o) {
			line.(obj)["__parentId"] = node["id"]
			_ = out.Encode(line)
		}
	}
}

// Subscriptions are the topics subscribed, in order.
func (s *Shop) Subscriptions() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []string{}
	for k := range s.hooks {
		topic, _, _ := strings.Cut(k, "|")
		out = append(out, topic)
	}
	slices.Sort(out)
	return out
}

// Unsubscribe drops a topic, as Shopify does when an endpoint keeps failing.
func (s *Shop) Unsubscribe(topic string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.DeleteFunc(s.hooks, func(k, _ string) bool { return strings.HasPrefix(k, topic+"|") })
}
