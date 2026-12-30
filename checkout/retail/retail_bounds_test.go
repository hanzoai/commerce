// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package retail

import (
	"context"
	"errors"
	"testing"

	"hanzo.ai/commerce/models/applicationmethod"
	"hanzo.ai/commerce/models/campaignbudget"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/price"
	"hanzo.ai/commerce/models/pricerule"
	"hanzo.ai/commerce/models/promotion"
	"hanzo.ai/commerce/models/refund"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment/processor"
)

// asProcessor is the processor of a given type that offers only the capabilities
// listed, whatever the test card can do: the interface is embedded, so a method the
// card has is not promoted unless the wrapper says so.
type asProcessor struct {
	processor.PaymentProcessor
	typ processor.ProcessorType
}

func (a asProcessor) Type() processor.ProcessorType { return a.typ }

// readerOnly adds a CaptureReader, and nothing else, to asProcessor.
type readerOnly struct {
	asProcessor
	r processor.CaptureReader
}

func (r readerOnly) Captured(ctx context.Context, id string) (currency.Cents, currency.Type, error) {
	return r.r.Captured(ctx, id)
}

// A processor is offered by what it can do: it must say whether an authorization
// was captured (processor.CaptureReader) and honour the idempotency key of an
// authorization (processor.AuthorizeIdempotent). Adyen and Braintree do neither,
// so a retried placement could authorize twice; Stripe and Square do both.
func TestOfferedByCapabilityNotByName(t *testing.T) {
	s := newShop(t)

	for _, tc := range []struct {
		name string
		p    processor.PaymentProcessor
		want bool
	}{
		{"adyen: no reader, no key", asProcessor{s.card, processor.Adyen}, false},
		{"braintree: no reader, no key", asProcessor{s.card, processor.Braintree}, false},
		{"a reader that does not honour the key", readerOnly{asProcessor{s.card, processor.Braintree}, s.card}, false},
		{"stripe", &stripeLike{s.card}, true},
		{"square", s.card, true},
	} {
		if got := Offered(tc.p); got != tc.want {
			t.Errorf("%s: offered = %v, want %v", tc.name, got, tc.want)
		}
	}

	s.svc.Processor = asProcessor{s.card, processor.Adyen}
	if _, err := s.place("k-adyen", s.cart()...); !errors.Is(err, ErrProcessorNotOffered) {
		t.Fatalf("PlaceOrder through a processor with no reader: %v, want ErrProcessorNotOffered", err)
	}
	if n := s.card.authCount(); n != 0 {
		t.Fatalf("%d authorizations reached it", n)
	}
}

// stripeLike is the test card presenting itself as Stripe.
type stripeLike struct{ *card }

func (*stripeLike) Type() processor.ProcessorType { return processor.Stripe }

// noAuthRead is an offered processor (it reads captures and honours the key) that
// cannot read where an authorization stands: embedding the interface hides the rest
// of the card's methods.
type noAuthRead struct {
	processor.PaymentProcessor
	c *card
}

func (n noAuthRead) Captured(ctx context.Context, id string) (currency.Cents, currency.Type, error) {
	return n.c.Captured(ctx, id)
}
func (noAuthRead) IdempotentAuthorize() bool { return true }

