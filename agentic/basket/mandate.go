// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package basket

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hanzoai/commerce/checkout/retail"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/payment/processor"
)

// Mandate is what an agent's payment credential is bound to, as the protocol carries
// it. Before anything is charged, on every path that charges (a first attempt and the
// resume of one), the basket is held to it: the merchant is the canonical host this
// seller was verified at, the amount and the currency are the total about to be charged,
// the lines are exactly the basket's, and it has not expired.
//
// Two kinds of credential exist, and they bind differently:
//
//   - A cart or payment mandate (AP2) names the merchant, the exact items, the exact
//     amount and an expiry. Set Merchant, Currency, Amount and Lines (a cart mandate
//     that names no lines is an error) and ExpiresAt; the basket must equal them.
//   - A shared payment token (spt_) is an allowance the buyer granted the seller's
//     own processor account: it names no items. It is read from that processor
//     (TokenMandate), which is the merchant check (a token granted to another seller
//     is not found), and held to its expiry, currency and what it has left by
//     processor.GrantRefusal, the rule the billing path applies.
//
// A credential that carries neither (a plain tokenized card of an authenticated buyer
// or a guest) has no mandate to check. Its binding is the total the agent was shown
// (the basket refuses to charge any other: retail.ErrPriceChanged) and the processor
// token, which only that processor can charge.
type Mandate struct {
	// Merchant is who the mandate names. It must be exactly the canonical host the
	// request addressed, the one the host's Sellers resolver verified: not the
	// organization's name, and not any host the organization claims for itself.
	Merchant string
	// Currency, Amount, Lines and ExpiresAt are the exact terms of a cart mandate. A
	// zero ExpiresAt is no expiry.
	Currency  string
	Amount    int64
	Lines     []MandateLine
	ExpiresAt time.Time
	// Grant, when set, is a shared payment token's allowance as the seller's processor
	// states it, checked with processor.GrantRefusal instead of exact terms.
	Grant *processor.Grant
}

// MandateLine is one item of a cart mandate: a variant and a count.
type MandateLine struct {
	ID       string
	Quantity int
}

// Mandate refusal codes.
const (
	MandateWrongMerchant = "mandate_wrong_merchant"
	MandateItems         = "mandate_items"
	MandateAmount        = "mandate_amount"
	MandateCurrency      = "mandate_currency"
	MandateExpired       = "mandate_expired"
	MandateRevoked       = "mandate_revoked"
	// MandateUnavailable is a credential that cannot be checked, so it is not charged.
	MandateUnavailable = "mandate_unavailable"
)

// MandateError is a mandate the basket does not satisfy. Nothing was charged.
type MandateError struct {
	Code    string
	Message string
}

func (e *MandateError) Error() string { return e.Code + ": " + e.Message }

func (d *Desk) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// TokenMandate reads a shared payment token's grant from the seller's own processor:
// the processor of the very retail.Service the order will be charged through, so the
// grant read and the charge are one account by construction. A token the processor
// answers it does not know (an Answer: Stripe's 4xx for a token granted to another
// seller) is MandateWrongMerchant; a read that got no answer is retail.ErrPaymentUnknown,
// retryable, never a final refusal. A seller whose processor cannot read grants cannot take an spt_ token:
// it is refused (MandateUnavailable), never charged unchecked.
func (d *Desk) TokenMandate(ctx context.Context, seller *organization.Organization, host, token string) (*Mandate, error) {
	svc, _, err := d.service(ctx, seller)
	if err != nil {
		return nil, err
	}
	gr, ok := svc.Processor.(processor.GrantReader)
	if !ok {
		return nil, &MandateError{MandateUnavailable, "this seller's processor cannot verify shared payment tokens"}
	}
	g, err := gr.Grant(ctx, strings.TrimSpace(token))
	var answer *processor.Answer
	switch {
	case errors.As(err, &answer), err == nil && g == nil:
		// The processor answered that it knows no such token for this account.
		return nil, &MandateError{MandateWrongMerchant, "this token was not granted to this seller"}
	case err != nil:
		// The read did not get an answer: nothing is known of the token, and nothing is
		// charged. It is the processor not answering, which the caller may retry.
		return nil, fmt.Errorf("%w: the token's grant could not be read: %v", retail.ErrPaymentUnknown, err)
	}
	return &Mandate{Merchant: host, Grant: g}, nil
}

// checkMerchant holds a mandate to the canonical seller host.
func checkMerchant(host string, m *Mandate) error {
	if host == "" || !strings.EqualFold(strings.TrimSpace(m.Merchant), host) {
		return &MandateError{MandateWrongMerchant, "the mandate does not name this merchant"}
	}
	return nil
}

