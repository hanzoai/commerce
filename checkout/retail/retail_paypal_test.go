// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package retail

import (
	"errors"
	"testing"

	"github.com/hanzoai/commerce/models/order"
	"github.com/hanzoai/commerce/payment/processor"
)

// payPal is the test processor presenting itself as PayPal: PayPal is neither a
// processor.CaptureReader nor does it declare idempotent authorization, so the
// wrapper promotes only the PaymentProcessor methods.
type payPal struct{ processor.PaymentProcessor }

func (payPal) Type() processor.ProcessorType { return processor.PayPal }

// The core does not sell through PayPal: its documented API does not say which
// capture an authorization became, so a reconciled capture could not be refunded.
// Both entry points refuse before anything is written or asked of the processor.
func TestPayPalIsNotOffered(t *testing.T) {
	s := newShop(t)
	s.svc.Processor = payPal{s.card}

	if _, err := s.place("k-paypal", s.cart()...); !errors.Is(err, ErrProcessorNotOffered) {
		t.Fatalf("PlaceOrder through PayPal: %v, want ErrProcessorNotOffered", err)
	}
	if n := s.card.authCount(); n != 0 {
		t.Fatalf("%d authorizations reached PayPal", n)
	}
	if _, reserved := s.stock(s.itemA); reserved != 0 {
		t.Fatalf("reserved = %d: a refused order held stock", reserved)
	}
	var rows []*order.Order
	if _, err := order.Query(s.db).GetAll(&rows); err != nil || len(rows) != 0 {
		t.Fatalf("%d orders written, %v", len(rows), err)
	}

	// An order placed through another processor cannot be refunded through PayPal.
	s.svc.Processor = s.card
	o := s.mustPlace("k-then-refund", s.cart()...)
	s.svc.Processor = payPal{s.card}
	if _, err := s.svc.Refund(s.ctx, s.org, RefundIn{OrderID: o.ID, Key: "r", AmountCents: 100}); !errors.Is(err, ErrProcessorNotOffered) {
		t.Fatalf("Refund through PayPal: %v, want ErrProcessorNotOffered", err)
	}
	if s.card.refundCalls() != 0 {
		t.Fatal("a refund reached PayPal")
	}
}
