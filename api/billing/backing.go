// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package billing

// Whether a plan has been paid for. Every answer here is three-valued: paid, not
// paid, or an error when it could not be found out. An error is never read as not
// paid: callers return it, so a store that fails downgrades nobody.

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"hanzo.ai/commerce/billing/tier"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/billinginvoice"
	"hanzo.ai/commerce/models/paymentorg"
	"hanzo.ai/commerce/models/subscription"
	types "hanzo.ai/commerce/types"
)

// seatProvider marks a row minted beside the subscription that pays for it: a
// team member's seat, or a plan bundled with the one bought. It has no invoice
// of its own.
const seatProvider = "bundle"

// isSeat reports whether commerce minted s as a seat: its provider is commerce's
// own spelling, exactly. A row spelled another way is an ordinary subscription,
// which needs its own payment.
func isSeat(s *subscription.Subscription) bool {
	return s.ProviderType == seatProvider
}

// seated reports whether the member seat s is one of the seats parent has paid
// for in the period in hand. It is decided here, at the read, over every live
// seat of parent: however many rows exist, no more members read the plan than
// seats are paid for. The oldest rows hold the seats.
func seated(db *datastore.Datastore, parent, s *subscription.Subscription) (bool, error) {
	paid := parent.Seats()
	pay, err := periodPaid(db, parent)
	if err != nil {
		return false, err
	}
	if pay.seats > 0 {
		paid = min(paid, pay.seats)
	}
	seats, err := memberSeats(db, parent)
	if err != nil {
		return false, err
	}
	var held []string
	for _, seat := range seats {
		if len(held) == paid {
			break
		}
		if !slices.Contains(held, seat.UserId) {
			held = append(held, seat.UserId)
		}
	}
	return slices.Contains(held, s.UserId), nil
}

// memberSeats is every live member's seat of parent, oldest first.
func memberSeats(db *datastore.Datastore, parent *subscription.Subscription) ([]*subscription.Subscription, error) {
	rows := make([]*subscription.Subscription, 0)
	if _, err := subscription.Query(db).Filter("ProviderType=", seatProvider).GetAll(&rows); err != nil {
		return nil, fmt.Errorf("seats of subscription %s: %w", parent.Id(), err)
	}
	rows = slices.DeleteFunc(rows, func(r *subscription.Subscription) bool {
		id, _ := r.Metadata["bundleParent"].(string)
		return id != parent.Id() || r.UserId == parent.UserId ||
			(r.Status != subscription.Active && r.Status != subscription.Trialing)
	})
	slices.SortFunc(rows, func(a, b *subscription.Subscription) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.Id(), b.Id()))
	})
	return rows, nil
}

// payerOfSeat is the subscription a seat names as the one that pays for it, nil
// when it names none, or one that is gone or is itself a seat.
func payerOfSeat(db *datastore.Datastore, s *subscription.Subscription) (*subscription.Subscription, error) {
	id, _ := s.Metadata["bundleParent"].(string)
	if id == "" {
		return nil, nil
	}
	parent := subscription.New(db)
	if err := parent.GetById(id); errors.Is(err, datastore.ErrNoSuchEntity) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("subscription %s paying for seat %s: %w", id, s.Id(), err)
	}
	if isSeat(parent) {
		return nil, nil
	}
	return parent, nil
}

// carries reports whether the plan of parent is what the row s confers: any plan
// for a member's seat, which reads the parent's; for a row of the buyer's own,
// only a plan the parent's bundle names.
func carries(parent, s *subscription.Subscription) bool {
	if s.UserId != parent.UserId {
		return true
	}
	slug := subscriptionSlug(s)
	return slices.Contains(bundledPlansForSlug(subscriptionSlug(parent)), slug)
}

// seatTier is the tier a seat confers: the parent's for a member, and for a plan
// bundled with the buyer's own, that plan's. Free unless the parent's own
// payment stands, so no seat is read from an invoice of its own.
func seatTier(db *datastore.Datastore, s *subscription.Subscription) (tier.Name, error) {
	parent, err := payerOfSeat(db, s)
	if err != nil || parent == nil || !carries(parent, s) {
		return tier.Free, err
	}
	paid, err := rowTier(db, parent)
	if err != nil || paid == tier.Free {
		return tier.Free, err
	}
	if s.UserId != parent.UserId {
		ok, err := seated(db, parent, s)
		if err != nil || !ok {
			return tier.Free, err
		}
		return paid, nil
	}
	if parent.Status == subscription.Trialing {
		return paid, nil
	}
	return activeTier(s), nil
}

// owesPayment reports whether s is a plan a payment must back: priced on its own
// row, or a paid rung of the catalog.
func owesPayment(s *subscription.Subscription) bool {
	return paidRow(s) || paidTier(subscriptionSlug(s))
}

