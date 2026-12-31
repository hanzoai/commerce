// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package hub

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/coupon"
	"hanzo.ai/commerce/models/inventory"
	"hanzo.ai/commerce/models/inventorylevel"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/types/fulfillment"
	"hanzo.ai/commerce/models/variant"
)

// IngestCoupon upserts a CanonicalCoupon and fans out to connected stores.
func (e *Engine) IngestCoupon(ctx context.Context, orgId, originSourceId string, in CanonicalCoupon) (*coupon.Coupon, bool, error) {
	orgDB, err := OrgDB(ctx, orgId)
	if err != nil {
		return nil, false, err
	}
	code := strings.ToUpper(strings.TrimSpace(in.Code))
	if code == "" {
		return nil, false, errors.New("source: coupon code is required")
	}
	in.Code = code
	if in.Name == "" {
		in.Name = code
	}
	if in.Type == "" {
		in.Type = string(coupon.Percent)
	}
	hash := HashCoupon(in)

	cid := in.CanonicalId
	if cid == "" && originSourceId != "" && in.ExternalId != "" {
		cid, _ = ResolveCanonicalID(orgDB, originSourceId, EntityCoupon, in.ExternalId)
	}
	cpn := findCoupon(orgDB, cid, code)
	if cpn != nil {
		cid = cpn.Id()
	}
	if originSourceId != "" && cid != "" {
		if echo, _ := CheckEcho(orgDB, orgId, originSourceId, EntityCoupon, cid, in.ExternalId, hash); echo {
			return cpn, true, nil
		}
	}
	isNew := false
	if cpn == nil {
		cpn = coupon.New(orgDB)
		isNew = true
	} else {
		cpn.Init(orgDB)
	}
	cpn.Code_ = code
	cpn.Name = in.Name
	cpn.Type = coupon.Type(in.Type)
	cpn.Amount = in.Amount
	cpn.Limit = in.Limit
	cpn.Once = in.Once
	cpn.Enabled = in.Enabled
	if isNew {
		if err := cpn.Create(); err != nil {
			return nil, false, err
		}
	} else {
		if err := cpn.Put(); err != nil {
			return nil, false, err
		}
	}
	in.CanonicalId = cpn.Id()
	if originSourceId != "" {
		_ = RecordInbound(orgDB, orgId, originSourceId, EntityCoupon, cpn.Id(), in.ExternalId, hash)
	}
	if err := e.FanOutCoupon(ctx, orgId, originSourceId, in); err != nil {
		return cpn, false, err
	}
	return cpn, false, nil
}

// FanOutCoupon dispatches coupon.upsert to all publish-enabled sibling stores.
func (e *Engine) FanOutCoupon(ctx context.Context, orgId, originSourceId string, cc CanonicalCoupon) error {
	orgDB, err := OrgDB(ctx, orgId)
	if err != nil {
		return err
	}
	sources, err := ListSources(ctx, orgId)
	if err != nil {
		return err
	}
	hash := HashCoupon(cc)
	for _, dst := range sources {
		if dst.SourceId == originSourceId || !Allows(dst, OpCouponUpsert) {
			continue
		}
		extID := ""
		if l, _ := GetLedger(orgDB, dst.SourceId, EntityCoupon, cc.CanonicalId); l != nil {
			if l.LastSyncedHash == hash {
				continue
			}
			extID = l.ExternalId
		}
		out := cc
		out.ExternalId = extID
		_, _ = RecordOutboundPending(orgDB, orgId, dst.SourceId, EntityCoupon, cc.CanonicalId, extID, hash)
		if err := e.enqueueAndDeliver(ctx, orgDB, dst, OpCouponUpsert, EntityCoupon, cc.CanonicalId, extID, "", out, hash); err != nil {
			e.refused(ctx, dst, err)
		}
	}
	return nil
}

