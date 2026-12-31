// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package hub

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/collection"
	"hanzo.ai/commerce/models/coupon"
	"hanzo.ai/commerce/models/inventory"
	"hanzo.ai/commerce/models/inventorylevel"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/models/variant"
)

// CanonicalCampaignActivity represents an external marketing campaign activity.
type CanonicalCampaignActivity struct {
	CampaignId string `json:"campaignId"`
	Title      string `json:"title"`
	Channel    string `json:"channel,omitempty"`
	URL        string `json:"url,omitempty"`
	CustomerId string `json:"customerId,omitempty"`
}

// PublishCampaignActivity pushes a Hanzo campaign activity (and optional Flow trigger) to sibling stores.
func (e *Engine) PublishCampaignActivity(ctx context.Context, orgId, originSourceId string, act CanonicalCampaignActivity) error {
	orgDB, err := OrgDB(ctx, orgId)
	if err != nil {
		return err
	}
	sources, err := ListSources(ctx, orgId)
	if err != nil {
		return err
	}
	hash := HashValue(act)
	for _, dst := range sources {
		if dst.SourceId == originSourceId || !Allows(dst, OpCampaignActivity) {
			continue
		}
		_ = e.enqueueAndDeliver(ctx, orgDB, dst, OpCampaignActivity, EntityCampaign, act.CampaignId, "", "", act, hash)
	}
	return nil
}

// DeleteExternalEntity archives/deletes the canonical entity mapped to (sourceId, entityKind, externalId).
func (e *Engine) DeleteExternalEntity(ctx context.Context, orgId, originSourceId, entityKind, externalId string) error {
	orgDB, err := OrgDB(ctx, orgId)
	if err != nil {
		return err
	}
	cid, ok := ResolveCanonicalID(orgDB, originSourceId, entityKind, externalId)
	if !ok || cid == "" {
		return nil
	}
	switch entityKind {
	case EntityProduct:
		p := product.New(orgDB)
		if err := p.GetById(cid); err == nil {
			p.Available = false
			p.Hidden = true
			_ = p.Put()
		}
	case EntityOrder:
		if o, err := loadOrder(orgDB, cid); err == nil {
			o.Status = order.Cancelled
			_ = o.Put()
		}
	case EntityCustomer:
		u := user.New(orgDB)
		// The organization's own record outlives the store's, and one another
		// store holds outlives this one's.
		if err := u.GetById(cid); err == nil {
			if _, err := release(orgDB, originSourceId, u); err != nil {
				return err
			}
		}
	case EntityCoupon:
		c := coupon.New(orgDB)
		if err := c.GetById(cid); err == nil {
			c.Enabled = false
			return c.Put()
		}
	case EntityCollection:
		if col := findCollection(orgDB, cid, ""); col != nil {
			col.Published, col.Available = false, false
			return col.Put()
		}
	}
	return nil
}

// ExportCustomer is what the organization holds of one customer of the store of
// sourceId: what that store synced, and nothing else of theirs.
func (e *Engine) ExportCustomer(ctx context.Context, orgId, sourceId, idOrGuest, email string, orderIds ...string) (map[string]any, error) {
	db, err := OrgDB(ctx, orgId)
	if err != nil {
		return nil, err
	}
	if err := ensureMarked(ctx, orgId, db); err != nil {
		return nil, err
	}
	orders, users, err := shopRecords(db, sourceId, idOrGuest, email, orderIds)
	if err != nil {
		return nil, err
	}
	customers := make([]map[string]any, 0, len(users))
	for _, u := range users {
		customers = append(customers, map[string]any{"id": u.Id(), "email": u.Email, "first_name": u.FirstName,
			"last_name": u.LastName, "marketing_consent": u.Metadata["marketing_consent"]})
	}
	held := make([]map[string]any, 0, len(orders))
	for _, o := range orders {
		lines := make([]map[string]any, 0, len(o.Items))
		for _, li := range o.Items {
			lines = append(lines, map[string]any{"product": li.ProductName, "variant": li.VariantName, "quantity": li.Quantity, "price": li.Price})
		}
		held = append(held, map[string]any{"id": o.Id(), "number": o.Number, "email": o.Email, "total": o.Total,
			"currency": o.Currency, "status": o.Status, "shipping_address": o.ShippingAddress, "items": lines})
	}
	return map[string]any{"org": orgId, "customers": customers, "orders": held}, nil
}