// A price that carries price rules (customer group, region ...) is not evaluated by
// this core, and a rule-restricted price must not apply to everyone: the variant is
// refused rather than sold at it.
func TestPriceWithRulesIsRefused(t *testing.T) {
	s := newShop(t)
	var ruled *price.Price
	rows := []*price.Price{}
	if _, err := price.Query(s.db).Filter("PriceSetId=", s.varB).GetAll(&rows); err != nil {
		t.Fatal(err)
	}
	for _, p := range rows {
		if p.CurrencyCode == "eur" {
			ruled = p
		}
	}
	if ruled == nil {
		t.Fatal("no eur price for the cap")
	}
	if _, err := s.svc.Quote(s.ctx, s.org, s.quoteIn(Line{VariantID: s.varB, Quantity: 1})); err != nil {
		t.Fatalf("before the rule: %v", err)
	}

	r := pricerule.New(s.db)
	r.PriceId, r.Attribute, r.Operator, r.Value = ruled.Id(), "customer_group_id", "eq", "vip"
	s.create(r)

	if _, err := s.svc.Quote(s.ctx, s.org, s.quoteIn(Line{VariantID: s.varB, Quantity: 1})); !errors.Is(err, ErrNoPrice) {
		t.Fatalf("a price with a rule: %v, want ErrNoPrice", err)
	}
	if _, err := s.place("k-ruled", Line{VariantID: s.varB, Quantity: 1}); !errors.Is(err, ErrNoPrice) {
		t.Fatalf("placing at a price with a rule: %v, want ErrNoPrice", err)
	}
	if n := s.card.authCount(); n != 0 {
		t.Fatalf("%d authorizations at a price this core cannot evaluate", n)
	}
	var orders []*order.Order
	if _, err := order.Query(s.db).GetAll(&orders); err != nil || len(orders) != 0 {
		t.Fatalf("%d orders written, %v", len(orders), err)
	}
}

// promo seeds an active promotion of 5% off items and lets the test shape it.
func (s *shop) promo(code string, shape func(*promotion.Promotion)) {
	p := promotion.New(s.db)
	p.Code, p.Status = code, "active"
	if shape != nil {
		shape(p)
	}
	s.create(p)
	am := applicationmethod.New(s.db)
	am.PromotionId, am.Type, am.Value, am.TargetType, am.Allocation = p.Id(), "percentage", 500, "items", "each"
	s.create(am)
}

// A promotion this core cannot bound or evaluate is refused with ErrPromotion, never
// applied as though the limit or the type were not there.
func TestPromotionsItCannotEvaluateAreRefused(t *testing.T) {
	s := newShop(t)

	s.promo("BUDGETED", func(p *promotion.Promotion) { p.CampaignId = "camp-1" })
	b := campaignbudget.New(s.db)
	b.CampaignId, b.Type, b.Limit, b.Used = "camp-1", "usage", 100, 100
	s.create(b)

	s.promo("UNBUDGETED", func(p *promotion.Promotion) { p.CampaignId = "camp-2" })
	s.promo("BUYGET", func(p *promotion.Promotion) { p.Type = "buyget" })
	s.promo("STANDARD", func(p *promotion.Promotion) { p.Type = "standard" })
	s.promo("INCLUSIVE", func(p *promotion.Promotion) { p.IsTaxInclusive = true })

	try := func(code string) error {
		in := s.quoteIn(Line{VariantID: s.varA, Quantity: 1})
		in.PromoCodes = []string{code}
		_, err := s.svc.Quote(s.ctx, s.org, in)
		return err
	}
	for _, code := range []string{"BUDGETED", "BUYGET", "INCLUSIVE"} {
		if err := try(code); !errors.Is(err, ErrPromotion) {
			t.Errorf("%s: %v, want ErrPromotion", code, err)
		}
	}
	for _, code := range []string{"STANDARD", "UNBUDGETED"} {
		if err := try(code); err != nil {
			t.Errorf("%s: %v, want it applied", code, err)
		}
	}
}

