// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopifytest

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

const rfc = time.RFC3339

func mapsKeys(m map[string]string) func(func(string) bool) { return maps.Keys(m) }

// ---- stock ----------------------------------------------------------------

func (s *Shop) locations() []int {
	if len(s.data.Locations) == 0 {
		return []int{1}
	}
	return s.data.Locations
}

func (s *Shop) levels(v *Variant) map[int]int {
	if v.Levels == nil {
		return map[int]int{s.locations()[0]: v.Stock}
	}
	return v.Levels
}

// Level is what a variant has at a location.
func (s *Shop) Level(variant, location int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v := s.variant(variant); v != nil {
		return s.levels(v)[location]
	}
	return 0
}

func (s *Shop) stockAt(id int) obj {
	v := s.variant(id)
	all := []any{}
	for _, l := range s.locations() {
		all = append(all, obj{"id": gid("Location", l)})
	}
	if v == nil {
		return obj{"productVariant": nil, "locations": obj{"nodes": all}}
	}
	levels := []any{}
	held := s.levels(v)
	for _, l := range slices.Sorted(maps.Keys(held)) {
		levels = append(levels, obj{"location": obj{"id": gid("Location", l)}, "quantities": []any{obj{"quantity": held[l]}}})
	}
	return obj{"productVariant": obj{"inventoryQuantity": v.Stock,
		"inventoryItem": obj{"id": gid("InventoryItem", v.InventoryItemID), "inventoryLevels": obj{"nodes": levels}}},
		"locations": obj{"nodes": all[:min(2, len(all))]}}
}

func (s *Shop) setQuantities(q query) (obj, string) {
	var in struct {
		Name, Reason string
		Quantities   []map[string]any `json:"quantities"`
	}
	in = vars[struct {
		Name, Reason string
		Quantities   []map[string]any `json:"quantities"`
	}](q, "input")
	answer := func(errs []any) (obj, string) {
		return obj{"inventorySetQuantities": payload("inventoryAdjustmentGroup", obj{"reason": in.Reason}, errs)}, ""
	}
	for _, line := range in.Quantities {
		from, present := line["changeFromQuantity"]
		if !present {
			return nil, "Variable $input was provided invalid value for changeFromQuantity (Expected value to not be null)"
		}
		item, location := number(line["inventoryItemId"].(string)), number(line["locationId"].(string))
		for i := range s.data.Products {
			for j := range s.data.Products[i].Variants {
				v := &s.data.Products[i].Variants[j]
				if v.InventoryItemID != item {
					continue
				}
				held := maps.Clone(s.levels(v))
				here, stocked := held[location]
				if !stocked {
					return answer(userError("The inventory item is not stocked at the location.", "ITEM_NOT_STOCKED_AT_LOCATION"))
				}
				if n, ok := from.(float64); ok && int(n) != here {
					return answer(userError("The compare quantity does not match the persisted quantity.", "CHANGE_FROM_QUANTITY_STALE"))
				}
				held[location] = int(line["quantity"].(float64))
				v.Stock += held[location] - here
				v.Levels = held
				return answer(nil)
			}
		}
		return answer(userError("The inventory item could not be found.", "INVALID_INVENTORY_ITEM"))
	}
	return answer(nil)
}

// ---- products -------------------------------------------------------------

func (s *Shop) product(id int) *Product {
	for i := range s.data.Products {
		if s.data.Products[i].ID == id {
			return &s.data.Products[i]
		}
	}
	return nil
}

// Products are the store's products as they now are.
func (s *Shop) Products() []Product {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.data.Products)
}