func (e *Engine) enqueueAndDeliver(ctx context.Context, orgDB *datastore.Datastore, dst *StoreSource, op, entityKind, canonicalID, extID, sku string, payload any, hash string) error {
	if !Allows(dst, op) {
		return nil
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	job := NewOutboundJob(orgDB)
	job.JobId = NewJobID()
	job.SetId(job.JobId)
	job.OrgId = dst.OrgId
	job.SourceId = dst.SourceId
	job.Provider = dst.Provider
	job.Operation = op
	job.EntityKind = entityKind
	job.CanonicalId = canonicalID
	job.ExternalId = extID
	job.SKU = sku
	job.Payload = string(raw)
	job.PayloadHash = hash
	job.Status = JobPending
	if err := job.Put(); err != nil {
		return err
	}

	drv := e.driverFor(dst.Provider)
	if drv == nil {
		return nil
	}
	creds, err := OpenCredentials(ctx, dst.OrgId, dst.SourceId, dst.SealedCredential)
	if err != nil {
		return err
	}
	job.Attempts++
	res, err := drv.Deliver(ctx, dst, creds, job)
	if err != nil {
		job.Status = JobFailed
		log.Warn("source %s/%s: delivering %s: %v", dst.OrgId, dst.SourceId, job.Operation, err, ctx)
		job.LastError = Reason(err)
		_ = job.Put()
		return errors.New(job.LastError)
	}
	if res.Queued {
		job.Status = JobPending
		_ = job.Put()
		return nil
	}
	if cp, ok := payload.(CanonicalProduct); ok {
		for _, v := range cp.Variants {
			if ext := res.Variants[v.SKU]; ext != "" && v.CanonicalId != "" {
				if err := RecordInbound(orgDB, dst.OrgId, dst.SourceId, EntityVariant, v.CanonicalId, ext, ext); err != nil {
					return err
				}
			}
		}
	}
	return MarkJobApplied(ctx, orgDB, dst, job, res.ExternalId)
}

// MarkJobApplied marks an OutboundJob applied, commits LastSyncedHash in SyncLedger,
// and increments the StoreSource's outbound counters.
func MarkJobApplied(ctx context.Context, orgDB *datastore.Datastore, dst *StoreSource, job *OutboundJob, externalId string) error {
	_ = ctx
	if externalId != "" {
		job.ExternalId = externalId
	}
	job.Status = JobApplied
	job.LastError = ""
	job.SetId(job.JobId)
	if err := job.Put(); err != nil {
		return err
	}
	if job.CanonicalId != "" {
		_ = RecordOutboundApplied(orgDB, dst.OrgId, dst.SourceId, job.EntityKind, job.CanonicalId, job.ExternalId, job.PayloadHash)
	}
	// The source is changed as it is now stored: a disconnect meanwhile stays.
	return Update(ctx, dst.OrgId, dst.SourceId, func(now *StoreSource) {
		switch job.Operation {
		case OpProductUpsert, OpProductDelete, OpCollectionUpsert:
			now.ProductsWritten++
		case OpInventorySet:
			now.InventoryWritten++
		case OpCouponUpsert:
			now.CouponsWritten++
		case OpFulfillmentCreate, OpRefundCreate:
			now.OrdersWritten++
		case OpCustomerConsent, OpCampaignActivity:
			now.CustomersWritten++
		}
		now.LastSyncedAt, now.LastError = time.Now().UTC(), ""
	})
}

func (e *Engine) upsertCanonicalInventory(orgDB *datastore.Datastore, sku, title, locationID string, qty int) {
	items := make([]*inventory.InventoryItem, 0)
	_, _ = orgDB.Query("inventoryitem").Filter("SKU=", sku).GetAll(&items)
	var item *inventory.InventoryItem
	if len(items) > 0 {
		item = inventory.New(orgDB)
		if err := item.GetById(items[0].Id_); err != nil {
			item = nil
		}
	}
	if item == nil {
		item = inventory.New(orgDB)
		item.SKU = sku
		item.Title = title
		_ = item.Create()
	}
	if locationID == "" {
		locationID = "default"
	}
	levels := make([]*inventorylevel.InventoryLevel, 0)
	_, _ = orgDB.Query("inventorylevel").Filter("InventoryItemId=", item.Id()).Filter("LocationId=", locationID).GetAll(&levels)
	if len(levels) > 0 {
		lv := inventorylevel.New(orgDB)
		if err := lv.GetById(levels[0].Id_); err == nil {
			lv.StockedQuantity = qty
			_ = lv.Put()
			return
		}
	}
	lv := inventorylevel.New(orgDB)
	lv.InventoryItemId = item.Id()
	lv.LocationId = locationID
	lv.StockedQuantity = qty
	_ = lv.Create()
}

func findProduct(orgDB *datastore.Datastore, canonicalID, sku, slug string) *product.Product {
	if canonicalID != "" {
		p := product.New(orgDB)
		if err := p.GetById(canonicalID); err == nil {
			return p
		}
	}
	if sku != "" {
		rows := make([]*product.Product, 0)
		_, _ = orgDB.Query("product").Filter("SKU=", sku).GetAll(&rows)
		if len(rows) > 0 {
			p := product.New(orgDB)
			if err := p.GetById(rows[0].Id_); err == nil {
				return p
			}
		}
	}
	if slug != "" {
		rows := make([]*product.Product, 0)
		_, _ = orgDB.Query("product").Filter("Slug=", slug).GetAll(&rows)
		if len(rows) > 0 {
			p := product.New(orgDB)
			if err := p.GetById(rows[0].Id_); err == nil {
				return p
			}
		}
	}
	return nil
}

func findOrNewVariant(orgDB *datastore.Datastore, prodID, sku string) *variant.Variant {
	rows := make([]*variant.Variant, 0)
	_, _ = orgDB.Query("variant").Filter("SKU=", sku).GetAll(&rows)
	for _, r := range rows {
		if r.ProductId == prodID || prodID == "" {
			v := variant.New(orgDB)
			if err := v.GetById(r.Id_); err == nil {
				return v
			}
		}
	}
	return variant.New(orgDB)
}

func findCollection(orgDB *datastore.Datastore, canonicalID, slug string) *collection.Collection {
	if canonicalID != "" {
		c := collection.New(orgDB)
		if err := c.GetById(canonicalID); err == nil {
			return c
		}
	}
	if slug != "" {
		rows := make([]*collection.Collection, 0)
		_, _ = orgDB.Query("collection").Filter("Slug=", slug).GetAll(&rows)
		if len(rows) > 0 {
			c := collection.New(orgDB)
			if err := c.GetById(rows[0].Id_); err == nil {
				return c
			}
		}
	}
	return nil
}

func findCustomer(orgDB *datastore.Datastore, canonicalID, email string) *user.User {
	if canonicalID != "" {
		u := user.New(orgDB)
		if err := u.GetById(canonicalID); err == nil {
			return u
		}
	}
	if email != "" {
		rows := make([]*user.User, 0)
		_, _ = orgDB.Query("user").Filter("Email=", email).GetAll(&rows)
		if len(rows) > 0 {
			u := user.New(orgDB)
			if err := u.GetById(rows[0].Id_); err == nil {
				return u
			}
		}
	}
	return nil
}

func findCoupon(orgDB *datastore.Datastore, canonicalID, code string) *coupon.Coupon {
	if canonicalID != "" {
		c := coupon.New(orgDB)
		if err := c.GetById(canonicalID); err == nil {
			return c
		}
	}
	if code != "" {
		rows := make([]*coupon.Coupon, 0)
		_, _ = orgDB.Query("coupon").Filter("Code_=", code).GetAll(&rows)
		if len(rows) > 0 {
			c := coupon.New(orgDB)
			if err := c.GetById(rows[0].Id_); err == nil {
				return c
			}
		}
	}
	return nil
}
