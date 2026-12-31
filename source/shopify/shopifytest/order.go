// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopifytest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"hanzo.ai/commerce/source/shopify"
)

// Order is an order of the store, as its webhooks describe it.
type Order struct {
	ID    int
	Cart  string // the commerce cart id in the note attributes, "" for none
	Email string
	Lines []Line
	// To is who and where it goes; the zero value is a default.
	To Address
	// Financial is "paid" unless set; Updated is the order's own time.
	Financial string
	Updated   time.Time
	Cancelled time.Time
	Customer  int
	Test      bool
	// Number is the one the shop shows; zero takes it from the id.
	Number int
	// What has happened since.
	Shipped       map[int]int // variant -> units
	Trackings     []string
	Returned      map[int]int // variant -> units refunded
	RefundedCents int
}

// Address is a delivery address.
type Address struct {
	FirstName, LastName, Address1, City, Zip, CountryCode string
}

func (a Address) orDefault() Address {
	if a == (Address{}) {
		return Address{"Ada", "Byrne", "1 Quay St", "Cork", "T12 AB34", "IE"}
	}
	return a
}

// firstNumber is the first order number of a new shop, as Shopify gives it.
const firstNumber = 1001

func (o Order) number() int {
	if o.Number != 0 {
		return o.Number
	}
	return o.ID % 100000
}

const shippingCents = 1000

// ShippingTitle is the one shipping method the double offers.
const ShippingTitle = "Test Post Standard"

// productOf is the product a variant belongs to.
func (s *Shop) productOf(variant int) *Product {
	for i := range s.data.Products {
		if slices.ContainsFunc(s.data.Products[i].Variants, func(v Variant) bool { return v.ID == variant }) {
			return &s.data.Products[i]
		}
	}
	return nil
}

func cents(price string) int {
	f, _ := strconv.ParseFloat(price, 64)
	return int(f*100 + 0.5)
}

func money(c int) string { return fmt.Sprintf("%d.%02d", c/100, c%100) }

// Payload is o as an orders/* webhook body, with the fields of Shopify's
// 2026-10 sample that commerce reads (shopify.dev/docs/api/webhooks, orders/*).
func (s *Shop) Payload(o Order) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	items, subtotal := []any{}, 0
	for i, l := range o.Lines {
		line := map[string]any{"id": i + 1, "variant_id": l.Variant, "quantity": l.Quantity, "price": "0.00"}
		if v, p := s.variant(l.Variant), s.productOf(l.Variant); v != nil && p != nil {
			// title is the product's; the variant's is separate.
			line["product_id"], line["title"], line["variant_title"] = p.ID, p.Title, v.Title
			line["name"], line["sku"], line["price"] = p.Title+" - "+v.Title, v.SKU, v.Price
			subtotal += cents(v.Price) * l.Quantity
		}
		items = append(items, line)
	}
	if o.Financial == "" {
		o.Financial = "paid"
	}
	to := o.To.orDefault()
	name := strings.TrimSpace(to.FirstName + " " + to.LastName)
	out := map[string]any{
		"id": o.ID, "admin_graphql_api_id": gid("Order", o.ID), "order_number": o.number(), "number": o.number() - firstNumber + 1, "name": "#" + strconv.Itoa(o.number()),
		"email": o.Email, "contact_email": o.Email, "currency": s.data.Currency, "test": o.Test,
		"total_price": money(subtotal + shippingCents), "subtotal_price": money(subtotal), "total_tax": "0.00", "total_discounts": "0.00",
		"total_shipping_price_set": map[string]any{"shop_money": map[string]any{"amount": money(shippingCents), "currency_code": s.data.Currency}},
		"shipping_lines":           []any{map[string]any{"title": ShippingTitle, "price": money(shippingCents)}},
		"financial_status":         o.Financial, "fulfillment_status": nil, "cancelled_at": nil,
		"created_at": o.Updated.Format(time.RFC3339), "updated_at": o.Updated.Format(time.RFC3339), "line_items": items, "discount_codes": []any{}, "note_attributes": []any{},
		"buyer_accepts_marketing": false, "refunds": []any{},
		"shipping_address": map[string]any{"first_name": to.FirstName, "last_name": to.LastName, "name": name,
			"address1": to.Address1, "address2": nil, "city": to.City, "province": nil, "zip": to.Zip, "country_code": to.CountryCode},
	}
	customer := map[string]any{"email": o.Email, "first_name": to.FirstName, "last_name": to.LastName}
	if o.Customer != 0 {
		customer["id"] = o.Customer
	}
	out["customer"] = customer
	if o.Cart != "" {
		out["note_attributes"] = []any{map[string]any{"name": shopify.CartAttribute, "value": o.Cart}}
	}
	if !o.Cancelled.IsZero() {
		out["cancelled_at"] = o.Cancelled.Format(time.RFC3339)
	}
	return out
}

// Delivery is one webhook. Empty fields are the store's own; a test sets them
// to forge or repeat one.
type Delivery struct {
	Topic   string
	Payload any
	Shop    string
	ID      string
	Secret  string
}

// Deliver signs d and posts it to the webhook address, returning the answer.
func (s *Shop) Deliver(d Delivery) (int, string, error) {
	s.mu.Lock()
	s.seq++
	if d.ID == "" {
		d.ID = "wh-" + strconv.Itoa(s.seq) + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	s.mu.Unlock()
	if d.Shop == "" {
		d.Shop = s.data.Shop
	}
	if d.Secret == "" {
		d.Secret = s.Secret
	}
	body, err := json.Marshal(d.Payload)
	if err != nil {
		return 0, "", err
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, s.Webhook, bytes.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Shopify-Shop-Domain", d.Shop)
	req.Header.Set("X-Shopify-Topic", d.Topic)
	req.Header.Set("X-Shopify-Webhook-Id", d.ID)
	req.Header.Set("X-Shopify-Hmac-Sha256", shopify.ComputeWebhookHMAC(d.Secret, body))
	send := s.Send
	if send == nil {
		send = http.DefaultClient.Do
	}
	resp, err := send(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, string(answer), nil
}

func policy(v Variant) string {
	if v.Oversell {
		return "continue"
	}
	return "deny"
}

// ProductPayload is a products/* webhook body for the product of id.
func (s *Shop) ProductPayload(id int) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.data.Products {
		if p.ID != id {
			continue
		}
		variants := []any{}
		for _, v := range p.Variants {
			out := map[string]any{"id": v.ID, "title": v.Title, "sku": v.SKU, "price": v.Price,
				"inventory_quantity": v.Stock, "inventory_policy": policy(v), "inventory_item_id": v.InventoryItemID,
				"option1": nil, "option2": nil, "option3": nil}
			for i, o := range selected(p, v) {
				out["option"+strconv.Itoa(i+1)] = o.(map[string]any)["value"]
			}
			variants = append(variants, out)
		}
		options := []any{}
		for i, o := range p.options() {
			options = append(options, map[string]any{"name": o.Name, "position": i + 1, "values": o.Values})
		}
		images := []any{}
		for _, u := range p.Images {
			images = append(images, map[string]any{"src": u})
		}
		return map[string]any{"id": p.ID, "title": p.Title, "handle": p.Handle, "status": status(p),
			"body_html": p.Description, "updated_at": p.UpdatedAt, "images": images, "options": options, "variants": variants}
	}
	return nil
}
