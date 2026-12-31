// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/cart"
	"hanzo.ai/commerce/models/idempotencykey"
	"hanzo.ai/commerce/models/lineitem"
	"hanzo.ai/commerce/models/mixin"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/types"
)

const orderSourceTime = "source_updated_at"

// OrderTakenAt is when another store took an order, in order metadata.
const OrderTakenAt = "source_created_at"

// Who an order another store took is delivered to, in order metadata.
const (
	orderShipFirst = "ship_first_name"
	orderShipLast  = "ship_last_name"
)

// IngestOrder records an order an external store took. Deliveries repeat and
// arrive out of order, on any server, so what has happened to an order never
// un-happens here: paid stays paid, cancelled stays cancelled, refunds only
// grow, and a payload older than what is applied changes nothing else.
//
// A Shopify order's id is made from the store and its id there, and it is
// written only if unchanged since read: one order per Shopify order.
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
	if shopify && in.ExternalId == "" {
		return nil, false, errors.New("source: an order needs its id")
	}

	hash := HashValue(struct {
		Status   string         `json:"status"`
		Paid     bool           `json:"paid"`
		Total    currency.Cents `json:"total"`
		Refunded currency.Cents `json:"refunded"`
	}{in.Status, in.Paid, in.TotalCents, in.RefundedCents})

	var ord *order.Order
	isNew, written := false, false
	for range mixin.Rounds() {
		ord, isNew = nil, false
		if shopify {
			id := externalOrderID(originSourceId, in.ExternalId)
			held := order.New(orgDB)
			switch err := held.Get(orgDB.NewKey(held.Kind(), id, 0, nil)); {
			case err == nil:
				ord = held
			case errors.Is(err, datastore.ErrNoSuchEntity):
				ord, isNew = order.New(orgDB), true
				if err := ord.SetKey(orgDB.NewKey(ord.Kind(), id, 0, nil)); err != nil {
					return nil, false, err
				}
			default:
				return nil, false, err
			}
		} else {
			cid := in.CanonicalId
			if cid == "" && originSourceId != "" && in.ExternalId != "" {
				cid, _ = ResolveCanonicalID(orgDB, originSourceId, EntityOrder, in.ExternalId)
			}
			if cid != "" {
				held := order.New(orgDB)
				if err := held.GetById(cid); err == nil {
					ord = held
				}
			}
			if ord != nil && originSourceId != "" {
				if echo, _ := CheckEcho(orgDB, orgId, originSourceId, EntityOrder, ord.Id(), in.ExternalId, hash); echo {
					return ord, true, nil
				}
			}
			if ord == nil {
				ord, isNew = order.New(orgDB), true
			}
		}
		if err := applyOrder(orgDB, ord, origin, originSourceId, in, isNew); err != nil {
			return nil, false, err
		}
		if isNew && shopify && in.CartId != "" {
			h, err := claimHandoff(orgDB, originSourceId, in, externalOrderID(originSourceId, in.ExternalId))
			if err != nil {
				return nil, false, err
			}
			if h != nil {
				ord.CartId, ord.UserId = h.CartId, h.Shopper
			}
		}
		if shopify {
			ok, err := ord.Swap()
			if err != nil {
				return nil, false, err
			}
			if !ok {
				continue // another server wrote it first: read it again
			}
		} else if isNew {
			if err := ord.Create(); err != nil {
				return nil, false, err
			}
		} else if err := ord.Put(); err != nil {
			return nil, false, err
		}
		written = true
		break
	}
	if !written {
		return nil, false, errors.New("source: order changed too often to record")
	}
	if shopify && ord.CartId != "" && ord.PaymentStatus != payment.Unpaid {
		if err := finishCart(orgDB, ord.CartId, ord.Id()); err != nil {
			return nil, false, err
		}
	}

	if originSourceId != "" {
		if err := RecordInbound(orgDB, orgId, originSourceId, EntityOrder, ord.Id(), in.ExternalId, hash); err != nil {
			return nil, false, err
		}
		_ = Update(ctx, orgId, originSourceId, func(s *StoreSource) {
			if isNew && !in.Test {
				s.OrdersRead++
			}
			s.LastSyncedAt = time.Now().UTC()
		})
	}

	// Shopify owns its stock on hand and says so itself (inventory_levels). For
	// another store a paid order moves the shared SKU stock, once.
	if !shopify && in.Paid && !in.Test && len(in.Lines) > 0 {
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
				// The order is taken either way; a count that could not move is
				// said, and a sku this store keeps no stock under is not a fault.
				if _, err := e.AdjustSKUInventory(ctx, orgId, originSourceId, ln.SKU, -ln.Quantity); err != nil && !errors.Is(err, ErrUnknownSKU) {
					log.Error("source: order %s: stock of %s not moved: %v", ord.Id(), ln.SKU, err, ctx)
				}
			}
			_ = idempotencykey.Complete(rec, "applied")
		}
	}

	return ord, false, nil
}

// loadOrder reads an order by its stored key. An id another store's order was
// given is a name, not a number: read any other way, a later Put of it would
// write a second record beside the first.
func loadOrder(db *datastore.Datastore, id string) (*order.Order, error) {
	o := order.New(db)
	if o.Get(db.NewKey(o.Kind(), id, 0, nil)) == nil {
		return o, nil
	}
	o = order.New(db)
	return o, o.GetById(id)
}

