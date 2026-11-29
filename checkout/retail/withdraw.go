// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package retail

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hanzoai/commerce/models/idempotencykey"
	"github.com/hanzoai/commerce/models/order"
	"github.com/hanzoai/commerce/models/organization"
)

// ErrAttempted is the answer of CancelUnasked to an order the processor may hold a
// payment for: it was asked to authorize (or the order is already past that), so
// cancelling would forget money. Nothing was changed.
var ErrAttempted = errors.New("retail: the processor was asked to authorize this order")

// failWithdrawn is the failure recorded on an order its caller withdrew before the
// processor was asked. A replay of the key reads it as a refusal.
const failWithdrawn = "withdrawn"

// withdrawnFacts marks the guard of a key that was withdrawn before any order was
// written. No request carries them, so PlaceOrder with the key answers ErrKeyReused
// and creates nothing.
const withdrawnFacts = "withdrawn"

// CancelUnasked ends, unpaid, the order that PlaceOrder with idempotency key key placed
// or would place, for a caller that has decided not to pay it and knows the processor
// can not have been asked: its stock is released and it is cancelled (as any refusal
// before the processor ends one, through the same step), and the key can place nothing
// afterwards.
//
// It takes the lease PlaceOrder drives a key under, so it never runs beside a request
// that is authorizing; one that holds the lease is ErrInProgress and nothing changes.
// Under the lease the order's own record decides: it is ended only while it holds stock
// or nothing yet and the time the processor was first asked is unset (that time is
// written before every request to it); otherwise it is ErrAttempted and nothing changes.
// A key that placed no order is barred from placing one. Ending an order already ended
// is a no-op.
func (s *Service) CancelUnasked(ctx context.Context, org *organization.Organization, key string) error {
	db, err := scope(ctx, org)
	if err != nil {
		return err
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return fmt.Errorf("%w: a key is required", ErrInvalid)
	}
	lease, taken, err := idempotencykey.Hold(db, scopeDrive, key)
	if err != nil {
		return err
	}
	if !taken {
		return ErrInProgress
	}
	defer lease.Release()

	rec, _, err := idempotencykey.Begin(db, scopePlace, key)
	if err != nil {
		return err
	}
	prior := order.New(db)
	found, err := prior.Query().Filter("CartId=", holdIDOf(key)).Get()
	if err != nil {
		return err
	}
	if !found {
		rec.Facts = withdrawnFacts
		if err := idempotencykey.Mark(rec, ""); err != nil {
			return err
		}
		return idempotencykey.Complete(rec, "")
	}
	id := prior.Id()
	_, st, err := load(db, id)
	if err != nil {
		return err
	}
	switch {
	case st.Stage == stageFailed:
		return idempotencykey.Complete(rec, id)
	case st.Stage != stageCreated && st.Stage != stageReserved, !st.AuthAskedAt.IsZero(), st.AuthID != "":
		return fmt.Errorf("%w: order %s", ErrAttempted, id)
	}
	if err := s.fail(ctx, db, id, st, failWithdrawn); err != nil {
		return err
	}
	if err := idempotencykey.Mark(rec, id); err != nil {
		return err
	}
	return idempotencykey.Complete(rec, id)
}
