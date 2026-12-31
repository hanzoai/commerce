// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package billing

import (
	"context"
	"fmt"
	"time"

	"hanzo.ai/commerce/billing/engine"
	"hanzo.ai/commerce/billing/tier"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/subscription"
)

// Unpaid is a live paid plan that confers the free tier because nothing paid
// backs it.
type Unpaid struct {
	Org          string    `json:"org"`
	UserId       string    `json:"userId"`
	Subscription string    `json:"subscriptionId"`
	Plan         string    `json:"plan"`
	Started      time.Time `json:"started"`
	PeriodStart  time.Time `json:"periodStart"`
	PeriodEnd    time.Time `json:"periodEnd"`
	// How the row was made: its type, the provider collecting it, and the
	// source and collection it was recorded with.
	Type       string `json:"type"`
	Provider   string `json:"provider"`
	Source     string `json:"source,omitempty"`
	Collection string `json:"collection,omitempty"`
	// The newest invoice of the row, "none" when it has none.
	LastInvoice string    `json:"lastInvoice"`
	LastPaidAt  time.Time `json:"lastPaidAt,omitzero"`
	Test        bool      `json:"test,omitempty"`
	// Why it reads free.
	Why string `json:"why"`
}

// Stores is where an organization's subscriptions are read: the shared store's
// namespace of it, and its own store when it has one.
type Stores func(ctx context.Context, org string) ([]*datastore.Datastore, error)

// UnpaidPlans lists the subscriptions of orgs that rowTier reads as free for want
// of payment. It only reads. A store or row that cannot be read fails the run: a
// short list would pass for a clean one.
func UnpaidPlans(ctx context.Context, orgs []string, stores Stores) ([]Unpaid, error) {
	out := make([]Unpaid, 0)
	for _, org := range orgs {
		dbs, err := stores(ctx, org)
		if err != nil {
			return nil, fmt.Errorf("organization %s: %w", org, err)
		}
		for _, db := range dbs {
			rows, err := unpaidIn(db, org)
			if err != nil {
				return nil, fmt.Errorf("organization %s: %w", org, err)
			}
			out = append(out, rows...)
		}
	}
	return out, nil
}

// unpaidIn is UnpaidPlans for one organization in one store. Which rows read
// free is rowTier's answer, the one the service gives; only the reason is told
// here.
func unpaidIn(db *datastore.Datastore, org string) ([]Unpaid, error) {
	subs := make([]*subscription.Subscription, 0)
	if _, err := subscription.Query(db).GetAll(&subs); err != nil {
		return nil, fmt.Errorf("list subscriptions: %w", err)
	}
	out := make([]Unpaid, 0)
	now := time.Now()
	for _, s := range subs {
		if (s.Status != subscription.Active && s.Status != subscription.Trialing) || engine.Over(s, now) || !owesPayment(s) {
			continue
		}
		// A plan that confers no tier however it is paid is not the payment rule's.
		if s.Status == subscription.Active && !isSeat(s) && activeTier(s) == tier.Free {
			continue
		}
		read, err := rowTier(db, s)
		if err != nil {
			return nil, err
		}
		if read != tier.Free {
			continue
		}
		invs, err := invoicesOf(db, s)
		if err != nil {
			return nil, err
		}
		source, _ := s.Metadata["source"].(string)
		collection, _ := s.Metadata["collection"].(string)
		row := Unpaid{
			Org: org, UserId: s.UserId, Subscription: s.Id(), Plan: subscriptionSlug(s),
			Started: s.Start, PeriodStart: s.PeriodStart, PeriodEnd: s.PeriodEnd,
			Type: string(s.Type), Provider: s.ProviderType, Source: source, Collection: collection,
			LastInvoice: "none", Test: s.Test,
		}
		if row.Started.IsZero() {
			row.Started = s.CreatedAt
		}
		var newest time.Time
		for _, inv := range invs {
			if inv.CreatedAt.Before(newest) {
				continue
			}
			newest, row.LastInvoice, row.LastPaidAt = inv.CreatedAt, string(inv.Status), inv.PaidAt
		}
		row.Why = whyFree(s, row.LastInvoice, now)
		out = append(out, row)
	}
	return out, nil
}

// whyFree names, for a person, why a row rowTier reads as free does.
func whyFree(s *subscription.Subscription, lastInvoice string, now time.Time) string {
	switch {
	case isSeat(s):
		parent, _ := s.Metadata["bundleParent"].(string)
		if parent == "" {
			return "seat that names no paying subscription"
		}
		return "seat of subscription " + parent + ", which does not pay for it"
	case s.Status == subscription.Trialing && s.TrialStart.IsZero():
		return "trial with no start date"
	case s.Status == subscription.Trialing && !s.TrialEnd.After(now):
		return "trial has ended"
	case s.Status == subscription.Trialing:
		return "trial longer than 31 days"
	case lastInvoice != "none":
		return "no paid invoice for the period it holds"
	case s.Type == subscription.External:
		return "imported or recorded by hand, with no paid invoice"
	}
	return "no invoice at all: opened by hand, imported, or collected by a provider"
}
