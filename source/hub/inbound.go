// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package hub

import (
	"context"
	"errors"
	"slices"
	"time"

	"hanzo.ai/commerce/models/mixin"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/models/types/fulfillment"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/types"
)

// Puller reads a store's catalog, for a reconcile.
type Puller interface {
	Pull(ctx context.Context, src *StoreSource, creds SourceCredentials) ([]CanonicalProduct, []CanonicalCollection, error)
}

// pull ingests src's whole catalog, when src is read from and can be.
func (e *Engine) pull(ctx context.Context, src *StoreSource, counts map[string]int) error {
	p, ok := e.driverFor(src.Provider).(Puller)
	if !ok || !CanIngest(src) || src.SealedCredential == "" {
		return nil
	}
	creds, err := OpenCredentials(ctx, src.OrgId, src.SourceId, src.SealedCredential)
	if err != nil || creds.AccessToken == "" {
		return err
	}
	products, collections, err := p.Pull(ctx, src, creds)
	if err != nil {
		return err
	}
	for _, cp := range products {
		if _, _, err := e.IngestProduct(ctx, src.OrgId, src.SourceId, cp); err != nil {
			return err
		}
		counts["pulled_products"]++
	}
	for _, cc := range collections {
		if _, _, err := e.IngestCollection(ctx, src.OrgId, src.SourceId, cc); err != nil {
			return err
		}
		counts["pulled_collections"]++
	}
	return nil
}

func canPublishID(ctx context.Context, orgId, sourceId string) bool {
	s, err := GetSource(ctx, orgId, sourceId)
	return err == nil && CanPublish(s)
}

// SetStockFromSource records the stock a store reports for one of its variants
// and passes it to the org's other stores. A variant never seen is ignored.
func (e *Engine) SetStockFromSource(ctx context.Context, orgId, sourceId, externalVariantId string, qty int) error {
	orgDB, err := OrgDB(ctx, orgId)
	if err != nil {
		return err
	}
	vid, ok := ResolveCanonicalID(orgDB, sourceId, EntityVariant, externalVariantId)
	if !ok {
		return nil
	}
	v := variant.New(orgDB)
	if err := v.GetById(vid); err != nil {
		return err
	}
	qty = max(qty, 0)
	echo, err := CheckEcho(orgDB, orgId, sourceId, EntityInventory, v.SKU, "", HashInventory(v.SKU, qty))
	if err != nil || (echo && v.Inventory == qty) {
		return err
	}
	if _, err := e.SetSKUInventory(ctx, orgId, sourceId, v.SKU, qty); err != nil {
		return err
	}
	return RecordInbound(orgDB, orgId, sourceId, EntityInventory, v.SKU, "", HashInventory(v.SKU, qty))
}

// changeOrder applies change to the order sourceId knows as externalId, again
// from a fresh read while another server writes it. An order not yet known is
// left alone: its own payload carries what happened to it.
func (e *Engine) changeOrder(ctx context.Context, orgId, sourceId, externalId string, change func(*order.Order) bool) error {
	orgDB, err := OrgDB(ctx, orgId)
	if err != nil {
		return err
	}
	cid, ok := ResolveCanonicalID(orgDB, sourceId, EntityOrder, externalId)
	if !ok {
		return nil
	}
	for range mixin.Rounds() {
		o := order.New(orgDB)
		if err := o.Get(orgDB.NewKey(o.Kind(), cid, 0, nil)); err != nil {
			return err
		}
		if o.Metadata == nil {
			o.Metadata = make(types.Map)
		}
		if !change(o) {
			return nil
		}
		if ok, err := o.Swap(); err != nil || ok {
			return err
		}
	}
	return errors.New("source: order changed too often to record")
}

// ApplyRefund records a refund the store made, once per refund id.
func (e *Engine) ApplyRefund(ctx context.Context, orgId, sourceId, orderExternalId, refundId string, amount currency.Cents) error {
	return e.changeOrder(ctx, orgId, sourceId, orderExternalId, func(o *order.Order) bool {
		seen, _ := o.Metadata["refunds"].(map[string]any)
		if seen == nil {
			seen = map[string]any{}
		}
		seen[refundId] = int64(amount)
		var sum currency.Cents
		for _, v := range seen {
			switch n := v.(type) {
			case float64:
				sum += currency.Cents(n)
			case int64:
				sum += currency.Cents(n)
			}
		}
		o.Metadata["refunds"] = seen
		// The sum, never added on top: a refund Hanzo asked for is already counted.
		o.Refunded = max(o.Refunded, sum)
		if o.Total > 0 && o.Refunded >= o.Total {
			o.PaymentStatus = payment.Refunded
		}
		return true
	})
}

// ExternalFulfillment is a shipment the store reports.
type ExternalFulfillment struct {
	OrderExternalId string
	Id              string
	Cancelled       bool
	Carrier         string
	TrackingNumber  string
	TrackingURL     string
	UpdatedAt       time.Time
}

// ApplyFulfillment records a shipment, keyed by its tracking number so one
// Hanzo asked for is not listed twice. A cancelled shipment's tracking is
// removed and stays removed.
func (e *Engine) ApplyFulfillment(ctx context.Context, orgId, sourceId string, in ExternalFulfillment) error {
	return e.changeOrder(ctx, orgId, sourceId, in.OrderExternalId, func(o *order.Order) bool {
		if o.Test {
			return false // a test order ships nothing
		}
		gone, _ := o.Metadata["cancelled_fulfillments"].(map[string]any)
		if gone == nil {
			gone = map[string]any{}
		}
		if in.Cancelled {
			gone[in.Id] = true
			o.Metadata["cancelled_fulfillments"] = gone
		}
		trackings := slices.DeleteFunc(o.Fulfillment.Trackings, func(t fulfillment.Tracking) bool {
			return t.ExternalId == in.Id || (in.TrackingNumber != "" && t.Number == in.TrackingNumber)
		})
		if gone[in.Id] == nil && in.TrackingNumber != "" {
			trackings = append(trackings, fulfillment.Tracking{
				Number: in.TrackingNumber, Carrier: in.Carrier, Url: in.TrackingURL,
				ExternalId: in.Id, CreatedAt: in.UpdatedAt,
			})
			o.Fulfillment.Carrier = in.Carrier
		}
		o.Fulfillment.Trackings = trackings
		o.Fulfillment.Status = fulfillment.Pending
		if len(trackings) > 0 {
			o.Fulfillment.Status = fulfillment.Tracked
		}
		return true
	})
}
