package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/api/promo"

	"hanzo.ai/commerce/events"
	"hanzo.ai/commerce/models/billinginvoice"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment"
	"hanzo.ai/commerce/payment/routing"
	types "hanzo.ai/commerce/types"
)

// processorsForOrg resolves the per-org payment processor registry — the ONE seam
// through which saved-card subscription code reaches the payment provider. It is a
// package var so tests can inject a registry with a fake Square processor;
// production is payment.ProcessorsForOrg.
//
// Billing is a customer paying the brand, so the paying org's own payment
// credentials are never loaded here (payment.Hydrate is for the org that receives
// the money): ProcessorsForOrg falls back to the deployment's own Square account.
var processorsForOrg = payment.ProcessorsForOrg

const foundersEditionSlug = "founders-edition"

// inOrgSubject narrows a requested billing subject to the caller's OWN org: it
// returns the requested subject only when it is the org slug or a <org>/<user>
// child of it, else the org slug — fail-secure, so a subject (and the money keyed
// to it) can never be steered outside the caller's org. The in-org bound used by
// subscribeSubject. (The top-up endpoints no longer take a requested subject at all —
// they credit the caller's own payer identity, userBillingKey.)
func inOrgSubject(org, requested string) string {
	s := strings.ToLower(strings.TrimSpace(requested))
	if s == org || strings.HasPrefix(s, org+"/") {
		return s
	}
	return org
}

// subscribeSubject resolves the billing subject a card subscription belongs to:
// the org slug, or a finer in-org <org>/<user> subject when the requested userId
// is provably within the caller's own org (the subject arrives in the request
// BODY). Returns "" when no org resolves (caller 401s).
//
// NOTE: unlike the top-up endpoints (which credit the caller's own payer identity via
// userBillingKey), a subscription still honors a body userId within the org bound.
// A subscription is a durable object an org admin may create ON BEHALF OF a member,
// so its owner is not necessarily the caller. If that ever needs to become the
// signed-identity rule too, it is a deliberate change to subscription ownership,
// not a drive-by — hence it is called out here rather than silently aligned.
func subscribeSubject(c *zip.Ctx, requested string) string {
	org := orgBillingKey(c)
	if org == "" {
		return ""
	}
	return inOrgSubject(org, requested)
}

type subscribeCardRequest struct {
	// Exactly one of SourceID | MethodID names the card. SourceID is a fresh
	// Square Web Payments SDK nonce (single-use, vaulted before charging);
	// MethodID (wire: paymentMethodId) is a payment method the subject already
	// saved — its vaulted card is charged directly, nothing is re-entered and
	// no new row is created.
	SourceID string `json:"sourceId,omitempty"`
	MethodID string `json:"paymentMethodId,omitempty"`
	PlanID   string `json:"planId"`
	UserID   string `json:"userId,omitempty"`
	StoreID  string `json:"storeId,omitempty"`
	Quantity int    `json:"quantity,omitempty"`
	// Lines are the team's other seat types, bought with it (see LineIn).
	Lines    []LineIn `json:"lines,omitempty"`
	Currency string   `json:"currency,omitempty"`
	// Level picks which of the plan's published prices to buy at — an INDEX into
	// the catalog's `prices`, never an amount. 0 (the default) is the plan's base
	// price, so every client that predates levels keeps buying exactly what it
	// bought before. plan.LevelPrice says why the wire carries a choice: there is
	// no field here an amount could be written in, so underpaying is not a check
	// that can be forgotten — it is a request that cannot be expressed.
	Level int `json:"level,omitempty"`
	// Interval picks which of the plan's published billing periods to buy at.
	// Empty (the default) and "month" both buy the recurring price, so every
	// client that predates annual billing keeps buying exactly what it bought
	// before; "year" buys the catalog's annual price, charged for the whole year
	// at once. planAtInterval says what that amounts to.
	Interval types.Interval `json:"interval,omitempty"`
	// Coupon is a plan coupon CODE (case-insensitive) for a percent off the first
	// month — a code, never an amount: the percent is the stored coupon's.
	Coupon string `json:"coupon,omitempty"`
	// Wallet says SourceID is a wallet's single-use token (Apple Pay, Google Pay,
	// Cash App Pay, PayPal): it pays the first period itself and is kept nowhere,
	// so the subscription renews from the prepaid balance.
	Wallet bool `json:"wallet,omitempty"`
	// Provider names the explicit wallet/card rail ("square" or "paypal") when
	// SourceID belongs to a specific provider such as PayPal Orders v2.
	Provider string `json:"provider,omitempty"`
	// BalanceCents is the starting usage balance an organization's order adds to
	// its prepaid balance in the same payment (see SubscribeIn.BalanceCents).
	BalanceCents int64 `json:"balanceCents,omitempty"`
	// DeclineReload turns off, for this purchase, the automatic reload the plan
	// switches on (see SubscribeIn.DeclineReload).
	DeclineReload bool `json:"declineReload,omitempty"`
	// Country is the buyer's country (ISO 3166-1 alpha-2). The sale is billed in the
	// currency the routing policy resolves for it when the card's processor can present
	// it; QuotedAmount and QuotedCurrency are the price the buyer was shown, and the sale
	// is refused, with the price now quoted, when the locked quote differs from it.
	Country        string `json:"country,omitempty"`
	QuotedAmount   int64  `json:"quotedAmount,omitempty"`
	QuotedCurrency string `json:"quotedCurrency,omitempty"`
}

