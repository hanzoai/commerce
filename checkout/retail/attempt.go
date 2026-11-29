// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package retail

import (
	"context"
	"errors"
	"strings"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/idempotencykey"
	"github.com/hanzoai/commerce/models/organization"
)

// Attempt reads the order an idempotency key placed, or is placing, without changing
// anything: the order a PlaceOrder with that key created, as Get reads it, or nil when
// the key never created one (it was never sent, or it was refused before the order
// existed and its key freed). It is how a caller whose PlaceOrder answer was lost asks
// how far that attempt got (PaymentStatus authorized or paid: the processor has the
// payment) before it decides what to do next, and it never charges, holds or releases
// anything.
func (s *Service) Attempt(ctx context.Context, org *organization.Organization, key string) (*Order, error) {
	db, err := scope(ctx, org)
	if err != nil {
		return nil, err
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, nil
	}
	rec := idempotencykey.New(db)
	switch err := rec.Get(db.NewKey(rec.Kind(), idempotencykey.DeterministicID(scopePlace, key), 0, nil)); {
	case errors.Is(err, datastore.ErrNoSuchEntity):
		return nil, nil
	case err != nil:
		return nil, err
	}
	if rec.RecoveryPoint == "" {
		return nil, nil
	}
	return s.Get(ctx, org, rec.RecoveryPoint)
}
