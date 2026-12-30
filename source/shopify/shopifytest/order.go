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
	"strconv"
	"time"

	"hanzo.ai/commerce/source/shopify"
)

// Order is an order of the store, as its webhooks describe it.
type Order struct {
	ID    int
	Cart  string // the commerce cart id in the note attributes, "" for none
	Email string
	Lines []Line
	// Financial is "paid" unless set; Updated is the order's own time.
	Financial string
	Updated   time.Time
	Cancelled time.Time
	Customer  int
	Test      bool
	// What has happened since.
	Shipped       map[int]int // variant -> units
	Trackings     []string
	Returned      map[int]int // variant -> units refunded
	RefundedCents int
}

const shippingCents = 1000

func cents(price string) int {
	f, _ := strconv.ParseFloat(price, 64)
	return int(f*100 + 0.5)
}

func money(c int) string { return fmt.Sprintf("%d.%02d", c/100, c%100) }

// Payload is o as an orders/* webhook body.
func (s *Shop) Payload(o Order) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	items, subtotal := []any{}, 0
	for i, l := range o.Lines {
		title, sku, price := "", "", "0.00"
		if v := s.variant(l.Variant); v != nil {
			title, sku, price = v.Title, v.SKU, v.Price
		}
		subtotal += cents(price) * l.Quantity
		items = append(items, map[string]any{"id": i + 1, "variant_id": l.Variant, "sku": sku, "title": title, "quantity": l.Quantity, "price": price})
	}
	if o.Financial == "" {
		o.Financial = "paid"
	}
	out := map[string]any{
		"id": o.ID, "order_number": o.ID % 100000, "email": o.Email, "currency": s.data.Currency,
		"total_price": money(subtotal + shippingCents), "subtotal_price": money(subtotal), "total_tax": "0.00",
		"total_shipping_price_set": map[string]any{"shop_money": map[string]any{"amount": money(shippingCents)}},
		"financial_status":         o.Financial, "updated_at": o.Updated.Format(time.RFC3339), "line_items": items,
		"shipping_address": map[string]any{"address1": "1 Quay St", "city": "Cork", "country_code": "IE"},
	}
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
			variants = append(variants, map[string]any{"id": v.ID, "title": v.Title, "sku": v.SKU, "price": v.Price,
				"inventory_quantity": v.Stock, "inventory_management": "shopify", "inventory_item_id": v.InventoryItemID})
		}
		images := []any{}
		for _, u := range p.Images {
			images = append(images, map[string]any{"src": u})
		}
		return map[string]any{"id": p.ID, "title": p.Title, "handle": p.Handle, "status": status(p),
			"body_html": p.Description, "updated_at": p.UpdatedAt, "images": images, "variants": variants}
	}
	return nil
}