// settledAtZero reports whether a Paid invoice of s asked for nothing because a
// discount or credit commerce's billing granted covered all of it. One still open
// at zero is not settled, and one that billed nothing pays for nothing.
//
// An org's owner can raise an invoice against their own subscription and discount
// it to nothing, so the invoice alone proves no grant. Only commerce's billing
// writes what does: a billing period on an invoice, and a discount of the whole
// price on the subscription (a promo or a coupon).
func settledAtZero(inv *billinginvoice.BillingInvoice, s *subscription.Subscription) bool {
	covered := inv.Discount + inv.CreditApplied
	if inv.AmountPaid != 0 || inv.AmountDue != 0 || covered <= 0 || covered < inv.Subtotal+inv.Tax {
		return false
	}
	return !inv.PeriodStart.IsZero() || s.DiscountPercent >= 100 || s.CouponPercent >= 100
}

// invoicesOf is every invoice of the subscription.
func invoicesOf(db *datastore.Datastore, s *subscription.Subscription) ([]*billinginvoice.BillingInvoice, error) {
	invs := make([]*billinginvoice.BillingInvoice, 0)
	if _, err := billinginvoice.Query(db).Filter("SubscriptionId=", s.Id()).GetAll(&invs); err != nil {
		return nil, fmt.Errorf("invoices of subscription %s: %w", s.Id(), err)
	}
	return invs, nil
}

// refundedOf is what refunds have taken of inv. An order paid by wire holds its
// starting balance on its invoice, so it is read from the payment's record; known
// is false when nothing recorded that payment.
func refundedOf(inv *billinginvoice.BillingInvoice) (gone int64, known bool, err error) {
	if _, ok := orderOf(inv); !ok {
		return inv.Refunded(), true, nil
	}
	po, found, err := paymentorg.Get(inv.PaymentRef)
	if err != nil {
		return 0, false, fmt.Errorf("payment record of invoice %s: %w", inv.Id(), err)
	}
	if !found {
		return 0, false, nil
	}
	return refunded(inv, po), true, nil
}

// paidCurrentInvoice reports whether s has a Paid, undisputed, not-fully-refunded
// BillingInvoice covering its held billing period.
func paidCurrentInvoice(db *datastore.Datastore, s *subscription.Subscription) (bool, error) {
	if db == nil || s == nil || s.Id() == "" {
		return false, nil
	}
	invs, err := invoicesOf(db, s)
	if err != nil {
		return false, err
	}
	for _, inv := range invs {
		if inv == nil || inv.Status != billinginvoice.Paid || !paysPeriod(inv, s) || inv.Disputed() {
			continue
		}
		if inv.AmountPaid <= 0 && !settledAtZero(inv, s) {
			continue
		}
		if inv.AmountPaid > 0 {
			gone, known, err := refundedOf(inv)
			if err != nil {
				return false, err
			}
			if !known || gone >= inv.AmountPaid {
				continue
			}
		}
		return true, nil
	}
	return false, nil
}

// subscriptionHasPaidBacking reports whether an active subscription has real paid
// settlement for its current period, rather than trusting ProviderType or a bare
// invoice id string alone. Preserves free ($0) plans, staff manual_gift grants,
// SuperAdmin external records (collection=="external"), and active approved NetTerms
// order-invoice subscriptions (source=="subscribe/invoice") while open/paid.
func subscriptionHasPaidBacking(db *datastore.Datastore, s *subscription.Subscription) (bool, error) {
	if db == nil || s == nil {
		return false, nil
	}
	if !paidRow(s) && !paidTier(subscriptionSlug(s)) {
		return subscriptionPaymentBacked(s), nil
	}
	if strings.EqualFold(strings.TrimSpace(s.ProviderType), giftProvider) {
		return true, nil
	}
	if s.Type == subscription.External {
		if col, _ := s.Metadata["collection"].(string); col == collectionExternal {
			pay, err := periodPaid(db, s)
			return pay.settled != "", err
		}
		if src, _ := s.Metadata["source"].(string); src == "subscribe/invoice" && strings.TrimSpace(s.CurrentInvoiceId) != "" {
			inv := billinginvoice.New(db)
			if err := inv.GetById(s.CurrentInvoiceId); errors.Is(err, datastore.ErrNoSuchEntity) {
				return false, nil
			} else if err != nil {
				return false, fmt.Errorf("invoice %s of subscription %s: %w", s.CurrentInvoiceId, s.Id(), err)
			}
			if inv.Status == billinginvoice.Void || inv.Status == billinginvoice.Uncollectible || inv.Disputed() {
				return false, nil
			}
			if inv.Status == billinginvoice.Open {
				return true, nil
			}
			return paidCurrentInvoice(db, s)
		}
		return false, nil
	}
	if s.Plan.Interval == types.OneTime {
		return OneTimeInvoicePaid(db, s)
	}
	return paidCurrentInvoice(db, s)
}

