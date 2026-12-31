// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package billing

import (
	"testing"

	"hanzo.ai/commerce/billing/tier"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/billinginvoice"
	"hanzo.ai/commerce/models/subscription"
)

// must is the answer of a read a test expects to succeed.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// team opens a team for owner with its period's invoice in status, and a seat for
// each member, as a sale does.
func team(t *testing.T, db *datastore.Datastore, owner string, status billinginvoice.Status, members ...string) *subscription.Subscription {
	t.Helper()
	s := seedPaidSub(t, db, owner, "team", "square")
	// A sold row holds its plan with an id, which its view reads.
	s.Plan = *childSnapshotPlan(db, "team")
	s.Plan.Id()
	if err := s.Update(); err != nil {
		t.Fatal(err)
	}
	setInvoice(t, db, s, status)
	// Every member has a seat paid for, on the row and on the invoice.
	s.Quantity = max(len(members), 2)
	if err := s.Update(); err != nil {
		t.Fatal(err)
	}
	inv := billinginvoice.New(db)
	if err := inv.GetById(s.CurrentInvoiceId); err != nil {
		t.Fatal(err)
	}
	inv.LineItems[0].Quantity = int64(s.Quantity)
	if err := inv.Update(); err != nil {
		t.Fatal(err)
	}
	provisionMembers(db, s, "team", childSnapshotPlan(db, "team"), members)
	return s
}

// setInvoice moves the invoice of s's period to status.
func setInvoice(t *testing.T, db *datastore.Datastore, s *subscription.Subscription, status billinginvoice.Status) {
	t.Helper()
	inv := billinginvoice.New(db)
	if err := inv.GetById(s.CurrentInvoiceId); err != nil {
		t.Fatal(err)
	}
	inv.Status = status
	if err := inv.Update(); err != nil {
		t.Fatal(err)
	}
}

// seatOfMember is member's bundle row under parent.
func seatOfMember(t *testing.T, db *datastore.Datastore, member string, parent *subscription.Subscription) *subscription.Subscription {
	t.Helper()
	subs, err := userSubscriptions(db, member, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range subs {
		if id, _ := s.Metadata["bundleParent"].(string); id == parent.Id() {
			row := subscription.New(db)
			if err := row.GetById(s.Id()); err != nil {
				t.Fatal(err)
			}
			return row
		}
	}
	t.Fatalf("%s holds no seat of %s", member, parent.Id())
	return nil
}

func reads(t *testing.T, db *datastore.Datastore, user string, want tier.Name) {
	t.Helper()
	got, err := deriveTier(db, user, false)
	if err != nil {
		t.Fatalf("%s: %v", user, err)
	}
	if got != want {
		t.Errorf("%s reads %q, want %q", user, got, want)
	}
}
