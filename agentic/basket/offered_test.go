// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package basket

import (
	"errors"
	"testing"

	"github.com/hanzoai/commerce/agentic/internal/shoptest"
	"github.com/hanzoai/commerce/checkout/retail"
	"github.com/hanzoai/commerce/models/retailsession"
	"github.com/hanzoai/commerce/payment/processor"
)

// Offers states what the retail core will accept, by the core's own predicate
// (retail.Offered): a processor lacking either capability the core's no-double-charge
// argument needs (a read of captures, an idempotent authorize) is not offered, whatever
// it is called, and a completion that reaches one ends the basket Failed, nothing
// charged, never pending.
func TestOffersAgreesWithTheCore(t *testing.T) {
	s := shoptest.Seed(t, shoptest.Context(t), t.Name())
	d := desk(s)
	co := open(t, s, d, 1)
	if ok, err := d.Offers(s.Ctx, s.Org); err != nil || !ok || !retail.Offered(s.Svc.Processor) {
		t.Fatalf("a card seller: %v %v", ok, err)
	}
	for name, p := range map[string]processor.PaymentProcessor{
		"paypal":                     shoptest.Bare(s.Card, processor.PayPal),
		"adyen":                      shoptest.Bare(s.Card, processor.Adyen),
		"braintree":                  shoptest.Bare(s.Card, processor.Braintree),
		"a reader with no key":       shoptest.ReaderOnly(s.Card, processor.Stripe),
		"a keyed one with no reader": shoptest.KeyedOnly(s.Card, processor.Stripe),
	} {
		s.Svc.Processor = p
		if retail.Offered(p) {
			t.Fatalf("%s: the core offers it", name)
		}
		if ok, err := d.Offers(s.Ctx, s.Org); err != nil || ok {
			t.Fatalf("%s: Offers = %v %v, the core refuses it", name, ok, err)
		}
		// The core's own answer to the same processor.
		_, perr := s.Svc.PlaceOrder(s.Ctx, s.Org, retail.PlaceIn{IdempotencyKey: "x"})
		if !errors.Is(perr, retail.ErrProcessorNotOffered) {
			t.Fatalf("%s: the core: %v", name, perr)
		}
	}
	if !Terminal(retail.ErrProcessorNotOffered) {
		t.Fatal("a processor the core does not offer is not terminal")
	}
	s.Svc.Processor = shoptest.Bare(s.Card, processor.PayPal)
	got, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", Payment{Token: "t"})
	if !errors.Is(err, retail.ErrProcessorNotOffered) || got == nil || got.Status != retailsession.Failed || got.Failure != "processor_not_offered" {
		t.Fatalf("complete: %+v %v", got, err)
	}
	if s.Card.Charges() != 0 {
		t.Fatal("charged")
	}
	if !errors.Is(FailureError("processor_not_offered"), retail.ErrProcessorNotOffered) {
		t.Fatal("the stored code does not state the refusal")
	}
}
