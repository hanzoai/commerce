// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package retail

import "testing"

// Attempt reads how far the order of an idempotency key got, and nothing else.
func TestAttemptReadsTheOrderOfAKey(t *testing.T) {
	s := newShop(t)
	if o, err := s.svc.Attempt(s.ctx, s.org, "never-sent"); o != nil || err != nil {
		t.Fatalf("a key never sent: %+v %v", o, err)
	}
	placed := s.mustPlace("k-attempt", s.cart()...)
	got, err := s.svc.Attempt(s.ctx, s.org, "k-attempt")
	if err != nil || got == nil || got.ID != placed.ID || got.PaymentStatus != PayPaid {
		t.Fatalf("attempt: %+v %v", got, err)
	}
	if s.card.authCount() != 1 {
		t.Fatalf("Attempt asked the processor: %d authorizations", s.card.authCount())
	}
}