// OneTimeInvoicePaid is the entitlement authority for a one-time purchase. The
// subscription row records who bought; only its paid invoice says whether money
// still stands. Cloud uses this same predicate so a refund or dispute cannot
// leave a lifetime grant active. A missing invoice grants nothing; an unread one
// is an error.
func OneTimeInvoicePaid(db *datastore.Datastore, s *subscription.Subscription) (bool, error) {
	var invoices []*billinginvoice.BillingInvoice
	if _, err := billinginvoice.Query(db).
		Filter("SubscriptionId=", s.Id()).
		Filter("UserId=", s.UserId).
		GetAll(&invoices); err != nil {
		return false, fmt.Errorf("invoices of subscription %s: %w", s.Id(), err)
	}
	paid := false
	for _, inv := range invoices {
		if inv == nil || inv.Status != billinginvoice.Paid {
			continue
		}
		// A sale refunded in full, or disputed, stays so whatever later invoices say.
		if inv.Disputed() || (inv.AmountPaid > 0 && inv.Refunded() >= inv.AmountPaid) {
			return false, nil
		}
		paid = paid || inv.AmountPaid > 0 || settledAtZero(inv, s)
	}
	return paid, nil
}

// periodPayment is how a subscription's period in hand was paid, and for what.
type periodPayment struct {
	settled string         // Subscription.Settled
	seats   int            // Subscription.Seats
	charged int64          // Subscription.ChargedCents
	by      map[string]int // the seats each seat type's plan line charged, by plan
}

// periodPaid is how the subscription's period in hand was paid: from that period's
// paid invoice — its settlement method, the seats its plan line charged, and its plan
// fee after discount less what was refunded — or, for a plan recorded as collected
// outside commerce with no invoice, "external:<processor>" with the seats and the
// price recorded with the period. A period unpaid, unknown, refunded in full or
// disputed answers the zero value; one that could not be read, an error. An order paid by wire holds its starting
// balance on its invoice, so what refunds took of that balance counts toward
// refunded in full (refunded).
func periodPaid(db *datastore.Datastore, s *subscription.Subscription) (periodPayment, error) {
	invs, err := invoicesOf(db, s)
	if err != nil {
		return periodPayment{}, err
	}
	return periodPaidFromInvoices(s, invs)
}

func periodPaidFromInvoices(s *subscription.Subscription, invs []*billinginvoice.BillingInvoice) (periodPayment, error) {
	for _, inv := range invs {
		if inv.Status != billinginvoice.Paid || !paysPeriod(inv, s) {
			continue
		}
		gone, known, err := refundedOf(inv)
		if err != nil {
			return periodPayment{}, err
		}
		if !known || inv.Disputed() || (inv.AmountPaid > 0 && gone >= inv.AmountPaid) {
			return periodPayment{}, nil
		}
		fee, seats, by := int64(0), int64(0), map[string]int{}
		for _, li := range inv.LineItems {
			if li.Type != billinginvoice.LineSubscription {
				continue
			}
			// A plan line states its seats; one that does not is read from its
			// amount at its unit price, and is one seat when it states neither.
			n := li.Quantity
			if n < 1 && li.UnitPrice > 0 {
				n = li.Amount / li.UnitPrice
			}
			fee, seats = fee+li.Amount, seats+max(n, 1)
			by[li.PlanId] += int(max(n, 1))
		}
		charged := min(fee-inv.Discount, inv.AmountPaid) - inv.Refunded()
		return periodPayment{
			settled: strings.ToLower(strings.TrimSpace(inv.PaymentMethod)),
			seats:   int(seats),
			charged: max(charged, 0),
			by:      by,
		}, nil
	}
	if c, _ := s.Metadata["collection"].(string); c != collectionExternal {
		return periodPayment{}, nil
	}
	periods, _ := s.Metadata["periods"].([]interface{})
	for _, p := range periods {
		m, _ := p.(map[string]interface{})
		if start, _ := m["start"].(string); start != s.PeriodStart.UTC().Format(time.RFC3339) {
			continue
		}
		// A period recorded without its seats and price reads what the record
		// checked: the row's seats at the plan's price.
		seats, ok := numberField(m, "quantity")
		if !ok {
			seats = recordedSeats(s)
		}
		charged, ok := numberField(m, "priceCents")
		if !ok {
			charged = int64(s.Plan.Price) * seats
		}
		// A team's other seat types, each with the seats the period paid for.
		by := map[string]int{}
		lines, _ := m["lines"].(map[string]interface{})
		for plan := range lines {
			if n, ok := numberField(lines, plan); ok && n > 0 {
				by[plan] = int(n)
			}
		}
		return periodPayment{
			settled: "external:" + strings.ToLower(strings.TrimSpace(s.ProviderType)),
			seats:   int(seats),
			charged: charged,
			by:      by,
		}, nil
	}
	return periodPayment{}, nil
}
