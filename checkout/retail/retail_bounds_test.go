// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package retail

import (
	"context"
	"errors"
	"testing"

	"github.com/hanzoai/commerce/models/applicationmethod"
	"github.com/hanzoai/commerce/models/campaignbudget"
	"github.com/hanzoai/commerce/models/order"
	"github.com/hanzoai/commerce/models/price"
	"github.com/hanzoai/commerce/models/pricerule"
	"github.com/hanzoai/commerce/models/promotion"
	"github.com/hanzoai/commerce/payment/processor"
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

func (r readerOnly) Captured(ctx context.Context, id string) (bool, error) {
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
		if got := offered(tc.p); got != tc.want {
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