// SubscribeIn is the whole input of a card subscription. Every field is a VALUE
// the caller resolved — nothing is read from a request, a header or the
// environment inside the core.
type SubscribeIn struct {
	// Exactly one of SourceID | MethodID names the card. SourceID is a fresh
	// Square Web Payments SDK nonce (single-use, vaulted before charging);
	// MethodID is a card the subject already saved, charged directly.
	SourceID string
	MethodID string
	// PlanID is the plan to buy. Its CATALOG price is what gets charged; there is
	// no amount on this input, so underpaying is not a check that can be
	// forgotten — it is a request that cannot be expressed.
	PlanID string
	// Subject is the billing subject this subscription belongs to, ALREADY bounded
	// to the caller's own org by the endpoint that resolved it (subscribeSubject).
	Subject string
	// StoreID scopes the sale to one store, when the seller has several.
	StoreID string
	// Quantity is the billable seat count for a per-seat plan, floored at the
	// catalog's minSeats. A flat plan always bills once.
	Quantity int
	// Lines are a team's other seat types, bought on the same subscription: plans
	// of PlanID's catalog group, each with its seats. The team's floor and ceiling
	// count every seat, and the charge is every seat type's price times its seats.
	Lines []LineIn
	// Level picks which of the plan's published prices to buy at — an INDEX into
	// the catalog's prices, never an amount.
	Level int
	// Interval picks which of the plan's published billing periods to buy at.
	// Empty means the plan's recurring price; types.Yearly buys the year at once.
	Interval types.Interval
	// Currency is honored only when it matches the plan's own; a mismatch is
	// refused rather than charged in a weaker unit.
	Currency string
	// Email is stamped on the Square customer a fresh vault creates, and named
	// in the operator's sale notice.
	Email string
	// Name is the payer's own name from the verified identity, Phone and BillingAddress
	// what the buyer typed in the payment form. The processors record them on the
	// customer and the card: an issuer that is told nothing about a payer declines more.
	Name           string
	Phone          string
	BillingAddress *types.Address
	// Coupon is a plan coupon code the buyer typed. Empty buys at the price the
	// catalog and promo set. A code that does not stand, does not cover the plan,
	// or was redeemed by this org or card REFUSES the sale before the card is
	// charged — it never silently sells at full price.
	Coupon string
	// Wallet says SourceID is a wallet's single-use token: the first period is
	// authorized on it and captured once any coupon's use is reserved against the
	// card behind it. A wallet keeps no card, so its plan renews only once a card
	// plan is bought to follow it.
	Wallet bool
	// Provider names the explicit wallet processor ("square" or "paypal"); empty
	// defaults to Square.
	Provider string
	// IdempotencyKey is the caller's explicit retry key. Empty falls back to the
	// windowed derivation over the stable facts (store, plan, level).
	IdempotencyKey string
	// Promo is the platform's active offer, resolved by the caller because
	// reading it needs a request. It can only ever REDUCE the charge, and a
	// charge that falls to nothing is refused rather than sold — so the price
	// this core charges is still the catalog's, discounted by an offer, never a
	// number the caller chose.
	Promo *promo.Promo
	// Events is the analytics collector the money alarm fires on when a settled
	// charge leaves no subscription behind. Nil is a no-op.
	Events *events.Client
	// Delegated says the caller buys for a Subject that is not its own payer — an
	// org's admin buying for a member. The buyer who sees the plan's reload terms
	// is not the payer whose card a reload would charge, so a delegated sale
	// switches no reload on (armSale).
	Delegated bool
	// BalanceCents is the starting usage balance an organization's order adds to
	// its prepaid balance, charged to the card in the same payment as the plan's
	// first period and credited as a top-up is. It is the one amount a sale
	// carries, and the plan's row bounds it: whole dollars, no more than the row's
	// limits.balanceCeiling, and none on a plan whose row states no ceiling.
	// Zero buys the plan alone.
	BalanceCents int64
	// DeclineReload is the buyer turning off, at checkout, the automatic reload the
	// plan's terms show (PlanView.Reload, planReload): the sale switches nothing on
	// and answers Reload state "declined". A rule the buyer already has is left as
	// it stands.
	DeclineReload bool
	// Country, QuotedAmount and QuotedCurrency: see subscribeCardRequest.
	Country        string
	QuotedAmount   int64
	QuotedCurrency string
	// ExpectedCents, when positive, is the USD the buyer was quoted for the first charge
	// (the plan's price for its seats, and BalanceCents). The sale is refused with the
	// "price_changed" code, before the idempotency guard is taken and before the card is
	// touched, when what the catalog and the offers charge now is another amount. A checkout
	// that quoted its buyer a price once, and completes later, binds the charge to that
	// quote with it. Zero asks for no check.
	ExpectedCents int64
}