func (s *Shop) productSet(q query) obj {
	in := vars[struct {
		ID, Title, Handle, DescriptionHtml, Status string
		Variants                                   []struct{ SKU, Price string }
	}](q, "input")
	if in.ID != "" {
		// Setting an existing product replaces its options and variants.
		return obj{"productSet": payload("product", nil, userError("The test double refuses productSet on a product that exists."))}
	}
	s.seq++
	p := Product{ID: 900000 + s.seq, Title: in.Title, Handle: in.Handle, Description: in.DescriptionHtml, Status: strings.ToLower(in.Status)}
	made := []any{}
	for _, v := range in.Variants {
		s.seq++
		p.Variants = append(p.Variants, Variant{ID: 900000 + s.seq, SKU: v.SKU, Price: v.Price, InventoryItemID: 800000 + s.seq})
		made = append(made, obj{"id": gid("ProductVariant", 900000+s.seq), "sku": v.SKU})
	}
	s.data.Products = append(s.data.Products, p)
	return obj{"productSet": payload("product", obj{"id": gid("Product", p.ID), "variants": obj{"nodes": made}}, nil)}
}

func (s *Shop) productUpdate(q query) obj {
	in := vars[struct{ ID, Title, DescriptionHtml, Status string }](q, "product")
	p := s.product(number(in.ID))
	if p == nil {
		return obj{"productUpdate": payload("product", nil, userError("Product does not exist"))}
	}
	p.Title, p.Description = in.Title, in.DescriptionHtml
	if in.Status != "" {
		p.Status = strings.ToLower(in.Status)
	}
	return obj{"productUpdate": payload("product", obj{"id": in.ID}, nil)}
}

func (s *Shop) variantsUpdate(q query) obj {
	p := s.product(number(vars[string](q, "productId")))
	changes := vars[[]struct{ ID, Price string }](q, "variants")
	refuse := func(m string) obj {
		return obj{"productVariantsBulkUpdate": payload("productVariants", nil, userError(m))}
	}
	if p == nil {
		return refuse("Product does not exist")
	}
	for _, c := range changes {
		if !slices.ContainsFunc(p.Variants, func(v Variant) bool { return v.ID == number(c.ID) }) {
			return refuse("Product variant does not exist")
		}
	}
	out := []any{}
	for _, c := range changes {
		s.variant(number(c.ID)).Price = c.Price
		out = append(out, obj{"id": c.ID})
	}
	return obj{"productVariantsBulkUpdate": payload("productVariants", out, nil)}
}

// ---- shipping and refunds -------------------------------------------------

// AddOrder gives the store an order it already had, sending nothing.
func (s *Shop) AddOrder(o Order) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.orders[o.ID] = &o
}

// Order is an order as it now is.
func (s *Shop) Order(id int) Order {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o := s.orders[id]; o != nil {
		return *o
	}
	return Order{}
}

func (s *Shop) shipments(id int) obj {
	o := s.orders[id]
	if o == nil {
		return obj{"order": nil}
	}
	lines, open := []any{}, false
	for _, l := range o.Lines {
		left := l.Quantity - o.Shipped[l.Variant]
		open = open || left > 0
		sku := ""
		if v := s.variant(l.Variant); v != nil {
			sku = v.SKU
		}
		lines = append(lines, obj{"id": gid("FulfillmentOrderLineItem", o.ID*1000+l.Variant), "remainingQuantity": left, "lineItem": obj{"sku": sku}})
	}
	status := "CLOSED"
	if open {
		status = "OPEN"
	}
	done := []any{}
	for _, t := range o.Trackings {
		done = append(done, obj{"trackingInfo": []any{obj{"number": t}}})
	}
	return obj{"order": obj{"fulfillments": done, "fulfillmentOrders": nodes([]any{obj{
		"id": gid("FulfillmentOrder", o.ID), "status": status,
		"assignedLocation": obj{"location": obj{"id": gid("Location", s.locations()[0])}}, "lineItems": nodes(lines)}})}}
}

// Shipment is one fulfillment the store was asked to record.
type Shipment struct {
	Company, Number, URL string
	Notify               bool
}