// AdjustSKUInventory atomically adjusts canonical stock for master SKU by delta and
// fans out inventory.set (with echo-suppression hashes) to all connected stores.
func (e *Engine) AdjustSKUInventory(ctx context.Context, orgId, originSourceId, sku string, delta int) (int, error) {
	e.skuMu.Lock()
	defer e.skuMu.Unlock()

	sku = strings.TrimSpace(sku)
	if sku == "" {
		return 0, errors.New("source: sku is required")
	}
	orgDB, err := OrgDB(ctx, orgId)
	if err != nil {
		return 0, err
	}

	newQty, touchedProducts, failed := e.applySKUDelta(orgDB, sku, delta, false, 0)
	if failed != nil {
		return newQty, failed
	}
	if err := e.fanOutSKU(ctx, orgDB, orgId, originSourceId, sku, newQty, touchedProducts); err != nil {
		return newQty, err
	}
	return newQty, nil
}

// SetSKUInventory sets canonical stock for master SKU to an exact quantity and fans out.
func (e *Engine) SetSKUInventory(ctx context.Context, orgId, originSourceId, sku string, qty int) (int, error) {
	e.skuMu.Lock()
	defer e.skuMu.Unlock()

	sku = strings.TrimSpace(sku)
	if sku == "" {
		return 0, errors.New("source: sku is required")
	}
	orgDB, err := OrgDB(ctx, orgId)
	if err != nil {
		return 0, err
	}
	if qty < 0 {
		qty = 0
	}
	newQty, touchedProducts, failed := e.applySKUDelta(orgDB, sku, 0, true, qty)
	if failed != nil {
		return newQty, failed
	}
	if err := e.fanOutSKU(ctx, orgDB, orgId, originSourceId, sku, newQty, touchedProducts); err != nil {
		return newQty, err
	}
	return newQty, nil
}

func (e *Engine) applySKUDelta(orgDB *datastore.Datastore, sku string, delta int, absolute bool, absQty int) (int, []*product.Product, error) {
	newQty := absQty
	foundQty := false

	items := make([]*inventory.InventoryItem, 0)
	// A count that could not be read or written is reported: a report that
	// changed nothing must not look like one that did.
	var failed []error
	if _, err := orgDB.Query("inventoryitem").Filter("SKU=", sku).GetAll(&items); err != nil {
		failed = append(failed, err)
	}
	for _, it := range items {
		it.Init(orgDB)
		levels := make([]*inventorylevel.InventoryLevel, 0)
		if _, err := orgDB.Query("inventorylevel").Filter("InventoryItemId=", it.Id()).GetAll(&levels); err != nil {
			failed = append(failed, err)
		}
		for _, lv := range levels {
			lv.Init(orgDB)
			_ = lv.SetKey(lv.Id_)
			if absolute {
				lv.StockedQuantity = absQty
			} else {
				lv.StockedQuantity += delta
				if lv.StockedQuantity < 0 {
					lv.StockedQuantity = 0
				}
			}
			if !foundQty {
				newQty = lv.StockedQuantity
				foundQty = true
			}
			if err := lv.Put(); err != nil {
				failed = append(failed, err)
			}
		}
	}

	vars := make([]*variant.Variant, 0)
	if _, err := orgDB.Query("variant").Filter("SKU=", sku).GetAll(&vars); err != nil {
		failed = append(failed, err)
	}
	for _, v := range vars {
		v.Init(orgDB)
		if err := v.SetKey(v.Id_); err != nil {
			failed = append(failed, fmt.Errorf("variant %s: %w", v.Id_, err))
			continue
		}
		if absolute {
			v.Inventory = absQty
		} else if foundQty {
			v.Inventory = newQty
		} else {
			v.Inventory += delta
			if v.Inventory < 0 {
				v.Inventory = 0
			}
			newQty = v.Inventory
			foundQty = true
		}
		if err := v.Put(); err != nil {
			failed = append(failed, fmt.Errorf("variant %s: %w", v.Id_, err))
		}
	}

	prods := make([]*product.Product, 0)
	if _, err := orgDB.Query("product").GetAll(&prods); err != nil {
		failed = append(failed, err)
	}
	touched := make([]*product.Product, 0)
	for _, p := range prods {
		if p == nil {
			continue
		}
		changed := false
		if p.SKU == sku && len(p.Variants) == 0 {
			if absolute {
				p.Inventory = absQty
			} else if foundQty {
				p.Inventory = newQty
			} else {
				p.Inventory += delta
				if p.Inventory < 0 {
					p.Inventory = 0
				}
				newQty = p.Inventory
				foundQty = true
			}
			changed = true
		}
		for _, pv := range p.Variants {
			if pv != nil && pv.SKU == sku {
				if absolute {
					pv.Inventory = absQty
				} else if foundQty {
					pv.Inventory = newQty
				} else {
					pv.Inventory += delta
					if pv.Inventory < 0 {
						pv.Inventory = 0
					}
					newQty = pv.Inventory
					foundQty = true
				}
				changed = true
			}
		}
		if changed {
			bound := product.New(orgDB)
			if err := bound.GetById(p.Id_); err == nil {
				sumInv := 0
				for i := range bound.Variants {
					if bound.Variants[i] != nil {
						if bound.Variants[i].SKU == sku {
							bound.Variants[i].Inventory = newQty
							bound.Variants[i].Available = newQty > 0
						}
						sumInv += bound.Variants[i].Inventory
					}
				}
				if len(bound.Variants) > 0 {
					bound.Inventory = sumInv
				} else {
					bound.Inventory = newQty
				}
				if err := bound.Put(); err != nil {
					failed = append(failed, fmt.Errorf("product %s: %w", p.Id_, err))
				}
				touched = append(touched, bound)
			}
		}
	}
	if !foundQty && !absolute {
		if delta > 0 {
			newQty = delta
		} else {
			newQty = 0
		}
	}
	return newQty, touched, errors.Join(failed...)
}