// externalOrderID is the commerce id of a store's order.
func externalOrderID(sourceID, externalID string) string {
	sum := sha256.Sum256([]byte(sourceID + "\x00" + externalID))
	return "ord_ext_" + hex.EncodeToString(sum[:16])
}

// applyOrder merges what in says into ord.
func applyOrder(db *datastore.Datastore, ord *order.Order, origin *StoreSource, sourceID string, in CanonicalOrder, isNew bool) error {
	stale := false
	if isNew {
		ord.Status = order.Open
	} else if at, ok := ord.Metadata[orderSourceTime].(string); ok && !in.UpdatedAt.IsZero() {
		if seen, err := time.Parse(time.RFC3339Nano, at); err == nil {
			stale = in.UpdatedAt.Before(seen)
		}
	}
	if ord.Metadata == nil {
		ord.Metadata = make(types.Map)
	}
	paid := ord.PaymentStatus == payment.Paid || ord.PaymentStatus == payment.Refunded || in.Paid
	if !stale {
		if err := describeOrder(db, ord, origin, sourceID, in); err != nil {
			return err
		}
	}
	ord.Test = ord.Test || in.Test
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
	// Planning and shipping refuse an order by this date, not by its status.
	if ord.Status == order.Cancelled && ord.CancelledAt.IsZero() {
		if ord.CancelledAt = in.CancelledAt; ord.CancelledAt.IsZero() {
			ord.CancelledAt = time.Now().UTC()
		}
	}
	ord.Refunded = max(ord.Refunded, in.RefundedCents)
	if paid {
		// What was paid is what the store said was paid when it said so. A later
		// edit that raises the total collects nothing.
		if in.Paid && (!stale || ord.Paid == 0) {
			ord.Paid = in.TotalCents
		}
		ord.PaymentStatus = payment.Paid
		if ord.Paid > 0 && ord.Refunded >= ord.Paid {
			ord.PaymentStatus = payment.Refunded
		}
	}
	return nil
}

// claimHandoff gives the hand-off of in's cart to orderID, when the cart was
// handed to this store and no other order has it.
func claimHandoff(db *datastore.Datastore, sourceID string, in CanonicalOrder, orderID string) (*Handoff, error) {
	for range mixin.Rounds() {
		h, err := GetHandoff(db, sourceID, in.CartId)
		if err != nil || h == nil || !slices.ContainsFunc(in.Lines, func(l CanonicalOrderLine) bool {
			return slices.Contains(h.Variants, l.ExternalVariantId)
		}) {
			return nil, err
		}
		switch h.OrderId {
		case orderID:
			return h, nil
		case "":
			h.OrderId = orderID
			if ok, err := h.Swap(); err != nil || ok {
				return h, err
			}
		default:
			return nil, nil
		}
	}
	return nil, errors.New("source: cart hand-off changed too often")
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
	ord.LineTotal = 0
	items := make([]lineitem.LineItem, 0, len(in.Lines))
	if in.ShippingMethod != "" {
		ord.ShippingMethod = in.ShippingMethod
	}
	if in.FirstName != "" || in.LastName != "" {
		ord.Metadata[orderShipFirst], ord.Metadata[orderShipLast] = in.FirstName, in.LastName
	}
	for _, ln := range in.Lines {
		li := lineitem.LineItem{
			VariantSKU:  ln.SKU,
			ProductSKU:  ln.SKU,
			ExternalSKU: ln.SKU,
			ProductName: ln.Name,
			VariantName: ln.VariantName,
			Quantity:    ln.Quantity,
		}
		if vid, ok := ResolveCanonicalID(db, sourceID, EntityVariant, ln.ExternalVariantId); ok {
			li.VariantId = vid
		}
		if pid, ok := ResolveCanonicalID(db, sourceID, EntityProduct, ln.ExternalProductId); ok {
			li.ProductId = pid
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
		ord.Metadata[order.ExternalNumber] = in.Number
	}
	if in.MarketingConsent != "" {
		ord.Metadata["marketing_consent"] = in.MarketingConsent
	}
	if in.ConsentUpdatedAt != "" {
		ord.Metadata["consent_updated_at"] = in.ConsentUpdatedAt
	}
	if !in.CreatedAt.IsZero() {
		ord.Metadata[OrderTakenAt] = in.CreatedAt.UTC().Format(time.RFC3339)
	}
	if !in.UpdatedAt.IsZero() {
		ord.Metadata[orderSourceTime] = in.UpdatedAt.UTC().Format(time.RFC3339Nano)
	}
	return nil
}

// finishCart marks the cart ordered, once: a cart already ordered keeps its
// order.
func finishCart(db *datastore.Datastore, cartID, orderID string) error {
	for range mixin.Rounds() {
		car := cart.New(db)
		if err := car.Get(db.NewKey(car.Kind(), cartID, 0, nil)); err != nil {
			return err
		}
		if car.Status == cart.Ordered {
			return nil
		}
		car.Status, car.OrderId = cart.Ordered, orderID
		if ok, err := car.Swap(); err != nil || ok {
			return err
		}
	}
	return errors.New("source: cart changed too often to finish")
}
