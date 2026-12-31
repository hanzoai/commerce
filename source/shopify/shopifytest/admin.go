// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopifytest

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// The Admin GraphQL operations commerce sends, answered as Admin API 2026-10
// answers them, userErrors included. A document it does not know is refused,
// as an unknown or removed field would be.

type obj = map[string]any

func userError(message string, code ...string) []any {
	e := obj{"field": []string{"input"}, "message": message}
	if len(code) > 0 {
		e["code"] = code[0]
	}
	return []any{e}
}

// payload is a mutation's answer: the object, or the errors and a null one.
func payload(name string, value any, errs []any) obj {
	if errs == nil {
		return obj{name: value, "userErrors": []any{}}
	}
	return obj{name: nil, "userErrors": errs}
}

func vars[T any](q query, name string) T {
	var out T
	raw, _ := json.Marshal(q.vars[name])
	_ = json.Unmarshal(raw, &out)
	return out
}

func (s *Shop) admin(w http.ResponseWriter, r *http.Request) {
	q := readQuery(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Throttle > 0 {
		s.Throttle--
		reply(w, obj{"errors": []any{obj{"message": "Throttled", "extensions": obj{"code": "THROTTLED"}}},
			"extensions": obj{"cost": obj{"requestedQueryCost": 300, "throttleStatus": obj{"maximumAvailable": 2000, "currentlyAvailable": 100, "restoreRate": 100}}}})
		return
	}
	if s.data.Token != "" && r.Header.Get("X-Shopify-Access-Token") != s.data.Token {
		http.Error(w, "[API] Invalid API key or access token", http.StatusUnauthorized)
		return
	}
	s.log = append(s.log, q.Query)
	s.seq++
	if s.down {
		http.Error(w, "unavailable", http.StatusInternalServerError)
		return
	}
	mutation := strings.HasPrefix(strings.TrimSpace(q.Query), "mutation ")
	_, rest, _ := strings.Cut(strings.TrimSpace(q.Query), " ")
	name := strings.TrimSpace(rest[:max(strings.IndexAny(rest, "({ "), 0)])

	// These two are refused without an idempotency key, and replayed by it.
	key, _ := q.vars["key"].(string)
	if name == "inventorySetQuantities" || name == "refundCreate" {
		if key == "" || !strings.Contains(q.Query, "@idempotent(key: $key)") {
			reply(w, obj{"errors": []any{obj{"message": "The @idempotent directive is required for this mutation."}}})
			return
		}
		if before, ok := s.keys[key]; ok {
			reply(w, obj{"data": before})
			return
		}
	}
	if name == "webPixel" && s.pixelID == "" {
		reply(w, obj{"data": obj{"webPixel": nil}, "errors": []any{obj{"message": "No web pixel was found for this app.",
			"extensions": obj{"code": "RESOURCE_NOT_FOUND"}}}})
		return
	}
	data, problem := s.answer(q, name, r)
	if problem != "" {
		reply(w, obj{"errors": []any{obj{"message": problem}}})
		return
	}
	if name == s.lose {
		s.lose, s.down = "", s.thenDown
		http.Error(w, "the answer was lost", http.StatusBadGateway)
		return
	}
	if mutation && key != "" {
		s.keys[key] = data
	}
	reply(w, obj{"data": data, "extensions": obj{"cost": obj{"requestedQueryCost": 10, "actualQueryCost": 8,
		"throttleStatus": obj{"maximumAvailable": 2000, "currentlyAvailable": 1990, "restoreRate": 100}}}})
}

func (s *Shop) answer(q query, name string, r *http.Request) (obj, string) {
	switch name {
	case "shopIdentity":
		return obj{"shop": obj{"myshopifyDomain": s.data.Shop, "name": s.data.Name, "currencyCode": s.data.Currency}}, ""
	case "shopDomain":
		return obj{"shop": obj{"primaryDomain": obj{"host": s.data.PrimaryDomain}}}, ""
	case "grantedScopes":
		scopes := []any{}
		for _, sc := range s.data.Scopes {
			scopes = append(scopes, obj{"handle": sc})
		}
		return obj{"currentAppInstallation": obj{"accessScopes": scopes}}, ""
	case "products":
		out := []any{}
		for _, p := range s.data.Products {
			out = append(out, productNode(p))
		}
		return obj{"shop": obj{"currencyCode": s.data.Currency}, "products": nodes(out)}, ""
	case "mapped":
		asked := vars[[]string](q, "ids")
		out := []any{}
		for _, id := range asked {
			var found any
			for _, p := range s.data.Products {
				if gid("Product", p.ID) == id {
					found = productNode(p)
				}
			}
			out = append(out, found)
		}
		return obj{"shop": obj{"currencyCode": s.data.Currency}, "nodes": out}, ""
	case "collections":
		out := []any{}
		for _, c := range s.data.Collections {
			out = append(out, obj{"id": gid("Collection", c.ID)})
		}
		return obj{"collections": nodes(out)}, ""
	case "collection":
		for _, c := range s.data.Collections {
			if c.ID == number(q.Variables.ID) {
				members := []any{}
				for _, id := range c.Products {
					members = append(members, obj{"id": gid("Product", id)})
				}
				return obj{"collection": obj{"title": c.Title, "handle": c.Handle, "products": nodes(members)}}, ""
			}
		}
		return obj{"collection": nil}, ""
	case "customerByEmail":
		term, _ := q.vars["q"].(string)
		out := []any{}
		for _, c := range s.data.Customers {
			if term == `email:"`+c.Email+`"` {
				out = append(out, customerNode(c))
			}
		}
		return obj{"customers": nodes(out)}, ""
	case "customerEmailMarketingConsentUpdate":
		in := vars[struct {
			CustomerID            string `json:"customerId"`
			EmailMarketingConsent struct{ MarketingState string }
		}](q, "input")
		for i := range s.data.Customers {
			if gid("Customer", s.data.Customers[i].ID) == in.CustomerID {
				s.data.Customers[i].Consent = in.EmailMarketingConsent.MarketingState
				return obj{"customerEmailMarketingConsentUpdate": obj{"userErrors": []any{}}}, ""
			}
		}
		return obj{"customerEmailMarketingConsentUpdate": obj{"userErrors": []any{obj{"message": "Customer not found"}}}}, ""
	case "getCustomer":
		for _, c := range s.data.Customers {
			if c.ID == number(q.Variables.ID) {
				return obj{"customer": customerNode(c)}, ""
			}
		}
		return obj{"customer": nil}, ""
	case "webPixelCreate", "webPixelUpdate":
		if name == "webPixelCreate" && s.pixelID != "" {
			return obj{name: payload("webPixel", nil, userError("Web pixel is already taken", "TAKEN"))}, ""
		}
		s.pixel = vars[struct{ Settings string }](q, "webPixel").Settings
		if name == "webPixelCreate" {
			s.pixelID = gid("WebPixel", s.seq)
		}
		return obj{name: payload("webPixel", obj{"id": s.pixelID}, nil)}, ""
	case "webPixel":
		return obj{"webPixel": obj{"id": s.pixelID, "settings": s.pixel}}, ""
	case "webPixelDelete":
		id, _ := q.vars["id"].(string)
		if s.pixelRefuses != "" {
			return obj{name: obj{"deletedWebPixelId": nil, "userErrors": []any{obj{"code": "BASE", "message": s.pixelRefuses}}}}, ""
		}
		if id == "" || id != s.pixelID {
			return obj{name: obj{"deletedWebPixelId": nil, "userErrors": []any{obj{"code": "NOT_FOUND", "field": []string{"id"}, "message": "not found"}}}}, ""
		}
		s.pixel, s.pixelID = "", ""
		return obj{name: obj{"deletedWebPixelId": id, "userErrors": []any{}}}, ""
	case "marketingActivityUpsertExternal", "flowTriggerReceive":
		return obj{}, ""

	// stock
	case "tracking":
		out := []any{}
		for _, p := range s.data.Products {
			for _, v := range p.Variants {
				out = append(out, obj{"id": gid("ProductVariant", v.ID), "inventoryItem": obj{"tracked": !v.Untracked}})
			}
		}
		return obj{"nodes": out}, ""
	case "stock":
		if strings.Contains(q.Query, "productVariants") {
			out := []any{}
			for _, p := range s.data.Products {
				for _, v := range p.Variants {
					out = append(out, obj{"id": gid("ProductVariant", v.ID), "inventoryQuantity": v.Stock, "inventoryItem": obj{"tracked": true}})
				}
			}
			return obj{"productVariants": nodes(out)}, ""
		}
		for _, p := range s.data.Products {
			for _, v := range p.Variants {
				if v.InventoryItemID == number(q.Variables.ID) {
					return obj{"inventoryItem": obj{"variant": obj{"id": gid("ProductVariant", v.ID), "inventoryQuantity": v.Stock}}}, ""
				}
			}
		}
		return obj{"inventoryItem": nil}, ""
	case "stockAt":
		return s.stockAt(number(q.Variables.ID)), ""
	case "inventorySetQuantities":
		return s.setQuantities(q)

	// products
	case "productSet":
		return s.productSet(q), ""
	case "productUpdate":
		return s.productUpdate(q), ""
	case "productVariantsBulkUpdate":
		return s.variantsUpdate(q), ""

	// orders
	case "changed":
		out := []any{}
		since := strings.Trim(strings.TrimPrefix(vars[string](q, "query"), "updated_at:>="), "'")
		for _, o := range s.sorted() {
			if o.Updated.Format(rfc) >= since {
				node := s.orderNode(o)
				node["lineItems"] = nodes(s.lineNodes(o))
				out = append(out, node)
			}
		}
		return obj{"orders": nodes(out)}, ""
	case "shipments":
		return s.shipments(number(q.Variables.ID)), ""
	case "fulfillmentCreate":
		return s.fulfill(q), ""
	case "refundLines":
		return s.refundLines(number(q.Variables.ID)), ""
	case "refundable":
		return s.refundable(q), ""
	case "refundCreate":
		return s.refund(q), ""

	// discounts
	case "discounts":
		out := []any{}
		for _, d := range s.data.Discounts {
			out = append(out, discountNode(d))
		}
		return obj{"discountNodes": nodes(out)}, ""
	case "discount":
		for _, d := range s.data.Discounts {
			if d.ID == number(q.Variables.ID) {
				return obj{"discountNode": discountNode(d)}, ""
			}
		}
		return obj{"discountNode": nil}, ""
	case "discountCodeBasicCreate":
		return s.discountCreate(q), ""
	case "discountCodeDeactivate":
		id := number(vars[string](q, "id"))
		for i := range s.data.Discounts {
			if s.data.Discounts[i].ID == id {
				s.data.Discounts[i].Disabled = true
				return obj{name: payload("codeDiscountNode", obj{"id": gid("DiscountCodeNode", id)}, nil)}, ""
			}
		}
		return obj{name: payload("codeDiscountNode", nil, userError("Code discount does not exist.", "INVALID"))}, ""

	// history and subscriptions
	case "bulkOperationRunQuery":
		return s.runBulk(vars[string](q, "query")), ""
	case "bulk":
		return s.pollBulk(q.Variables.ID, r), ""
	case "subscriptions":
		out := []any{}
		for _, k := range slices.Sorted(mapsKeys(s.hooks)) {
			topic, uri, _ := strings.Cut(k, "|")
			out = append(out, obj{"id": k, "topic": topic, "uri": uri})
		}
		return obj{"webhookSubscriptions": obj{"nodes": out}}, ""
	case "subscriptionIds":
		out := []any{}
		for _, k := range slices.Sorted(mapsKeys(s.hooks)) {
			out = append(out, obj{"id": k})
		}
		return obj{"webhookSubscriptions": obj{"nodes": out}}, ""
	case "webhookSubscriptionDelete":
		id, _ := q.vars["id"].(string)
		delete(s.hooks, id)
		return obj{name: obj{"userErrors": []any{}}}, ""
	case "webhookSubscriptionCreate":
		topic := vars[string](q, "topic")
		uri := vars[struct{ URI string }](q, "webhookSubscription").URI
		if _, ok := s.hooks[topic+"|"+uri]; ok {
			return obj{name: payload("webhookSubscription", nil, userError("Address for this topic has already been taken"))}, ""
		}
		s.hooks[topic+"|"+uri] = uri
		return obj{name: payload("webhookSubscription", obj{"id": gid("WebhookSubscription", s.seq)}, nil)}, ""
	}
	return nil, "Field '" + name + "' doesn't exist (the test double does not answer " + strconv.Quote(name) + ")"
}