func (e *Engine) fanOutSKU(ctx context.Context, orgDB *datastore.Datastore, orgId, originSourceId, sku string, qty int, touched []*product.Product) error {
	sources, err := ListSources(ctx, orgId)
	if err != nil {
		return err
	}
	invHash := HashInventory(sku, qty)
	for _, dst := range sources {
		if dst.SourceId == originSourceId || !Allows(dst, OpInventorySet) {
			continue
		}
		if l, _ := GetLedger(orgDB, dst.SourceId, EntityInventory, sku); l != nil && l.LastSyncedHash == invHash {
			continue
		}
		extVarID := variantFor(orgDB, dst, sku)
		// A Shopify variant Hanzo neither imported nor created is never written.
		if extVarID == "" && dst.Provider == ProviderShopify {
			continue
		}
		_, _ = RecordOutboundPending(orgDB, orgId, dst.SourceId, EntityInventory, sku, extVarID, invHash)
		for _, tp := range touched {
			pHash := HashProduct(CanonicalFromProduct(tp, true, nil))
			extProdID := ""
			if pl, _ := GetLedger(orgDB, dst.SourceId, EntityProduct, tp.Id()); pl != nil {
				extProdID = pl.ExternalId
			}
			_, _ = RecordOutboundPending(orgDB, orgId, dst.SourceId, EntityProduct, tp.Id(), extProdID, pHash)
		}
		upd := CanonicalInventoryUpdate{
			SKU:                sku,
			Quantity:           qty,
			StockLocationId:    dst.StockLocationId,
			ExternalLocationId: dst.ExternalLocationId,
			ExternalVariantId:  extVarID,
		}
		if err := e.enqueueAndDeliver(ctx, orgDB, dst, OpInventorySet, EntityInventory, sku, extVarID, sku, upd, invHash); err != nil {
			e.refused(ctx, dst, err)
		}
	}
	return nil
}

// refused keeps on the store why it did not take a write.
func (e *Engine) refused(ctx context.Context, dst *StoreSource, err error) {
	log.Warn("source %s/%s did not take a write: %v", dst.OrgId, dst.SourceId, err, ctx)
	_ = Update(ctx, dst.OrgId, dst.SourceId, func(s *StoreSource) { s.LastError = Reason(err) })
}

