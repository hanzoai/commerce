// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package retail

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/hanzoai/commerce/payment/processor"
)

func (c *card) setShape(m string) { c.mu.Lock(); c.shape = m; c.mu.Unlock() }
func (c *card) setVoid(m string)  { c.mu.Lock(); c.voidMode = m; c.mu.Unlock() }
func (c *card) failReads(n int)   { c.mu.Lock(); c.txDown = n; c.mu.Unlock() }
func (c *card) captureIDs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return captureIDsOf(c.captures)
}

func captureIDsOf(cs []capture) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.ID)
	}
	return out
}

// blind is a processor with only the base interface: no CaptureReader, no void.
type blind struct{ processor.PaymentProcessor }

// PayPal's Authorize returns the ORDER id as TransactionID, and that order reads
// COMPLETED the moment it is authorized; Capture takes the authorization id from
// ProcessorRef. The order is paid by a capture of the authorization, never by the
// order's status.
func TestPayPalShapeIsPaidByACaptureOfTheAuthorization(t *testing.T) {
	s := newShop(t)
	s.card.setShape("paypal")
	o, err := s.place("k-pp", s.cart()...)
	if err != nil {
		t.Fatal(err)
	}
	if o.PaymentStatus != PayPaid || o.CapturedCents != 23700 {
		t.Fatalf("order = %+v", o)
	}
	if ids := s.card.captureIDs(); len(ids) != 1 || ids[0] != "AUTH-1" {
		t.Fatalf("captures = %v, want one capture of AUTH-1", ids)
	}
}

// Stripe reports raw PaymentIntent statuses. A capture that went through whose
// reply was lost is read as taken from the processor's own status: the order is
// paid, once, and never cancelled or voided with the money taken.
func TestStripeShapeCaptureWithLostReplySettles(t *testing.T) {
	s := newShop(t)
	s.card.setShape("stripe")
	s.card.setCap("lost")
	o, err := s.place("k-st", s.cart()...)
	if err != nil {
		t.Fatalf("a capture whose reply was lost: %v", err)
	}
	if o.PaymentStatus != PayPaid || o.Status == StatusCancelled {
		t.Fatalf("order = %+v", o)
	}
	if s.card.capCount() != 1 || s.card.voidCount() != 0 {
		t.Fatalf("%d captures, %d voids; want 1 and 0", s.card.capCount(), s.card.voidCount())
	}

	// And when the read fails too, the retry settles with no second capture, no
	// cancel and no void.
	s.card.failReads(3)
	if _, err := s.place("k-st-2", Line{VariantID: s.varB, Quantity: 1}); !errors.Is(err, ErrPaymentUnknown) {
		t.Fatalf("reply and read both lost: %v, want ErrPaymentUnknown", err)
	}
	s.card.failReads(0)
	before := s.card.capCount()
	o, err = s.place("k-st-2", Line{VariantID: s.varB, Quantity: 1})
	if err != nil || o.PaymentStatus != PayPaid {
		t.Fatalf("the retry: %+v %v", o, err)
	}
	if s.card.capCount() != before || s.card.voidCount() != 0 {
		t.Fatalf("the retry captured or voided: %d captures (was %d), %d voids", s.card.capCount(), before, s.card.voidCount())
	}
}

// A capture the processor reports as processing is neither paid nor refused.
func TestProcessingCaptureDoesNotCancel(t *testing.T) {
	s := newShop(t)
	s.card.setCap("processing")
	if _, err := s.place("k-proc", s.cart()...); !errors.Is(err, ErrPaymentUnknown) {
		t.Fatalf("a capture still processing: %v, want ErrPaymentUnknown", err)
	}
	if s.card.voidCount() != 0 {
		t.Fatal("an authorization with a capture in flight was voided")
	}
	if _, reserved := s.stock(s.itemA); reserved != 2 {
		t.Fatalf("reserved = %d: stock stays held while the capture is in flight", reserved)
	}
	s.card.setCap("")
	o, err := s.place("k-proc", s.cart()...)
	if err != nil || o.PaymentStatus != PayPaid {
		t.Fatalf("the retry: %+v %v", o, err)
	}
}