// armSale is what a paid sale of slug does to the buying payer's auto-recharge
// (armForPlan): nothing for a delegated sale, and nothing but the answer
// "declined" when the buyer turned the plan's reload off at checkout.
func armSale(ctx context.Context, org *organization.Organization, in SubscribeIn, slug string, cur currency.Type) *Arming {
	if in.Delegated {
		return nil
	}
	if in.DeclineReload {
		if row := rowOf(ctx, slug); row == nil || planReload(row.Price, row.Limits) == nil {
			return nil
		}
		return &Arming{State: declined}
	}
	return armForPlan(ctx, org, in.Subject, slug, cur)
}

// Sale is the receipt for a card subscription: what was opened, what was
// charged, and what paid for it. The same fields the browser has always
// received, so the endpoint renders it directly and a typed caller reads the same
// answer.
type Sale struct {
	// SubscriptionID is the subscription this sale opened.
	SubscriptionID string `json:"subscriptionId"`
	// InvoiceID is the PAID first-period invoice. Empty when the charge settled
	// and the invoice record did not — the entitlement stands either way.
	InvoiceID string `json:"invoiceId"`
	// PlanID is the plan bought.
	PlanID string `json:"planId"`
	// Level is which of the plan's published prices it was bought at.
	Level int `json:"level"`
	// Interval is the period bought, and the period this subscription renews on:
	// "month" for the recurring price, "year" when AmountCents is the whole year.
	Interval types.Interval `json:"interval"`
	// PaymentMethodID is the vaulted card that paid, and that renewals charge.
	PaymentMethodID string `json:"paymentMethodId"`
	// AmountCents is what the card was actually charged: the first period — price
	// x seats, less any promotion and coupon — and the starting balance
	// (BalanceCents) when the order bought one.
	AmountCents int64 `json:"amountCents"`
	// BalanceCents is the part of AmountCents credited to the buyer's prepaid
	// balance, and BalanceID the receipt of that credit — the deposit row, or the
	// chain mint. Both are absent when the sale bought no starting balance.
	BalanceCents int64  `json:"balanceCents,omitempty"`
	BalanceID    string `json:"balanceId,omitempty"`
	// Seats is how many seats the sale bought, every seat type counted; 1 on a
	// flat plan.
	Seats int64 `json:"seats,omitempty"`
	// Category is the ladder the plan sits on — personal, team, enterprise — as
	// its row states it.
	Category string `json:"category,omitempty"`
	// Replaced is the paid subscription the account held that this sale replaced
	// and canceled once its own payment settled; absent when it held none.
	Replaced string `json:"replaced,omitempty"`
	// StartsAt is when the plan this sale bought starts and its card is first
	// charged: the end of the plan the account held, paid outside checkout or from
	// the balance (Follows). Absent when the sale charged today.
	StartsAt *time.Time `json:"startsAt,omitempty"`
	// StartsCents is what the first period costs at StartsAt — price x seats, less
	// any promotion — collected as every renewal is. Absent when the sale charged
	// today.
	StartsCents int64 `json:"startsCents,omitempty"`
	// Follows is the subscription the account held that this sale's plan follows:
	// it ends at StartsAt, as it was going to. Absent when the sale charged today.
	Follows string `json:"follows,omitempty"`
	// Currency is the ISO code, the plan's own.
	Currency string `json:"currency"`
	// Status is "ok" on a settled sale. A failure is an error, never a status.
	Status string `json:"status"`
	// Coupon, CouponPercent and CouponMonths name the coupon the subscription was
	// bought with, absent when none was: CouponPercent off each of its first
	// CouponMonths monthly periods, this one the first. Renewals after them bill
	// without it.
	Coupon        string `json:"coupon,omitempty"`
	CouponPercent int    `json:"couponPercent,omitempty"`
	CouponMonths  int    `json:"couponMonths,omitempty"`
	TestMode      bool   `json:"testMode,omitempty"`
	// Reload is what the sale did to the buyer's auto-recharge, present for a
	// plan that switches one on (planReload) unless the buyer declined it.
	Reload *Arming `json:"reload,omitempty"`
	// Quote is the price the buyer paid when the sale was billed in their own currency:
	// the local amount and currency, the rate and where it came from, the locked quote
	// the charge was bound to. AmountCents and Currency stay the plan's dollars. Nil for
	// a sale in the plan's currency.
	Quote *routing.Quote `json:"quote,omitempty"`
}

