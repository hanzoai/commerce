// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package hub

import (
	"context"
	"errors"
	"time"

	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/coupon"
	"hanzo.ai/commerce/models/idempotencykey"
	"hanzo.ai/commerce/models/product"
)

// Mirror is a driver that can read its store.
type Mirror interface {
	// Import brings in what the store already holds. It records how far it got
	// on the source, so calling it again carries on.
	Import(ctx context.Context, e *Engine, src *StoreSource, counts map[string]int) error
	// Compare repairs what changed in the store and never arrived, through the
	// same handlers a webhook uses, and returns how much it repaired.
	Compare(ctx context.Context, e *Engine, src *StoreSource, counts map[string]int) (int, error)
}

// Import stages, in order.
const ImportDone = "done"

// ErrReconciling refuses a second reconcile of a source already running one.
var ErrReconciling = errors.New("source: already reconciling")

func (e *Engine) mirror(ctx context.Context, src *StoreSource, counts map[string]int) error {
	m, ok := e.driverFor(src.Provider).(Mirror)
	if !ok || !CanIngest(src) || src.SealedCredential == "" {
		return nil
	}
	if src.ImportStage != ImportDone {
		return m.Import(ctx, e, src, counts)
	}
	repaired, err := m.Compare(ctx, e, src, counts)
	counts["repaired"] += repaired
	if err != nil {
		return err
	}
	return Update(ctx, src.OrgId, src.SourceId, func(s *StoreSource) { s.Repaired += repaired })
}

// Sweep reconciles every connected store that is read from.
func (e *Engine) Sweep(ctx context.Context) {
	rows := make([]*StoreSourceLookup, 0)
	if _, err := SystemDB(ctx).Query("store-source-lookup").GetAll(&rows); err != nil {
		log.Warn("source sweep: %v", err, ctx)
		return
	}
	// Keys of stores that have left, whoever holds the shop now.
	revokeDue(ctx)
	tendDataRequests(ctx, time.Now())
	for _, r := range rows {
		if r.Status != StatusActive {
			continue
		}
		if _, err := e.ReconcileSource(ctx, r.OrgId, r.SourceId); err != nil && !errors.Is(err, ErrReconciling) {
			log.Warn("source sweep %s/%s: %v", r.OrgId, r.SourceId, err, ctx)
		}
	}
}

// ReconcileSource makes the two sides agree. It reads the store first: its
// history until that is complete, and from then on what has changed since the
// last comparison. Then it writes what is switched on.
func (e *Engine) ReconcileSource(ctx context.Context, orgId, sourceId string) (map[string]int, error) {
	lockDB, err := OrgDB(context.WithoutCancel(ctx), orgId)
	if err != nil {
		return nil, err
	}
	// The lease is in the org's store, so it holds over every server: taken by
	// compare-and-swap, renewed while held, taken over when its holder dies.
	lease, taken, err := idempotencykey.Hold(lockDB, "source-reconcile", sourceId)
	if err != nil {
		return nil, err
	}
	if !taken {
		return nil, ErrReconciling
	}
	defer lease.Release()
	// It is not renewed past MaxHold, so the work stops first; a long import
	// carries on from its kept place next time.
	ctx, cancel := context.WithTimeout(ctx, idempotencykey.MaxHold-time.Minute)
	defer cancel()
	src, err := GetSource(ctx, orgId, sourceId)
	if err != nil {
		return nil, err
	}
	orgDB, err := OrgDB(ctx, orgId)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{"products": 0, "coupons": 0}
	if err := e.mirror(ctx, src, counts); err != nil {
		return counts, err
	}
	prods := make([]*product.Product, 0)
	_, _ = orgDB.Query("product").GetAll(&prods)
	if !Allows(src, OpProductUpsert) {
		prods = nil
	}
	for _, p := range prods {
		bound := product.New(orgDB)
		if err := bound.GetById(p.Id_); err != nil {
			continue
		}
		cp := CanonicalFromProduct(bound, true, nil)
		hash := HashProduct(cp)
		extID := ""
		if l, _ := GetLedger(orgDB, src.SourceId, EntityProduct, cp.CanonicalId); l != nil {
			if l.LastSyncedHash == hash {
				continue
			}
			extID = l.ExternalId
		}
		cp.ExternalId = extID
		_, _ = RecordOutboundPending(orgDB, orgId, src.SourceId, EntityProduct, cp.CanonicalId, extID, hash)
		if err := e.enqueueAndDeliver(ctx, orgDB, src, OpProductUpsert, EntityProduct, cp.CanonicalId, extID, cp.SKU, cp, hash); err == nil {
			counts["products"]++
		}
	}
	cpns := make([]*coupon.Coupon, 0)
	_, _ = orgDB.Query("coupon").GetAll(&cpns)
	if !Allows(src, OpCouponUpsert) {
		cpns = nil
	}
	for _, c := range cpns {
		cc := CanonicalCoupon{
			CanonicalId: c.Id_,
			Code:        c.Code_,
			Name:        c.Name,
			Type:        string(c.Type),
			Amount:      c.Amount,
			Limit:       c.Limit,
			Once:        c.Once,
			Enabled:     c.Enabled,
		}
		hash := HashCoupon(cc)
		extID := ""
		if l, _ := GetLedger(orgDB, src.SourceId, EntityCoupon, cc.CanonicalId); l != nil {
			if l.LastSyncedHash == hash {
				continue
			}
			extID = l.ExternalId
		}
		cc.ExternalId = extID
		_, _ = RecordOutboundPending(orgDB, orgId, src.SourceId, EntityCoupon, cc.CanonicalId, extID, hash)
		if err := e.enqueueAndDeliver(ctx, orgDB, src, OpCouponUpsert, EntityCoupon, cc.CanonicalId, extID, "", cc, hash); err == nil {
			counts["coupons"]++
		}
	}
	err = Update(ctx, orgId, sourceId, func(s *StoreSource) { s.LastSyncedAt = time.Now().UTC() })
	if err != nil {
		return counts, err
	}
	return counts, nil
}