// CheckAttempted holds the mandate of a completion whose processor MAY already have been
// asked to authorize (the order records the time it first was: retail.Order.
// PaymentAttemptedAt) to the merchant and to its expiry read at that time, as it was
// when the claim was made, not now. Its room and whether it is still active are the
// processor's to answer on its own replay: the attempt may have used the credential (a
// one-time token is spent, an allowance used up) without the answer coming back, and
// holding that against the resume would refuse it for ever with the stock held. The
// terms are the digest's: a resume presents the claim's payment or is another payment.
// host is the canonical seller host; nil m is no mandate.
func (d *Desk) CheckAttempted(host string, m *Mandate, at time.Time) error {
	if m == nil {
		return nil
	}
	if err := checkMerchant(host, m); err != nil {
		return err
	}
	if g := m.Grant; g != nil {
		if g.ExpiresAt > 0 && at.Unix() >= g.ExpiresAt {
			return &MandateError{MandateExpired, "the token had expired"}
		}
		return nil
	}
	if !m.ExpiresAt.IsZero() && !at.Before(m.ExpiresAt) {
		return &MandateError{MandateExpired, "the mandate had expired"}
	}
	return nil
}

// CheckMandate holds a basket to the mandate its payment carries; nil m is no mandate.
// host is the canonical seller host. It reads nothing and charges nothing. It is the
// whole check: merchant, then the grant (revocation, expiry, currency, room) or the
// cart mandate (expiry, currency, total, items), against the priced basket co. A
// completion the processor may already have been asked about is held by CheckAttempted
// instead.
func (d *Desk) CheckMandate(host string, co *Checkout, m *Mandate) error {
	if m == nil {
		return nil
	}
	if err := checkMerchant(host, m); err != nil {
		return err
	}
	now := d.now()
	if g := m.Grant; g != nil {
		code, why := processor.GrantRefusal(g, co.Totals.Total, strings.ToLower(co.Currency), false, now)
		switch code {
		case "":
		case "token_revoked":
			return &MandateError{MandateRevoked, why}
		case "token_expired":
			return &MandateError{MandateExpired, why}
		case "token_wrong_currency":
			return &MandateError{MandateCurrency, why}
		default:
			return &MandateError{MandateAmount, why}
		}
		return nil
	}
	if !m.ExpiresAt.IsZero() && !now.Before(m.ExpiresAt) {
		return &MandateError{MandateExpired, "the mandate has expired"}
	}
	if !strings.EqualFold(m.Currency, co.Currency) {
		return &MandateError{MandateCurrency, fmt.Sprintf("the mandate is in %s, the checkout in %s", strings.ToUpper(m.Currency), co.Currency)}
	}
	if m.Amount != co.Totals.Total {
		return &MandateError{MandateAmount, fmt.Sprintf("the mandate is for %d, the checkout totals %d", m.Amount, co.Totals.Total)}
	}
	if m.Lines == nil {
		return &MandateError{MandateItems, "a cart mandate must name its items"}
	}
	want := map[string]int{}
	for _, l := range m.Lines {
		want[l.ID] += l.Quantity
	}
	got := map[string]int{}
	for _, l := range co.Lines {
		got[l.VariantID] += l.Quantity
	}
	if len(want) != len(got) {
		return &MandateError{MandateItems, "the mandate names other items than the checkout holds"}
	}
	for id, q := range want {
		if got[id] != q {
			return &MandateError{MandateItems, "the mandate names other items or quantities than the checkout holds"}
		}
	}
	return nil
}

// terms are the stable terms of a mandate, for the digest a pending completion keeps:
// the volatile parts of a grant (what it has captured, whether it is still active) are
// left out, so a resume presents the same mandate however much of it has been used.
type terms struct {
	Merchant, Currency string
	Amount             int64
	Lines              []MandateLine
	ExpiresAt          int64
	Grant              *grantTerms `json:",omitempty"`
}

type grantTerms struct {
	ID, Currency, Interval string
	Max, Expires           int64
}

func termsOf(m *Mandate) *terms {
	if m == nil {
		return nil
	}
	t := &terms{Merchant: strings.ToLower(m.Merchant), Currency: strings.ToLower(m.Currency), Amount: m.Amount, Lines: m.Lines}
	if !m.ExpiresAt.IsZero() {
		t.ExpiresAt = m.ExpiresAt.Unix()
	}
	if g := m.Grant; g != nil {
		t.Grant = &grantTerms{ID: g.ID, Currency: strings.ToLower(g.Currency), Interval: g.RecurringInterval, Max: g.MaxAmount, Expires: g.ExpiresAt}
	}
	return t
}

// Offers reports whether the seller's payment processor is one the retail core sells
// through, so a protocol never advertises a payment method a completion would refuse
// (retail.ErrProcessorNotOffered, before anything is written). It asks the core's own
// predicate, retail.Offered: a processor that cannot read a capture or honour an
// authorize idempotency key (PayPal, Adyen, Braintree) is not offered.
func (d *Desk) Offers(ctx context.Context, seller *organization.Organization) (bool, error) {
	svc, _, err := d.service(ctx, seller)
	if err != nil {
		return false, err
	}
	return svc.Processor != nil && retail.Offered(svc.Processor), nil
}
