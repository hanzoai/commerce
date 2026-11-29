// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package retail

import (
	"context"
	"testing"
	"time"

	"github.com/hanzoai/commerce/payment/processor"
)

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

// probe is the card that looks at the order of its own placement at the moment the
// processor is asked to authorize.
type probe struct {
	*card
	look func()
}

func (p probe) Authorize(ctx context.Context, r processor.PaymentRequest) (*processor.PaymentResult, error) {
	p.look()
	return p.card.Authorize(ctx, r)
}

// An order records that the processor is about to be asked to authorize BEFORE the
// request is made, once, and Attempt reads it: a caller whose placement was lost can tell an
// order the processor may hold a payment for from one the processor never heard of.
func TestAttemptSaysWhenTheProcessorWasFirstAsked(t *testing.T) {
	s := newShop(t)
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	now := t0
	s.svc.Now = func() time.Time { return now }

	var during time.Time
	var looked bool
	s.svc.Processor = probe{s.card, func() {
		o, err := s.svc.Attempt(s.ctx, s.org, "k-asked")
		if err != nil || o == nil {
			t.Errorf("attempt during authorize: %+v %v", o, err)
			return
		}
		looked, during = true, o.PaymentAttemptedAt
	}}
	s.card.mode = "down"
	if _, err := s.place("k-asked", s.cart()...); err == nil {
		t.Fatal("a processor that is down authorized")
	}
	if !looked || !during.Equal(t0) {
		t.Fatalf("the order did not record the attempt before the processor was asked: %v (looked %v)", during, looked)
	}
	got, err := s.svc.Attempt(s.ctx, s.org, "k-asked")
	if err != nil || got == nil || !got.PaymentAttemptedAt.Equal(t0) || got.PaymentStatus != PayUnpaid {
		t.Fatalf("attempt after the lost answer: %+v %v", got, err)
	}

	// The same key resumed later keeps the time of the first request.
	now = t0.Add(time.Hour)
	s.card.mode = ""
	paid, err := s.place("k-asked", s.cart()...)
	if err != nil || paid.PaymentStatus != PayPaid || !paid.PaymentAttemptedAt.Equal(t0) {
		t.Fatalf("resume: %+v %v", paid, err)
	}
}

// An order nothing was asked for says so: no time.
func TestAnOrderNeverSentToTheProcessorHasNoAttempt(t *testing.T) {
	st := &state{Stage: stageReserved}
	if v := summary(st); !v.PaymentAttemptedAt.IsZero() {
		t.Fatalf("a reserved order reports an attempt: %v", v.PaymentAttemptedAt)
	}
}
