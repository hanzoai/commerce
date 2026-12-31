// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package billing

import (
	"testing"

	"hanzo.ai/commerce/billing/tier"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/billinginvoice"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/util/test/ae"
)

func TestSeatFollowsTheOwnersPayment(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	db := datastore.New(moneyOrg("seats").Namespaced(ctx))

	team(t, db, "seats/owner", billinginvoice.Paid, "seats/a")
	reads(t, db, "seats/owner", tier.Pro)
	reads(t, db, "seats/a", tier.Pro)

	late := team(t, db, "seats/late", billinginvoice.Open, "seats/b")
	reads(t, db, "seats/late", tier.Free)
	reads(t, db, "seats/b", tier.Free)
	setInvoice(t, db, late, billinginvoice.Paid)
	reads(t, db, "seats/b", tier.Pro)
}

func TestSeatEndsWithTheOwnersPlan(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	db := datastore.New(moneyOrg("seatsend").Namespaced(ctx))

	s := team(t, db, "seatsend/owner", billinginvoice.Paid, "seatsend/a")
	s.Status = subscription.Canceled
	if err := s.Update(); err != nil {
		t.Fatal(err)
	}
	reads(t, db, "seatsend/a", tier.Free)
}

func TestARemovedSeatReadsFree(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	db := datastore.New(moneyOrg("removed").Namespaced(ctx))

	s := team(t, db, "removed/owner", billinginvoice.Paid, "removed/a", "removed/b")
	a := seatOfMember(t, db, "removed/a", s)
	a.Status = subscription.Canceled
	if err := a.Update(); err != nil {
		t.Fatal(err)
	}
	if err := seatOfMember(t, db, "removed/b", s).Delete(); err != nil {
		t.Fatal(err)
	}
	reads(t, db, "removed/a", tier.Free)
	reads(t, db, "removed/b", tier.Free)
}

// A seat moved to another team follows that team's payment, whether the row on
// the team it left was canceled or that team stopped paying.
func TestAMovedSeatFollowsItsNewTeam(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	db := datastore.New(moneyOrg("moved").Namespaced(ctx))

	from := team(t, db, "moved/from", billinginvoice.Paid, "moved/a", "moved/b")
	a := seatOfMember(t, db, "moved/a", from)
	a.Status = subscription.Canceled
	if err := a.Update(); err != nil {
		t.Fatal(err)
	}
	to := team(t, db, "moved/to", billinginvoice.Open, "moved/a")
	reads(t, db, "moved/a", tier.Free)
	setInvoice(t, db, to, billinginvoice.Paid)
	reads(t, db, "moved/a", tier.Pro)

	setInvoice(t, db, from, billinginvoice.Open)
	provisionMembers(db, to, "team", childSnapshotPlan(db, "team"), []string{"moved/b"})
	reads(t, db, "moved/b", tier.Pro)
}

// A bundle row names a parent; it confers only what that parent's plan carries.
func TestABundleRowConfersOnlyWhatItsParentCarries(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	db := datastore.New(moneyOrg("claim").Namespaced(ctx))

	parent := seedPaidSub(t, db, "claim/owner", "max", "square")
	for user, id := range map[string]string{"claim/owner": parent.Id(), "claim/x": "no-such-row", "claim/y": ""} {
		s := subscription.New(db)
		s.UserId, s.Status, s.ProviderType = user, subscription.Active, "bundle"
		s.PlanId, s.Plan.Slug = "enterprise", "enterprise"
		s.Metadata = map[string]interface{}{"bundleParent": id}
		if err := s.Create(); err != nil {
			t.Fatal(err)
		}
	}
	reads(t, db, "claim/owner", tier.Pro)
	reads(t, db, "claim/x", tier.Free)
	reads(t, db, "claim/y", tier.Free)
	if !Reserved("bundle") {
		t.Error("a merchant's subscription body can name the bundle provider")
	}
}
