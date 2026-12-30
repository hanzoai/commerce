// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package hub

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/cart"
	"hanzo.ai/commerce/models/idempotencykey"
	"hanzo.ai/commerce/models/lineitem"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/types"
)

const orderSourceTime = "source_updated_at"

// IngestOrder records an order an external store took. Deliveries repeat and
// arrive out of order, so what has happened to an order never un-happens here:
// paid stays paid, cancelled stays cancelled, refunds only grow, and a payload
// older than what is applied changes nothing else.
//
// An order that names a cart handed to the same store's checkout becomes that
// cart's order, once, and belongs to the shopper who started it. The name is
// believed only when the order is first seen, so editing an order in the store
// cannot move it to another cart or shopper.
func (e *Engine) IngestOrder(ctx context.Context, orgId, originSourceId string, in CanonicalOrder) (*order.Order, bool, error) {
	var origin *StoreSource
	if originSourceId != "" {
		var err error
		origin, err = GetSource(ctx, orgId, originSourceId)
		if err != nil {
			return nil, false, err
		}
		if !CanIngest(origin) {
			return nil, true, nil
		}
	}
	shopify := origin != nil && origin.Provider == ProviderShopify
	orgDB, err := OrgDB(ctx, orgId)
	if err != nil {
		return nil, false, err
	}

	e.orderMu.Lock()
	defer e.orderMu.Unlock()

	hash := HashValue(struct {
		Status   string         `json:"status"`
		Paid     bool           `json:"paid"`
		Total    currency.Cents `json:"total"`
		Refunded currency.Cents `json:"refunded"`
	}{in.Status, in.Paid, in.TotalCents, in.RefundedCents})

	cid := in.CanonicalId
	if cid == "" && originSourceId != "" && in.ExternalId != "" {
		cid, _ = ResolveCanonicalID(orgDB, originSourceId, EntityOrder, in.ExternalId)
	}
	var ord *order.Order
	if cid != "" {
		o := order.New(orgDB)
		if err := o.GetById(cid); err == nil {
			ord = o
		}
	}
	// Orders are never written to Shopify, so there is no echo of one.
	if !shopify && originSourceId != "" && ord != nil {
		if echo, _ := CheckEcho(orgDB, orgId, originSourceId, EntityOrder, ord.Id(), in.ExternalId, hash); echo {
			return ord, true, nil
		}
	}

	isNew := ord == nil
	stale := false
	if isNew {
		ord = order.New(orgDB)
		ord.Status = order.Open
	} else {
		// Init again would reset the loaded order's status to the defaults.
		if at, ok := ord.Metadata[orderSourceTime].(string); ok && !in.UpdatedAt.IsZero() {
			if seen, err := time.Parse(time.RFC3339Nano, at); err == nil {
				stale = in.UpdatedAt.Before(seen)
			}
		}
	}
	if ord.Metadata == nil {
		ord.Metadata = make(types.Map)
	}
	paid := ord.PaymentStatus == payment.Paid || ord.PaymentStatus == payment.Refunded || in.Paid
	if !stale {
		if err := describeOrder(orgDB, ord, origin, originSourceId, in); err != nil {
			return nil, false, err
		}
	}
	switch status := strings.ToLower(in.Status); {
	case ord.Status == order.Cancelled:
	case status == "cancelled" || status == "canceled":
		ord.Status = order.Cancelled
	case ord.Status == order.Completed:
	case status == "completed":
		ord.Status = order.Completed
	case status == "on-hold":
		ord.Status = order.OnHold
	default:
		ord.Status = order.Open
	}
	ord.Refunded = max(ord.Refunded, in.RefundedCents)
	if paid {
		ord.Paid = ord.Total
		ord.PaymentStatus = payment.Paid
		if ord.Total > 0 && ord.Refunded >= ord.Total {
			ord.PaymentStatus = payment.Refunded
		}
	}

	var handoff *Handoff
	if isNew && shopify && in.CartId != "" {
		if handoff, err = GetHandoff(orgDB, originSourceId, in.CartId); err != nil {
			return nil, false, err
		}
		if handoff != nil && handoff.OrderId == "" && slices.ContainsFunc(in.Lines, func(l CanonicalOrderLine) bool {
			return slices.Contains(handoff.Variants, l.ExternalVariantId)
		}) {
			ord.CartId, ord.UserId = handoff.CartId, handoff.Shopper
		} else {
			handoff = nil
		}
	}

	if isNew {
		err = ord.Create()
	} else {
		err = ord.Put()
	}
	if err != nil {
		return nil, false, err
	}
	if handoff != nil {
		handoff.OrderId = ord.Id()
		if err := handoff.Put(); err != nil {
			return nil, false, err
		}
	}
	if shopify && ord.CartId != "" && paid {
		if err := finishCart(orgDB, ord.CartId, ord.Id()); err != nil {
			return nil, false, err
		}
	}

	if originSourceId != "" {
		if err := RecordInbound(orgDB, orgId, originSourceId, EntityOrder, ord.Id(), in.ExternalId, hash); err != nil {
			return nil, false, err
		}
		if isNew {
			origin.OrdersRead++
		}
		origin.LastSyncedAt = time.Now().UTC()
		_ = origin.Put()
	}

	// Shopify owns its stock on hand and says so itself (inventory_levels). For
	// another store a paid order moves the shared SKU stock, once.
	if !shopify && in.Paid && len(in.Lines) > 0 {
		guardKey := ord.Id()
		if originSourceId != "" && in.ExternalId != "" {
			guardKey = originSourceId + ":" + in.ExternalId
		}
		rec, replay, gerr := idempotencykey.Begin(orgDB, "source-order-stock", guardKey)
		if gerr == nil && !replay {
			for _, ln := range in.Lines {
				if strings.TrimSpace(ln.SKU) == "" || ln.Quantity <= 0 {
					continue
				}
				_, _ = e.AdjustSKUInventory(ctx, orgId, originSourceId, ln.SKU, -ln.Quantity)
			}
			_ = idempotencykey.Complete(rec, "applied")
		}
	}

	return ord, false, nil
}