// One rule-bound price does not make the whole variant unsellable: it is skipped,
// and the unrestricted price is charged. Only when every candidate is rule-bound is
// the variant refused.
func TestRuleBoundPriceIsSkippedNotFatal(t *testing.T) {
	s := newShop(t)
	// A cheaper VIP price in the same market, bound to a customer group.
	s.priceRow(s.varB, "eur", 1500, "")
	rows := []*price.Price{}
	if _, err := price.Query(s.db).Filter("PriceSetId=", s.varB).GetAll(&rows); err != nil {
		t.Fatal(err)
	}
	for _, p := range rows {
		if p.CurrencyCode == "eur" && int64(p.Amount) == 1500 {
			r := pricerule.New(s.db)
			r.PriceId, r.Attribute, r.Operator, r.Value = p.Id(), "customer_group_id", "eq", "vip"
			s.create(r)
		}
	}
	q, err := s.svc.Quote(s.ctx, s.org, s.quoteIn(Line{VariantID: s.varB, Quantity: 1}))
	if err != nil {
		t.Fatalf("a rule-bound price beside an unrestricted one: %v", err)
	}
	if got := q.Lines[0].UnitCents; got != 2500 {
		t.Fatalf("unit = %d, want the unrestricted 2500", got)
	}

	// Rule-bind the base price too: nothing unrestricted remains.
	for _, p := range rows {
		if p.CurrencyCode == "eur" && int64(p.Amount) == 2500 {
			r := pricerule.New(s.db)
			r.PriceId, r.Attribute, r.Operator, r.Value = p.Id(), "region_id", "eq", "x"
			s.create(r)
		}
	}
	if _, err := s.svc.Quote(s.ctx, s.org, s.quoteIn(Line{VariantID: s.varB, Quantity: 1})); !errors.Is(err, ErrNoPrice) {
		t.Fatalf("only rule-bound prices: %v, want ErrNoPrice", err)
	}
}

// An Authorize that is neither a success nor an answered refusal (Stripe's
// "processing") is an unknown outcome: the order stays open and holds its stock,
// nothing is voided, and the same key resumes it.
func TestUnrecognisedAuthorizeStatusIsUnknownNotDeclined(t *testing.T) {
	s := newShop(t)
	s.card.setMode("processing")
	if _, err := s.place("k-processing", s.cart()...); !errors.Is(err, ErrPaymentUnknown) {
		t.Fatalf("a processing authorization: %v, want ErrPaymentUnknown", err)
	}
	if _, reserved := s.stock(s.itemA); reserved != 2 {
		t.Fatalf("reserved = %d, want 2: stock was freed", reserved)
	}
	var rows []*order.Order
	if _, err := order.Query(s.db).GetAll(&rows); err != nil || len(rows) != 1 {
		t.Fatalf("%d orders, %v; want 1", len(rows), err)
	}
	s.card.setMode("")
	o, err := s.place("k-processing", s.cart()...)
	if err != nil || o.PaymentStatus != PayPaid {
		t.Fatalf("the retry: %v %+v", err, o)
	}
}

// A processor that answers "processing" with the intent's id and keeps answering it
// to the same key (Stripe does, for about a day) must not strand the order: the
// handle is recorded, and the resume reads the authorization instead of asking again.
func TestProcessingAuthorizationResumesByReadingIt(t *testing.T) {
	s := newShop(t)
	s.card.setMode("processing-cached")
	if _, err := s.place("k-pi", s.cart()...); !errors.Is(err, ErrPaymentUnknown) {
		t.Fatalf("a processing authorization: %v, want ErrPaymentUnknown", err)
	}

	// Still undecided: still unknown, nothing is authorized again, stock stays held.
	if _, err := s.place("k-pi", s.cart()...); !errors.Is(err, ErrPaymentUnknown) {
		t.Fatalf("still processing: %v, want ErrPaymentUnknown", err)
	}
	if n := s.card.authCount(); n != 1 {
		t.Fatalf("%d authorizations, want 1: a resume asked the processor again", n)
	}
	if _, reserved := s.stock(s.itemA); reserved != 2 {
		t.Fatalf("reserved = %d, want 2", reserved)
	}

	// The intent is now authorized; the processor still replays "processing" to the key.
	s.card.decide("pi_1", true)
	o, err := s.place("k-pi", s.cart()...)
	if err != nil || o.PaymentStatus != PayPaid || o.CapturedCents != 23700 || o.PaymentRef != "pi_1" {
		t.Fatalf("the resume: %v %+v", err, o)
	}
	if n := s.card.authCount(); n != 1 {
		t.Fatalf("%d authorizations, want exactly 1", n)
	}
	if len(s.card.captures) != 1 || s.card.captures[0].ID != "pi_1" || s.card.captures[0].Cents != 23700 {
		t.Fatalf("captures = %+v, want one of pi_1 for 23700", s.card.captures)
	}
	if stocked, reserved := s.stock(s.itemA); stocked != 10 || reserved != 2 {
		t.Fatalf("tees = %d/%d, want 10/2", stocked, reserved)
	}
}