func (s *Shop) fulfill(q query) obj {
	in := vars[struct {
		Groups []struct {
			ID    string `json:"fulfillmentOrderId"`
			Items []struct {
				ID       string
				Quantity int
			} `json:"fulfillmentOrderLineItems"`
		} `json:"lineItemsByFulfillmentOrder"`
		Notify   bool                                  `json:"notifyCustomer"`
		Tracking struct{ Company, Number, URL string } `json:"trackingInfo"`
	}](q, "fulfillment")
	refuse := func(m string) obj { return obj{"fulfillmentCreate": payload("fulfillment", nil, userError(m))} }
	if len(in.Groups) == 0 {
		return refuse("Fulfillment order does not exist.")
	}
	o := s.orders[number(in.Groups[0].ID)]
	if o == nil {
		return refuse("Fulfillment order does not exist.")
	}
	units := map[int]int{}
	for _, item := range in.Groups[0].Items {
		variant := number(item.ID) - o.ID*1000
		i := slices.IndexFunc(o.Lines, func(l Line) bool { return l.Variant == variant })
		if i < 0 || item.Quantity > o.Lines[i].Quantity-o.Shipped[variant] {
			return refuse("Invalid fulfillment order line item quantity requested.")
		}
		units[variant] = item.Quantity
	}
	shipped := maps.Clone(o.Shipped)
	if shipped == nil {
		shipped = map[int]int{}
	}
	for v, n := range units {
		shipped[v] += n
	}
	o.Shipped = shipped
	o.Trackings = append(o.Trackings, in.Tracking.Number)
	s.Shipments = append(s.Shipments, Shipment{in.Tracking.Company, in.Tracking.Number, in.Tracking.URL, in.Notify})
	return obj{"fulfillmentCreate": payload("fulfillment", obj{"id": gid("Fulfillment", s.seq)}, nil)}
}

func (s *Shop) price(variant int) int {
	if v := s.variant(variant); v != nil {
		return cents(v.Price)
	}
	return 0
}

func (s *Shop) total(o *Order) int {
	total := shippingCents
	for _, l := range o.Lines {
		total += s.price(l.Variant) * l.Quantity
	}
	return total
}

func (s *Shop) refundLines(id int) obj {
	o := s.orders[id]
	all := []any{}
	for _, l := range s.locations() {
		all = append(all, obj{"id": gid("Location", l)})
	}
	if o == nil {
		return obj{"order": nil, "locations": obj{"nodes": all}}
	}
	lines := []any{}
	for _, l := range o.Lines {
		sku := ""
		if v := s.variant(l.Variant); v != nil {
			sku = v.SKU
		}
		lines = append(lines, obj{"id": gid("LineItem", o.ID*1000+l.Variant), "sku": sku,
			"refundableQuantity": l.Quantity - o.Returned[l.Variant], "unfulfilledQuantity": max(l.Quantity-o.Shipped[l.Variant], 0)})
	}
	return obj{"order": obj{"lineItems": nodes(lines)}, "locations": obj{"nodes": all[:min(2, len(all))]}}
}

type refundLine struct {
	LineItemID  string `json:"lineItemId"`
	Quantity    int
	RestockType string `json:"restockType"`
	LocationID  string `json:"locationId"`
}

func (s *Shop) refundable(q query) obj {
	o := s.orders[number(q.Variables.ID)]
	if o == nil {
		return obj{"order": nil}
	}
	left := s.total(o) - o.RefundedCents
	amount := left
	if !vars[bool](q, "full") {
		amount = 0
		for _, l := range vars[[]refundLine](q, "lines") {
			amount += s.price(number(l.LineItemID)-o.ID*1000) * l.Quantity
		}
	}
	m := func(c int) obj { return obj{"shopMoney": obj{"amount": money(c)}} }
	return obj{"order": obj{"suggestedRefund": obj{"amountSet": m(amount), "maximumRefundableSet": m(left),
		"suggestedTransactions": []any{obj{"gateway": "test_gateway", "parentTransaction": obj{"id": gid("OrderTransaction", o.ID)}, "maximumRefundableSet": m(left)}}}}}
}

// Refund is one refund the store was asked to make.
type Refund struct {
	Order, Cents int
	Lines        []string // "<variant> x <units> <restock>"
}