// describeOrder writes what the order is: who, what and how much.
func describeOrder(db *datastore.Datastore, ord *order.Order, origin *StoreSource, sourceID string, in CanonicalOrder) error {
	ord.StoreId = sourceID
	if in.Email != "" {
		ord.Email = strings.ToLower(strings.TrimSpace(in.Email))
	}
	if in.Currency == "" && origin != nil {
		in.Currency = origin.Currency
	}
	if in.Currency == "" {
		in.Currency = "USD"
	}
	ord.Currency = currency.Type(strings.ToLower(in.Currency))
	ord.Total = in.TotalCents
	ord.Discount = in.DiscountCents
	ord.Subtotal = in.SubtotalCents
	if ord.Subtotal == 0 {
		ord.Subtotal = in.TotalCents
	}
	ord.Shipping, ord.Tax = in.ShippingCents, in.TaxCents
	ord.CouponCodes = in.CouponCodes
	if in.ShippingAddress.Line1 != "" {
		ord.ShippingAddress = in.ShippingAddress
	}
	if n, err := strconv.Atoi(in.Number); err == nil {
		ord.Number = n
	}
	ord.LineTotal = 0
	items := make([]lineitem.LineItem, 0, len(in.Lines))
	for _, ln := range in.Lines {
		li := lineitem.LineItem{
			VariantSKU:  ln.SKU,
			ProductSKU:  ln.SKU,
			ExternalSKU: ln.SKU,
			ProductName: ln.Name,
			VariantName: ln.Name,
			Quantity:    ln.Quantity,
		}
		if vid, ok := ResolveCanonicalID(db, sourceID, EntityVariant, ln.ExternalVariantId); ok {
			li.VariantId = vid
		}
		li.Currency = ord.Currency
		li.Price = ln.UnitPriceCents
		ord.LineTotal += ln.UnitPriceCents * currency.Cents(ln.Quantity)
		items = append(items, li)
	}
	ord.Items = items
	if in.ExternalId != "" {
		ord.Metadata["external_id"] = in.ExternalId
		if in.CustomerExternal == "" || in.CustomerExternal == "0" {
			ord.Metadata["guest_key"] = "guest:" + in.ExternalId
		}
	}
	if in.Number != "" {
		ord.Metadata["external_number"] = in.Number
	}
	if in.MarketingConsent != "" {
		ord.Metadata["marketing_consent"] = in.MarketingConsent
	}
	if in.ConsentUpdatedAt != "" {
		ord.Metadata["consent_updated_at"] = in.ConsentUpdatedAt
	}
	if !in.UpdatedAt.IsZero() {
		ord.Metadata[orderSourceTime] = in.UpdatedAt.UTC().Format(time.RFC3339Nano)
	}
	return nil
}

// finishCart marks the cart ordered. A cart already ordered keeps its order.
func finishCart(db *datastore.Datastore, cartID, orderID string) error {
	car := cart.New(db)
	if err := car.Get(db.NewKey(car.Kind(), cartID, 0, nil)); err != nil {
		return err
	}
	if car.Status == cart.Ordered {
		return nil
	}
	car.Status, car.OrderId = cart.Ordered, orderID
	return car.Update()
}