// A processor that cannot say whether an authorization was captured is not offered
// (Offered): a lost capture on it could be neither settled nor safely retried, so it
// is refused before anything is reserved or authorized.
func TestNoCaptureReaderIsNotOffered(t *testing.T) {
	s := newShop(t)
	s.svc.Processor = blind{s.card}
	for i := 0; i < 2; i++ {
		if _, err := s.place("k-blind", s.cart()...); !errors.Is(err, ErrProcessorNotOffered) {
			t.Fatalf("attempt %d: %v, want ErrProcessorNotOffered", i, err)
		}
	}
	if n := s.card.authCount(); n != 0 {
		t.Fatalf("authorizations = %d, want 0", n)
	}
	if _, reserved := s.stock(s.itemA); reserved != 0 {
		t.Fatalf("reserved = %d, want 0", reserved)
	}
}

// A refused void whose authorization is in fact gone is done; one still live is
// not, and the order is left as it is rather than cancelled over a held authorization.
func TestVoidOutcomes(t *testing.T) {
	s := newShop(t)
	s.card.setCap("refused")

	s.card.setVoid("down") // the void could not be answered, the authorization is live
	if _, err := s.place("k-v1", s.cart()...); !errors.Is(err, ErrPaymentUnknown) {
		t.Fatalf("an unanswered void of a live authorization: %v, want ErrPaymentUnknown", err)
	}
	if _, reserved := s.stock(s.itemA); reserved != 2 {
		t.Fatalf("reserved = %d: stock stays held while the authorization is", reserved)
	}

	// The authorization is gone (voided, expired): the void's failure changes nothing.
	s.card.mu.Lock()
	s.card.voided = map[string]bool{"auth_1": true}
	s.card.mu.Unlock()
	o, err := s.place("k-v1", s.cart()...)
	if !errors.Is(err, ErrCaptureRefused) || o == nil || o.Status != StatusCancelled {
		t.Fatalf("the retry: %+v %v, want a cancelled order", o, err)
	}
	if _, reserved := s.stock(s.itemA); reserved != 0 {
		t.Fatalf("reserved = %d after the order ended", reserved)
	}
}

// A pending refund holds its amount against the cap but is not yet refunded.
func TestPendingRefundIsNotRefunded(t *testing.T) {
	s := newShop(t)
	o := s.mustPlace("k-pend", s.cart()...)
	s.card.setRef("down")
	if _, err := s.svc.Refund(s.ctx, s.org, RefundIn{OrderID: o.ID, Key: "p", AmountCents: 1000}); !errors.Is(err, ErrPaymentUnknown) {
		t.Fatal(err)
	}
	got, err := s.svc.Get(s.ctx, s.org, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.RefundedCents != 0 || got.PaymentStatus != PayPaid {
		t.Fatalf("refunded = %d, payment %s: a pending refund is not a refund", got.RefundedCents, got.PaymentStatus)
	}
	if got.RefundableCents != 23700-1000 {
		t.Fatalf("refundable = %d: a pending refund still holds its amount", got.RefundableCents)
	}
	s.card.setRef("")
	done, err := s.svc.Refund(s.ctx, s.org, RefundIn{OrderID: o.ID, Key: "p", AmountCents: 1000})
	if err != nil || done.RefundedCents != 1000 || done.PaymentStatus != PayPartiallyRefunded {
		t.Fatalf("settled = %+v %v", done, err)
	}
}

// Refund rows are found by a top-level field and their key matched in Go: a
// filter on a path inside metadata is not portable to Postgres.
func TestRefundLookupDoesNotFilterInsideMetadata(t *testing.T) {
	b, err := os.ReadFile("refund.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `Filter("Metadata.`) {
		t.Fatal("refund.go filters on a path inside metadata, which Postgres does not match")
	}
}