// The kinds of no a sale can end in. They are separate because each is a
// different thing for the buyer to do — fix the request, name something that
// exists, wait for the sale already in flight, use another card, try a different
// card — and the endpoint turns each into the status it has always answered. The
// reason lives here; the number lives at the endpoint.
type saleKind int

const (
	saleRefused      saleKind = iota // the request asks for something that cannot be sold
	saleMissing                      // it named a plan or a store that is not there
	saleHeld                         // an identical sale is in flight, or this account already pays
	saleUnchargeable                 // no card rail can take this org's money
	saleDeclined                     // the card said no
	saleUnavailable                  // nothing was charged and the sale could not go on now; try again
	saleUnsettled                    // the processor did not confirm a payment it may have taken
)

// saleRefusal is a card subscription that did not happen, carrying which kind of
// no it was and the sentence the buyer should read.
type saleRefusal struct {
	kind saleKind
	msg  string
}

func (e saleRefusal) Error() string { return e.msg }

// Refusal is a sale refusal that also names which one it is, as a Code a page
// acts on instead of the sentence: "seats_out_of_range", "balance_out_of_range",
// "org_required", "not_sold_by_invoice", "plan_held", "invoice_open",
// "order_placing", "key_reused", "wire_not_configured", "plan_needs_card" (a plan
// asked of prepaid money), "processor_unknown" (a record naming no processor of
// RecordProcessors). Open is the invoice an
// "invoice_open" refusal names, with a new link to it. Every IsSale check reads
// the refusal it carries.
type Refusal struct {
	saleRefusal
	Code string
	Open *InvoiceOrder
}

// Unwrap is the refusal Refusal carries.
func (e *Refusal) Unwrap() error { return e.saleRefusal }

// coded is a refusal of kind with its code.
func coded(kind saleKind, code, msg string) *Refusal {
	return &Refusal{saleRefusal: saleRefusal{kind, msg}, Code: code}
}

func isSale(err error, k saleKind) bool {
	var e saleRefusal
	return errors.As(err, &e) && e.kind == k
}

// IsSaleRefused reports whether the sale cannot be made as asked: no card named
// or two, no plan, a level the plan does not publish, seats below its floor, a
// currency it is not priced in, or a price of nothing.
func IsSaleRefused(err error) bool { return isSale(err, saleRefused) }

// IsSaleNotFound reports whether the request named a plan or store that is not
// on sale here. A retired tier answers the same as one that never existed, so
// archiving a plan cannot be detected by trying to buy it.
func IsSaleNotFound(err error) bool { return isSale(err, saleMissing) }

// IsSaleConflict reports whether something already holds this sale: an identical
// attempt is in flight, or the account already pays for a plan. Neither is
// retryable — the answer is to wait, or to change the subscription that exists.
func IsSaleConflict(err error) bool { return isSale(err, saleHeld) }

// IsSaleUnchargeable reports whether this organization has no card-on-file rail
// able to take the money — a configuration state, not a decline.
func IsSaleUnchargeable(err error) bool { return isSale(err, saleUnchargeable) }

