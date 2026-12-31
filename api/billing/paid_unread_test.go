// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package billing

import (
	"errors"
	"testing"

	"hanzo.ai/commerce/datastore"
	dbpkg "hanzo.ai/commerce/db"
	"hanzo.ai/commerce/models/billinginvoice"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/util/test/ae"
)

// invoicesDown is the store with its invoices unreadable.
type invoicesDown struct{ dbpkg.DB }

func (d invoicesDown) Query(kind string) dbpkg.Query {
	if kind == "billing-invoice" {
		return downQuery{d.DB.Query(kind)}
	}
	return d.DB.Query(kind)
}

// "Could not find out" is an error to every reader, never the free tier.
func TestAnInvoiceThatCannotBeReadIsNotFree(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	org := moneyOrg("unread")
	db := datastore.New(org.Namespaced(ctx))
	s := team(t, db, "unread/owner", billinginvoice.Paid, "unread/a")

	up := datastore.New(ctx).DB()
	datastore.SetDefaultDB(invoicesDown{up})
	defer datastore.SetDefaultDB(up)
	down := datastore.New(org.Namespaced(ctx))

	for _, user := range []string{"unread/owner", "unread/a"} {
		if got, err := deriveTier(down, user, false); !errors.Is(err, errReadLost) {
			t.Errorf("deriveTier(%s) = %q, %v; want the read's error", user, got, err)
		}
		if view, err := ReadTier(ctx, org, user); !errors.Is(err, errReadLost) {
			t.Errorf("ReadTier(%s) = %+v, %v; want the read's error", user, view, err)
		}
	}
	if _, err := Subscriptions(ctx, org, "unread/owner", ""); !errors.Is(err, errReadLost) {
		t.Errorf("Subscriptions: %v, want the read's error", err)
	}

	// A failed payment is not recorded as a lapse while the other invoices of the
	// period cannot be read.
	err := revokeFailedInvoice(ctx, down, nil, s.CurrentInvoiceId, "pay_seed_unread/owner", failure())
	if !errors.Is(err, errReadLost) {
		t.Errorf("revokeFailedInvoice: %v, want the read's error", err)
	}
	row := subscription.New(db)
	if err := row.GetById(s.Id()); err != nil {
		t.Fatal(err)
	}
	if row.Status != subscription.Active {
		t.Errorf("the subscription was recorded %q over an invoice read that failed", row.Status)
	}
}

func failure() *processor.WebhookEvent {
	return &processor.WebhookEvent{ID: "evt", Type: "payment.failed", Data: map[string]interface{}{}}
}