func (s *Shop) refund(q query) obj {
	in := vars[struct {
		OrderID      string       `json:"orderId"`
		Lines        []refundLine `json:"refundLineItems"`
		Transactions []struct {
			ParentID, Gateway, Kind, Amount string
		}
	}](q, "input")
	refuse := func(m string) obj { return obj{"refundCreate": payload("refund", nil, userError(m))} }
	o := s.orders[number(in.OrderID)]
	if o == nil {
		return refuse("Order does not exist")
	}
	made := Refund{Order: o.ID}
	for _, t := range in.Transactions {
		if t.ParentID == "" || t.Gateway == "" || t.Kind != "REFUND" {
			return refuse("Transaction requires a parent_id, gateway and kind")
		}
		made.Cents += cents(t.Amount)
	}
	if made.Cents > s.total(o)-o.RefundedCents {
		return refuse("Refund amount cannot exceed the remaining balance")
	}
	returned := maps.Clone(o.Returned)
	if returned == nil {
		returned = map[int]int{}
	}
	for _, l := range in.Lines {
		variant := number(l.LineItemID) - o.ID*1000
		i := slices.IndexFunc(o.Lines, func(x Line) bool { return x.Variant == variant })
		if i < 0 || l.Quantity > o.Lines[i].Quantity-returned[variant] {
			return refuse("Quantity cannot refund more items than were purchased")
		}
		if l.RestockType != "NO_RESTOCK" && l.LocationID == "" {
			return refuse("Location is required to restock")
		}
		returned[variant] += l.Quantity
		made.Lines = append(made.Lines, strconv.Itoa(variant)+" x "+strconv.Itoa(l.Quantity)+" "+l.RestockType)
	}
	o.Returned, o.RefundedCents = returned, o.RefundedCents+made.Cents
	s.Refunds = append(s.Refunds, made)
	return obj{"refundCreate": payload("refund", obj{"id": gid("Refund", s.seq)}, nil)}
}

// ---- discounts ------------------------------------------------------------

func discountNode(d Discount) obj {
	value := obj{"percentage": d.Percentage}
	if d.Amount != "" {
		value = obj{"amount": obj{"amount": d.Amount}}
	}
	status := "ACTIVE"
	if d.Disabled {
		status = "EXPIRED"
	}
	var limit any
	if d.Limit > 0 {
		limit = d.Limit
	}
	return obj{"id": gid("DiscountCodeNode", d.ID), "discount": obj{"__typename": "DiscountCodeBasic", "title": d.Title, "status": status,
		"codes": obj{"nodes": []any{obj{"code": d.Code}}}, "usageLimit": limit, "appliesOncePerCustomer": d.Once, "customerGets": obj{"value": value}}}
}

// Discounts are the store's code discounts.
func (s *Shop) Discounts() []Discount {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.data.Discounts)
}

func (s *Shop) discountCreate(q query) obj {
	in := vars[struct {
		Title, Code, StartsAt string
		Context               struct{ All string }
		UsageLimit            int
		Once                  bool `json:"appliesOncePerCustomer"`
		Gets                  struct {
			Value struct {
				Percentage float64
				Discount   *struct{ Amount string } `json:"discountAmount"`
			}
		} `json:"customerGets"`
	}](q, "basicCodeDiscount")
	refuse := func(m, code string) obj {
		return obj{"discountCodeBasicCreate": payload("codeDiscountNode", nil, userError(m, code))}
	}
	if in.Context.All != "ALL" || in.StartsAt == "" {
		return refuse("Customer selection can't be blank", "BLANK")
	}
	if slices.ContainsFunc(s.data.Discounts, func(d Discount) bool { return strings.EqualFold(d.Code, in.Code) }) {
		return refuse("Code must be unique. Please try a different code.", "TAKEN")
	}
	s.seq++
	d := Discount{ID: 700000 + s.seq, Code: in.Code, Title: in.Title, Percentage: in.Gets.Value.Percentage, Limit: in.UsageLimit, Once: in.Once}
	if in.Gets.Value.Discount != nil {
		d.Amount = in.Gets.Value.Discount.Amount
	}
	s.data.Discounts = append(s.data.Discounts, d)
	return obj{"discountCodeBasicCreate": payload("codeDiscountNode", obj{"id": gid("DiscountCodeNode", d.ID)}, nil)}
}