// An authorization the processor says is over (canceled, failed) ends the order as
// a refusal: stock is given back and the order is cancelled.
func TestProcessingAuthorizationThatFailsEndsDeclined(t *testing.T) {
	s := newShop(t)
	s.card.setMode("processing-cached")
	if _, err := s.place("k-pi-over", s.cart()...); !errors.Is(err, ErrPaymentUnknown) {
		t.Fatalf("a processing authorization: %v, want ErrPaymentUnknown", err)
	}
	s.card.decide("pi_1", false)
	if _, err := s.place("k-pi-over", s.cart()...); !errors.Is(err, ErrPaymentDeclined) {
		t.Fatalf("a canceled authorization: %v, want ErrPaymentDeclined", err)
	}
	if _, reserved := s.stock(s.itemA); reserved != 0 {
		t.Fatalf("reserved = %d, want 0: stock was not freed", reserved)
	}
	if len(s.card.captures) != 0 || s.card.authCount() != 1 {
		t.Fatalf("captures %d, authorizations %d", len(s.card.captures), s.card.authCount())
	}
}

// A processor that cannot read an authorization leaves a recorded handle unknown:
// never paid, never refused, and never authorized a second time.
func TestRecordedAuthorizationOfAProcessorThatCannotReadItStaysUnknown(t *testing.T) {
	s := newShop(t)
	s.card.setMode("processing-cached")
	if _, err := s.place("k-pi-blind", s.cart()...); !errors.Is(err, ErrPaymentUnknown) {
		t.Fatalf("a processing authorization: %v", err)
	}
	s.card.decide("pi_1", true)
	s.svc.Processor = noAuthRead{PaymentProcessor: s.card, c: s.card}
	if _, err := s.place("k-pi-blind", s.cart()...); !errors.Is(err, ErrPaymentUnknown) {
		t.Fatalf("a blind resume: %v, want ErrPaymentUnknown", err)
	}
	if s.card.authCount() != 1 || len(s.card.captures) != 0 {
		t.Fatalf("authorizations %d, captures %d", s.card.authCount(), len(s.card.captures))
	}
}

// Refund refuses an unoffered processor before it writes anything: no refund row,
// no pending entry on the order.
func TestRefundRefusesUnofferedProcessorBeforeAnyWrite(t *testing.T) {
	s := newShop(t)
	o := s.mustPlace("k-refund-write", s.cart()...)
	s.svc.Processor = asProcessor{s.card, processor.Adyen}
	if _, err := s.svc.Refund(s.ctx, s.org, RefundIn{OrderID: o.ID, Key: "r1", AmountCents: 100}); !errors.Is(err, ErrProcessorNotOffered) {
		t.Fatalf("Refund: %v, want ErrProcessorNotOffered", err)
	}
	var rows []*refund.Refund
	if _, err := refund.Query(s.db).GetAll(&rows); err != nil || len(rows) != 0 {
		t.Fatalf("%d refund rows written, %v", len(rows), err)
	}
	got, err := s.svc.Get(s.ctx, s.org, o.ID)
	if err != nil || len(got.Refunds) != 0 || got.RefundedCents != 0 {
		t.Fatalf("order changed: %+v, %v", got, err)
	}
	if s.card.refundCalls() != 0 {
		t.Fatal("a refund reached the processor")
	}
}
