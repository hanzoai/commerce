// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package billing

import (
	"testing"
	"time"

	"hanzo.ai/commerce/billing/engine"
	"hanzo.ai/commerce/billing/tier"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/billinginvoice"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/util/test/ae"
)

// A period discounted to nothing is settled: the engine's own invoice for it.
func TestAPeriodDiscountedInFullIsPaid(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	db := datastore.New(moneyOrg("comped").Namespaced(ctx))

	s := subscription.New(db)
	s.UserId, s.Status, s.ProviderType = "comped/a", subscription.Active, "square"
	s.PlanId, s.Plan.Slug, s.Plan.Price = "max", "max", 2000
	s.PeriodStart = time.Now().UTC().Add(-time.Hour)
	s.PeriodEnd = s.PeriodStart.AddDate(0, 1, 0)
	s.DiscountPercent, s.DiscountName = 100, "launch"
	if err := s.Create(); err != nil {
		t.Fatal(err)
	}
	inv, err := engine.CreatePaidFirstInvoice(db, s, "balance", "")
	if err != nil {
		t.Fatal(err)
	}
	if inv.Status != billinginvoice.Paid || inv.AmountDue != 0 || inv.AmountPaid != 0 || inv.Discount != 2000 {
		t.Fatalf("invoice status=%s due=%d paid=%d discount=%d", inv.Status, inv.AmountDue, inv.AmountPaid, inv.Discount)
	}
	reads(t, db, "comped/a", tier.Pro)
}

func TestAZeroInvoiceCountsOnlyWhenSettledByWhatCoversIt(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	db := datastore.New(moneyOrg("zero").Namespaced(ctx))

	for user, c := range map[string]struct {
		status                          billinginvoice.Status
		subtotal, discount, credit, due int64
		want                            tier.Name
	}{
		"zero/discount":      {billinginvoice.Paid, 1000, 1000, 0, 0, tier.Pro},
		"zero/credit":        {billinginvoice.Paid, 1000, 0, 1000, 0, tier.Pro},
		"zero/both":          {billinginvoice.Paid, 1000, 400, 600, 0, tier.Pro},
		"zero/open":          {billinginvoice.Open, 1000, 1000, 0, 0, tier.Free},
		"zero/void":          {billinginvoice.Void, 1000, 1000, 0, 0, tier.Free},
		"zero/nothing":       {billinginvoice.Paid, 1000, 0, 0, 0, tier.Free},
		"zero/partly":        {billinginvoice.Paid, 1000, 400, 0, 0, tier.Free},
		"zero/still-owed":    {billinginvoice.Paid, 1000, 400, 0, 600, tier.Free},
		"zero/empty-invoice": {billinginvoice.Paid, 0, 0, 0, 0, tier.Free},
	} {
		s := seedPaidSub(t, db, user, "max", "square")
		inv := billinginvoice.New(db)
		if err := inv.GetById(s.CurrentInvoiceId); err != nil {
			t.Fatal(err)
		}
		inv.Status, inv.AmountPaid = c.status, 0
		inv.Subtotal, inv.Discount, inv.CreditApplied, inv.AmountDue = c.subtotal, c.discount, c.credit, c.due
		if err := inv.Update(); err != nil {
			t.Fatal(err)
		}
		reads(t, db, user, c.want)
	}
}

// A lifetime plan discounted in full stands as a paid one does.
func TestAOneTimePlanDiscountedInFullIsPaid(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	db := datastore.New(moneyOrg("lifetime").Namespaced(ctx))

	s := seedPaidSub(t, db, "lifetime/a", "max", "square")
	inv := billinginvoice.New(db)
	if err := inv.GetById(s.CurrentInvoiceId); err != nil {
		t.Fatal(err)
	}
	inv.AmountDue, inv.AmountPaid, inv.Subtotal, inv.Discount = 0, 0, 1000, 1000
	if err := inv.Update(); err != nil {
		t.Fatal(err)
	}
	if !must(OneTimeInvoicePaid(db, s)) {
		t.Error("a one-time invoice settled at zero reads unpaid")
	}
	inv.Status = billinginvoice.Open
	if err := inv.Update(); err != nil {
		t.Fatal(err)
	}
	if must(OneTimeInvoicePaid(db, s)) {
		t.Error("an open one-time invoice at zero reads paid")
	}
}