// variantFor is how dst knows the variant of sku, "" when it does not.
func variantFor(db *datastore.Datastore, dst *StoreSource, sku string) string {
	vars := make([]*variant.Variant, 0)
	_, _ = db.Query("variant").Filter("SKU=", sku).GetAll(&vars)
	for _, v := range vars {
		if ext, ok := VariantExternalID(db, dst.SourceId, v.Id_); ok {
			return ext
		}
	}
	if dst.Provider != ProviderShopify {
		if l, _ := GetLedger(db, dst.SourceId, EntityInventory, sku); l != nil {
			return l.ExternalId
		}
	}
	return ""
}

// PublishFulfillment records tracking on the canonical Order and pushes fulfillment.create
// to the store(s) holding the external order.
func (e *Engine) PublishFulfillment(ctx context.Context, orgId, originSourceId string, in CanonicalFulfillment) error {
	orgDB, err := OrgDB(ctx, orgId)
	if err != nil {
		return err
	}
	if in.OrderCanonicalId != "" {
		ord := order.New(orgDB)
		if err := ord.GetById(in.OrderCanonicalId); err == nil && !takenOnShopify(ctx, orgId, ord) {
			ord.Fulfillment.Status = fulfillment.Tracked
			ord.Fulfillment.Carrier = in.Carrier
			ord.Fulfillment.Trackings = append(ord.Fulfillment.Trackings, fulfillment.Tracking{
				Number:    in.TrackingNumber,
				Carrier:   in.Carrier,
				Url:       in.TrackingURL,
				CreatedAt: time.Now().UTC(),
			})
			_ = ord.Put()
		}
	}
	sources, err := ListSources(ctx, orgId)
	if err != nil {
		return err
	}
	hash := HashValue(in)
	var refused error
	for _, dst := range sources {
		if dst.SourceId == originSourceId || !Allows(dst, OpFulfillmentCreate) {
			continue
		}
		extOrderID := in.OrderExternalId
		if extOrderID == "" && in.OrderCanonicalId != "" {
			if l, _ := GetLedger(orgDB, dst.SourceId, EntityOrder, in.OrderCanonicalId); l != nil {
				extOrderID = l.ExternalId
			}
		}
		if extOrderID == "" {
			continue
		}
		out := in
		out.OrderExternalId = extOrderID
		refused = errors.Join(refused, e.enqueueAndDeliver(ctx, orgDB, dst, OpFulfillmentCreate, EntityFulfillment, in.OrderCanonicalId, extOrderID, "", out, hash))
	}
	return refused
}

// takenOnShopify reports whether a Shopify store took ord: what happens to it
// is what that store says, not what was asked of it.
func takenOnShopify(ctx context.Context, orgId string, ord *order.Order) bool {
	s, err := GetSource(ctx, orgId, ord.StoreId)
	return err == nil && s.Provider == ProviderShopify
}

// PublishRefund records a refund and pushes refund.create to the target store(s).
func (e *Engine) PublishRefund(ctx context.Context, orgId, originSourceId string, in CanonicalRefund) error {
	orgDB, err := OrgDB(ctx, orgId)
	if err != nil {
		return err
	}
	if in.OrderCanonicalId != "" {
		ord := order.New(orgDB)
		if err := ord.GetById(in.OrderCanonicalId); err == nil && !takenOnShopify(ctx, orgId, ord) {
			ord.Refunded += in.AmountCents
			_ = ord.Put()
		}
	}
	sources, err := ListSources(ctx, orgId)
	if err != nil {
		return err
	}
	hash := HashValue(in)
	var refused error
	for _, dst := range sources {
		if dst.SourceId == originSourceId || !Allows(dst, OpRefundCreate) {
			continue
		}
		extOrderID := in.OrderExternalId
		if extOrderID == "" && in.OrderCanonicalId != "" {
			if l, _ := GetLedger(orgDB, dst.SourceId, EntityOrder, in.OrderCanonicalId); l != nil {
				extOrderID = l.ExternalId
			}
		}
		if extOrderID == "" {
			continue
		}
		out := in
		out.OrderExternalId = extOrderID
		refused = errors.Join(refused, e.enqueueAndDeliver(ctx, orgDB, dst, OpRefundCreate, EntityRefund, in.OrderCanonicalId, extOrderID, "", out, hash))
	}
	return refused
}