// IsSaleDeclined reports whether the processor refused the card. The message is
// already the customer-facing sentence parseCardDeclineReason produced, which is
// why the endpoint sends it verbatim rather than writing a second one.
func IsSaleDeclined(err error) bool { return isSale(err, saleDeclined) }

// IsSaleUnavailable reports that nothing was charged and the sale could not be
// made just now: the attempt could not be recorded, or the processor could not
// be reached. Trying again is the remedy.
func IsSaleUnavailable(err error) bool { return isSale(err, saleUnavailable) }

// IsSaleUnsettled reports that the processor may have taken a payment it did not
// confirm. The attempt is sealed, so its retry is refused rather than charged
// again, and the payment is reconciled.
func IsSaleUnsettled(err error) bool { return isSale(err, saleUnsettled) }

// saleOutcome is what the subscribe worker learned, carried by VALUE.
//
// It exists because a sale has two shapes of answer — a fresh one and a replay
// of a sealed one — and the endpoint needs to tell them apart to answer 201 or 200.
// It carries the ROWS as well as the receipt so the endpoint can fire its analytics
// off the models, exactly as it always has.
type saleOutcome struct {
	// Sale is the receipt for a fresh sale. Nil when Replayed is set.
	Sale *Sale
	// Sub is the subscription that was opened.
	Sub *subscription.Subscription
	// Inv is the paid first-period invoice, or nil when recording it failed.
	Inv *billinginvoice.BillingInvoice
	// Replayed is the sealed body of an earlier identical sale, VERBATIM. Raw
	// JSON rather than a map: it is the bytes the first answer was, so a retry
	// gets that answer back byte for byte instead of one built again.
	Replayed json.RawMessage `json:"replayed,omitempty"`
}

// Sold is what a sale answered with, and it keeps the two shapes APART.
//
// A sale has two: a fresh receipt, and the sealed body of an identical earlier
// one replayed verbatim. A caller has to tell them apart — the endpoint answers 201
// for the first and 200 for the second, and a retry that got 201 would read as a
// second subscription having been opened. Exactly one field is ever set.
type Sold struct {
	// Sale is the receipt for a fresh sale. Nil on a replay.
	Sale *Sale `json:"sale,omitempty"`
	// Replayed is the sealed body of the earlier sale, VERBATIM — the bytes the
	// first answer was, not a second rendering of them.
	Replayed json.RawMessage `json:"replayed,omitempty"`
}

// SubscribeCard is Subscribe with the two answers kept apart, and with the
// sale's own analytics fired from the context rather than from a request.
//
// It exists because Subscribe flattens a replay into a receipt, which is right
// for a caller that only wants to know what was bought and wrong for an ENDPOINT,
// which owes the status and the events. A peer serving this address needs both,
// so both are answered here rather than re-derived on the other side.
func SubscribeCard(ctx context.Context, org *organization.Organization, in SubscribeIn) (*Sold, error) {
	out, err := subscribe(ctx, org, in)
	if err != nil {
		return nil, err
	}
	if len(out.Replayed) > 0 {
		return &Sold{Replayed: out.Replayed}, nil
	}
	emitSale(ctx, in.Events, org.Name, out.Sub, out.Inv)
	return &Sold{Sale: out.Sale}, nil
}

// Subscribe vaults or reuses a card, charges it for the plan's FIRST period at
// the SERVER-AUTHORITATIVE catalog price, and opens the subscription — one act,
// all of it server-side.
//
// The settled charge IS the mint authority here, which is why this path creates
// a paid-tier subscription without the C1-a gate CreateBillingSubscription
// applies: that gate exists to stop a paid tier being minted for FREE, and money
// that arrived is the thing it was asking for.
//
// It takes values rather than a request so the sale is reachable by a peer that
// holds no ledger. What it will NOT do is resolve who is buying: Subject arrives
// already bounded to the caller's own org, because a core that resolved identity
// from its own input would let any endpoint hand it a subject nobody proved.
func Subscribe(ctx context.Context, org *organization.Organization, in SubscribeIn) (*Sale, error) {
	out, err := subscribe(ctx, org, in)
	if err != nil {
		return nil, err
	}
	if len(out.Replayed) > 0 {
		var prev Sale
		if err := json.Unmarshal(out.Replayed, &prev); err != nil {
			return nil, fmt.Errorf("could not read the completed sale: %w", err)
		}
		return &prev, nil
	}
	return out.Sale, nil
}
