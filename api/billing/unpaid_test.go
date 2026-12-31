// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package billing

import (
	"slices"
	"strings"
	"testing"
	"time"

	"hanzo.ai/commerce/billing/tier"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/billinginvoice"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/util/test/ae"
)

// One subscriber of each kind: the list is exactly the paid plans that read free.
func TestUnpaidPlans_ListsWhoReadsFree(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	db := datastore.New(moneyOrg("unpaid").Namespaced(ctx))

	// Backed: a card sale with its paid invoice, a gift, a free plan, a canceled row.
	seedPaidSub(t, db, "unpaid/card-paid", "max", "square")
	seedSub(t, db, "unpaid/gift", "dev", subscription.Active, "manual_gift", "")
	seedSub(t, db, "unpaid/free", "developer", subscription.Active, "internal", "")
	seedSub(t, db, "unpaid/canceled", "max", subscription.Canceled, "square", "")
	// Unbacked: provider-managed, manual, import, and a card sale whose invoice is open.
	seedSub(t, db, "unpaid/provider", "max", subscription.Active, "square", "")
	seedSub(t, db, "unpaid/manual", "max", subscription.Active, "internal", "")
	seedSub(t, db, "unpaid/import", "max", subscription.Active, "", "")
	open := seedPaidSub(t, db, "unpaid/card-open", "max", "square")
	invs := make([]*billinginvoice.BillingInvoice, 0)
	if _, err := billinginvoice.Query(db).Filter("SubscriptionId=", open.Id()).GetAll(&invs); err != nil || len(invs) != 1 {
		t.Fatalf("invoices of the open sale: %d %v", len(invs), err)
	}
	inv := billinginvoice.New(db)
	if err := inv.GetById(invs[0].Id()); err != nil {
		t.Fatal(err)
	}
	inv.Status = billinginvoice.Open
	if err := inv.Update(); err != nil {
		t.Fatal(err)
	}

	// Seats of a team whose invoice is open, and of one that paid; a trial longer
	// than any commerce sold.
	team(t, db, "unpaid/team-paid", billinginvoice.Paid, "unpaid/seat-paid")
	late := team(t, db, "unpaid/team-late", billinginvoice.Open, "unpaid/seat-late")
	long := subscription.New(db)
	long.UserId, long.Status, long.PlanId, long.Plan.Slug = "unpaid/long-trial", subscription.Trialing, "max", "max"
	long.TrialStart = time.Now().Add(-24 * time.Hour)
	long.TrialEnd = long.TrialStart.AddDate(0, 3, 0)
	if err := long.Create(); err != nil {
		t.Fatal(err)
	}

	rows, err := unpaidIn(db, "unpaid")
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	last, why := map[string]string{}, map[string]string{}
	for _, r := range rows {
		listed = append(listed, r.UserId)
		last[r.UserId] = r.LastInvoice
		why[r.UserId] = r.Why
		if r.Org != "unpaid" || r.Subscription == "" || r.Why == "" {
			t.Errorf("row = %+v", r)
		}
	}
	slices.Sort(listed)
	want := []string{"unpaid/card-open", "unpaid/import", "unpaid/long-trial", "unpaid/manual",
		"unpaid/provider", "unpaid/seat-late", "unpaid/team-late"}
	if !slices.Equal(listed, want) {
		t.Fatalf("listed %v, want %v", listed, want)
	}
	if last["unpaid/card-open"] != string(billinginvoice.Open) || last["unpaid/manual"] != "none" {
		t.Errorf("last invoices = %v", last)
	}
	if why["unpaid/long-trial"] != "trial longer than 31 days" || !strings.Contains(why["unpaid/seat-late"], late.Id()) {
		t.Errorf("reasons = %v", why)
	}
	// The list is what the tier reads.
	for _, user := range append([]string{"unpaid/card-paid", "unpaid/gift", "unpaid/team-paid", "unpaid/seat-paid"}, want...) {
		got, err := deriveTier(db, user, false)
		if err != nil {
			t.Fatal(err)
		}
		if free := got == tier.Free; free != slices.Contains(want, user) {
			t.Errorf("%s: tier %q does not agree with the list", user, got)
		}
	}
}
