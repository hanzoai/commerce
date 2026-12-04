package billing

import (
	"context"
	"testing"

	"hanzo.ai/commerce/api/promo"
	"hanzo.ai/commerce/billing/creditledger"
	"hanzo.ai/commerce/models/cryptopaymentintent"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/types"
)

type spyLedger struct {
	creditledger.CreditLedger
	credits []creditledger.CreditInput
}

func (s *spyLedger) Credit(_ context.Context, in creditledger.CreditInput) (string, int64, error) {
	s.credits = append(s.credits, in)
	return "qa-credit-1", in.AmountCents, nil
}

func TestQuoteCouponForCaller_ILOVEHANZO(t *testing.T) {
	plans := []PlanView{
		{staticPlan: staticPlan{Slug: "free", Price: 0}},
		{staticPlan: staticPlan{Slug: "unlimited", Price: 99500}},
		{staticPlan: staticPlan{Slug: "enterprise", Price: 0, ContactSales: true}},
	}

	// Non-allowlisted / signed-out callers get CouponUnknown.
	denied := QuoteCouponForCaller(context.Background(), plans, "ILOVEHANZO", "hanzo/random-buyer", "random@gmail.com")
	for _, r := range denied {
		if r.CouponError != promo.CouponUnknown {
			t.Fatalf("plan %s: expected %q for non-allowlisted caller, got %q", r.Slug, promo.CouponUnknown, r.CouponError)
		}
		if r.CouponFirstCents != 0 || r.CouponTestMode {
			t.Fatalf("plan %s: non-allowlisted caller must not receive quote", r.Slug)
		}
	}

	// Allowlisted QA caller gets $1.00 on every paid plan.
	quoted := QuoteCouponForCaller(context.Background(), plans, "ilovehanzo", "hanzo/marymaryjane318")
	if quoted[0].CouponError != promo.CouponNotApplicable {
		t.Fatalf("free plan should be not_applicable, got %q", quoted[0].CouponError)
	}
	if quoted[1].CouponCode != promo.TestModeCoupon || quoted[1].CouponFirstCents != 100 || !quoted[1].CouponTestMode {
		t.Fatalf("unlimited plan expected $1.00 test-mode quote, got %+v", quoted[1])
	}
	if quoted[2].CouponError != promo.CouponNotApplicable {
		t.Fatalf("contact-sales plan should be not_applicable, got %q", quoted[2].CouponError)
	}
}

func TestSettleTestModeSale_HardCapAndNoSubscription(t *testing.T) {
	prev := creditledger.Get()
	spy := &spyLedger{}
	creditledger.Set(spy)
	t.Cleanup(func() { creditledger.Set(prev) })

	org := &organization.Organization{Name: "hanzo"}
	sale := &Sale{
		SubscriptionID: "should-be-cleared",
		PlanID:         "unlimited",
		AmountCents:    99500, // even if an oversized charge reached settle, credit caps at 100c
		Currency:       "usd",
		Coupon:         promo.TestModeCoupon,
	}
	out, err := settleTestModeSale(context.Background(), org, SubscribeIn{Subject: "hanzo/marymaryjane318"}, nil, sale, "pay_test_1")
	if err != nil {
		t.Fatalf("settleTestModeSale returned error: %v", err)
	}
	if out.Sub != nil || out.Sale.SubscriptionID != "" {
		t.Fatalf("test-mode sale must never activate a subscription, got sub=%v id=%q", out.Sub, out.Sale.SubscriptionID)
	}
	if !out.Sale.TestMode || out.Sale.BalanceCents != 100 {
		t.Fatalf("expected TestMode=true and BalanceCents=100, got %+v", out.Sale)
	}
	if len(spy.credits) != 1 || spy.credits[0].AmountCents != 100 || !spy.credits[0].Test || spy.credits[0].Cash || spy.credits[0].Tag != "qa-test-mode" {
		t.Fatalf("unexpected ledger credit: %+v", spy.credits)
	}
}

func TestActivateCryptoPlan_SkipsTestMode(t *testing.T) {
	intent := &cryptopaymentintent.CryptoPaymentIntent{
		Amount: 100,
		Metadata: types.Map{
			"planId":      "unlimited",
			"coupon":      promo.TestModeCoupon,
			"testMode":    true,
			"chargeCents": int64(100),
		},
	}
	subID, consumed, err := activateCryptoPlan(context.Background(), "hanzo", "hanzo/marymaryjane318", intent, 5000, "0xdeadbeef")
	if err != nil || subID != "" || consumed != 0 {
		t.Fatalf("test-mode crypto deposit must never activate a plan, got subID=%q consumed=%d err=%v", subID, consumed, err)
	}
}
