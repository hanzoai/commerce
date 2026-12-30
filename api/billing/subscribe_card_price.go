package billing

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"hanzo.ai/commerce/api/promo"
	"hanzo.ai/commerce/billing/creditledger"

	"hanzo.ai/commerce/billing/engine"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/billinginvoice"
	"hanzo.ai/commerce/models/idempotencykey"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/paymentorg"
	"hanzo.ai/commerce/models/plan"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment/processor"
	types "hanzo.ai/commerce/types"
)

// price prices in's order, refusing everything the catalog does not sell, before
// anything is held or charged.
func price(db *datastore.Datastore, org *organization.Organization, in SubscribeIn, planID, sourceID string) (*priced, error) {
	requestedPlanID := planID
	// Server-authoritative plan + price. A client amount is NEVER consulted — the
	// charge is the plan's catalog price × billable seats, so a scripted request
	// cannot underpay.
	p, err := resolveSubscriptionPlan(db, planID)
	switch {
	case errors.Is(err, errPlanUnread):
		return nil, saleRefusal{saleUnavailable, err.Error()}
	case err != nil:
		return nil, saleRefusal{saleMissing, "plan not found"}
	}
	// Every rule below reads the catalog by slug. A plan named by its row id is
	// the same plan, so it is priced, seated and promoted as its slug is.
	if p.Slug != "" {
		planID = p.Slug
	}
	if planID == foundersEditionSlug && requestedPlanID != foundersEditionSlug {
		return nil, saleRefusal{saleRefused, "founders-edition must be bought by its exact SKU"}
	}
	if !p.Listed() && p.Status != plan.StatusPrivate {
		// Refused BEFORE the card is charged — a retired tier must never take money.
		return nil, saleRefusal{saleMissing, "plan not found"}
	}
	if p.ContactSales {
		// A plan sold by our sales team is never bought by card, whatever price its
		// row states: its row may carry the seat price its card shows while it states
		// no seat terms, and a card sale of it would then charge one seat for the
		// whole plan.
		return nil, saleRefusal{saleRefused, fmt.Sprintf("plan %q is sold by our sales team, not by card", planID)}
	}
	// The price this card is charged, chosen from what the catalog publishes. A
	// level or a period the plan does not publish is refused here — before the card
	// is touched, before the idempotency guard is taken, and without ever
	// consulting an amount the client sent, because the client sends none.
	p, err = planAt(p, in.Level, in.Interval)
	if err != nil {
		return nil, saleRefusal{saleRefused, err.Error()}
	}
	if planID == foundersEditionSlug && (p.Interval != types.OneTime || p.Currency != currency.USD || p.PerSeat ||
		in.Level != 0 || in.Quantity > 1 || len(in.Lines) != 0 || in.BalanceCents != 0 || in.Coupon != "" || in.Wallet) {
		return nil, saleRefusal{saleRefused, "founders-edition is one named-user licence in USD at quantity 1"}
	}
	if int64(p.Price) <= 0 {
		// A $0 plan needs no card — the free tier is self-serve via POST
		// /v1/billing/subscriptions. This endpoint's contract is a PAID card sub.
		return nil, saleRefusal{saleRefused,
			fmt.Sprintf("plan %q is free — no card charge required; use POST /v1/billing/subscriptions", planID)}
	}
	// Currency is SERVER-AUTHORITATIVE: the plan's own currency (default USD). A
	// client currency is honored ONLY when it matches the plan's; a mismatched
	// currency (e.g. "jpy" for a USD-priced plan) is rejected — otherwise the
	// price's minor units would be charged in a weaker unit (2000 JPY ~ $13 for a
	// $20 plan), an underpayment.
	cur := p.Currency
	if cur == "" {
		cur = currency.USD
	}
	if reqCur := currency.Type(strings.ToLower(strings.TrimSpace(in.Currency))); reqCur != "" && reqCur != cur {
		return nil, saleRefusal{saleRefused,
			fmt.Sprintf("plan priced in %s; currency %s not accepted", cur, reqCur)}
	}
	// A team's other seat types, priced at the period bought, as the plan is. A
	// line naming a plan not on sale is the same miss as the plan itself.
	lines, err := linesAt(db, p, in.Lines, p.Interval, cur)
	switch {
	case errors.Is(err, errLinePlan):
		return nil, saleRefusal{saleMissing, "plan not found"}
	case errors.Is(err, errPlanUnread):
		return nil, saleRefusal{saleUnavailable, err.Error()}
	case err != nil:
		return nil, saleRefusal{saleRefused, err.Error()}
	}
	// Billable seats: a per-seat plan charges Price × quantity, and a team each of
	// its other seat types' price × its seats, the team floored at the catalog's
	// minSeats over every seat; a flat plan is always ×1. This MUST match
	// buildPeriodInvoice's seat math so the first charge equals the invoice's
	// AmountDue — never under-collect a per-seat plan yet record it paid in full.
	qty := in.Quantity
	if qty < 1 {
		qty = 1
	}
	// The seat terms are the row's in hand, read once: the row that prices the
	// sale is the row that seats it, and createSubscription stamps the same row on
	// the subscription every invoice bills from.
	terms := seatOf(p)
	if why := terms.refusal(planID, qty, lines); why != "" {
		return nil, coded(saleRefused, "seats_out_of_range", why)
	}
	if code, why := orderRefusal(org, p, planID, in, sourceID); why != "" {
		return nil, coded(saleRefused, code, why)
	}
	bal := in.BalanceCents
	seatMult := int64(1)
	if terms.each {
		seatMult = int64(qty)
	}
	// The seats the receipt states, every seat type counted.
	seats := seatMult + int64(lineSeats(lines))
	chargeCents := int64(p.Price)*seatMult + lineCents(lines)
	// A price staff agreed for this customer and plan replaces the list price of
	// the plan's own seats, today and at every renewal; no promotion applies
	// beside it, since it is the price this customer pays.
	customer := int64(0)
	if planID != foundersEditionSlug {
		customer, err = agreedPrice(db, in.Subject, planID, p)
		if err != nil {
			return nil, saleRefusal{saleUnavailable, "the price agreed for this account could not be read; nothing was charged, try again"}
		}
	}
	// A private plan is made for one customer: it is sold by card only to a
	// subject staff agreed a price of it with, and is no plan to anyone else.
	if !p.Listed() && customer == 0 {
		return nil, saleRefusal{saleMissing, "plan not found"}
	}
	if customer > 0 {
		chargeCents = customer*seatMult + lineCents(lines)
	}
	// The advertised promo, actually applied. GET /v1/billing/plans annotates each
	// plan with promoPercent off the SAME gate (active + inside its window +
	// AppliesTo), and until now nothing subtracted it here: the page could say
	// "50% off" while this line charged full price and the receipt agreed with the
	// charge, not the offer. Resolved once, carried on the subscription, so every
	// renewal prices identically — and computed through engine.Discounted, the
	// same function that discounts the invoice, so charge == AmountDue by
	// construction rather than by two implementations agreeing.
	promoPercent, promoName := 0, ""
	if pr := in.Promo; planID != foundersEditionSlug && customer == 0 && pr != nil && everyLine(planID, lines, pr.AppliesTo) {
		promoPercent, promoName = pr.PercentOff, pr.Name()
		chargeCents = engine.Discounted(chargeCents, promoPercent)
	}
	if chargeCents <= 0 {
		// A 100%-off promo leaves nothing to charge, and a card sale of $0 is not a
		// sale — Square rejects a zero charge, so this would surface as a decline.
		// Refuse BEFORE the card is touched and name the real reason.
		return nil, saleRefusal{saleRefused,
			fmt.Sprintf("plan %q costs nothing after the current promotion — no card charge required; use POST /v1/billing/subscriptions", planID)}
	}
	return &priced{
		plan: p, slug: planID, cur: cur, lines: lines, qty: qty,
		balance: bal, seatMult: seatMult, seats: seats, charge: chargeCents,
		promoPercent: promoPercent, promoName: promoName, customer: customer,
	}, nil
}

// draft is what a card sale has decided by the time its charge settles: the
// payment, and the receipt it answers with less the rows not written yet. It is
// marked on the sale's guard then (enter), so a retry that re-claims the guard of a
// sale that stopped part-way finishes that sale from here rather than charging
// again or refusing the plan just paid for.
type draft struct {
	Via         string   `json:"via,omitempty"` // the processor that took the payment; Square when absent
	Payment     string   `json:"payment"`
	Sale        Sale     `json:"sale"`
	List        int64    `json:"list"`
	Promo       int      `json:"promo,omitempty"`
	PromoName   string   `json:"promoName,omitempty"`
	Customer    int64    `json:"customer,omitempty"`
	CouponPlans []string `json:"couponPlans,omitempty"`
}

// draftOf is the draft a stopped sale marked on its guard, or nil.
func draftOf(rec *idempotencykey.IdempotencyKey) *draft {
	if rec == nil || rec.RecoveryPoint == "" {
		return nil
	}
	d := new(draft)
	if json.Unmarshal([]byte(rec.RecoveryPoint), d) != nil || d.Payment == "" {
		return nil
	}
	return d
}

// enter records a settled charge before the sale writes anything else: the
// payment's record (models/paymentorg) with the order's starting balance, owed,
// and the draft on the sale's guard.
func enter(org *organization.Organization, in SubscribeIn, rec *idempotencykey.IdempotencyKey, d *draft) error {
	order := ""
	if rec != nil {
		order = idempotencykey.DeterministicID(rec.Scope, rec.IdemKey)
	}
	if err := paymentorg.Open(d.Payment, org.Name, in.Subject, order, cmp.Or(d.Via, string(processor.Square)), d.Sale.BalanceCents, org.TestMode()); err != nil {
		return err
	}
	if q := d.Sale.Quote; q != nil {
		// Paid in the buyer's currency against a quote: both figures are kept, so a refund
		// or a dispute in that currency is taken back in the dollars credited.
		if _, _, err := paymentorg.Change(d.Payment, func(r *paymentorg.PaymentOrg) bool {
			r.PaidCents, r.PaidCurrency, r.CreditCents = q.Amount, q.Currency, q.UsdCents
			return true
		}); err != nil {
			return err
		}
	}
	if rec == nil {
		return nil
	}
	body, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return idempotencykey.Mark(rec, string(body))
}

// unfinished is a card sale whose charge settled and whose rows were not all
// written: the same order sent again finishes it, charging nothing again.
var unfinished = saleRefusal{saleUnavailable, "the payment settled and the order is not finished yet; send the same order again in a few minutes to finish it — nothing is charged again"}

// owedBalance is an order whose starting balance its payment still owes the
// wallet: the same order sent again credits it, charging nothing again.
var owedBalance = saleRefusal{saleUnavailable, "the payment settled and its starting balance is not credited yet; send the same order again to credit it — nothing is charged again"}

// opened is the subscription the payment opened, or nil when it opened none. A
// read that fails is an error, never "none": answering none would open a second.
func opened(db *datastore.Datastore, subject string, test bool, payment string) (*subscription.Subscription, error) {
	subs, err := userSubscriptions(db, subject, test)
	if err != nil {
		return nil, err
	}
	for _, s := range subs {
		if s.Metadata["payment"] == payment && s.Metadata["bundleParent"] == nil &&
			!strings.EqualFold(strings.TrimSpace(s.ProviderType), "bundle") {
			// A row read by query is not bound to the store, so the sale's writes go
			// through a fresh read of the same id.
			row := subscription.New(db)
			if err := row.GetById(s.Id()); err != nil {
				return nil, err
			}
			return row, nil
		}
	}
	return nil, nil
}

// sell writes what a settled card charge bought, each step keyed on the payment so
// a sale run again after it stopped finishes rather than repeats: the subscription
// (sub, or a new one), the period it paid, the payment's record of both, the
// receipt, and then the starting balance (conclude). Every write that fails leaves
// the guard started, holding the draft, for the retry to finish.
// settleTestModeSale concludes an allowlisted ILOVEHANZO QA checkout after a
// real $1.00 payment rail settlement. It NEVER creates, activates, replaces, or
// cancels any subscription, NEVER arms auto-reload, and caps any credited AI
// balance strictly at <= $1.00 (promo.TestModeMaxCreditCents) regardless of cart.
func settleTestModeSale(ctx context.Context, org *organization.Organization, in SubscribeIn, rec *idempotencykey.IdempotencyKey, sale *Sale, payment string) (*saleOutcome, error) {
	creditCents := sale.AmountCents
	if creditCents > promo.TestModeMaxCreditCents {
		creditCents = promo.TestModeMaxCreditCents
	}
	if creditCents < 0 {
		creditCents = 0
	}
	if creditCents > 0 {
		if led := creditledger.Get(); led != nil {
			entryID, _, err := led.Credit(ctx, creditledger.CreditInput{
				Org:            strings.ToLower(strings.TrimSpace(org.Name)),
				Subject:        in.Subject,
				Currency:       cmp.Or(strings.ToLower(strings.TrimSpace(sale.Currency)), "usd"),
				Reason:         fmt.Sprintf("QA test-mode checkout %s (%s)", sale.PlanID, sale.Coupon),
				Tag:            "qa-test-mode",
				IdempotencyKey: "qa-test-mode:" + payment,
				AmountCents:    creditCents,
				Test:           true,
				Cash:           false,
			})
			if err != nil {
				log.Warn("subscribe test-mode credit failed (subject=%s payment=%s): %v", in.Subject, payment, err)
			} else {
				sale.BalanceID = entryID
			}
		}
	}
	sale.SubscriptionID = ""
	sale.InvoiceID = ""
	sale.Replaced = ""
	sale.BalanceCents = creditCents
	sale.TestMode = true
	sale.Status = "ok"
	sealSale(rec, sale)
	return &saleOutcome{Sale: sale}, nil
}

func sell(ctx context.Context, db *datastore.Datastore, org *organization.Organization, in SubscribeIn, rec *idempotencykey.IdempotencyKey, p *plan.Plan, sub *subscription.Subscription, qty int, lines []subscription.Line, d *draft) (*saleOutcome, error) {
	sale := d.Sale
	cpn := engine.Coupon{Code: sale.Coupon, Percent: sale.CouponPercent, Months: sale.CouponMonths}
	if promo.IsTestModeCoupon(cpn.Code) {
		return settleTestModeSale(ctx, org, in, rec, &sale, d.Payment)
	}
	if sub == nil {
		// Created because the payment settled (mint authority = the settled
		// charge — the CreateBillingSubscription C1-a gate is deliberately not on
		// this path).
		meta := map[string]interface{}{"source": "subscribe/card", "payment": d.Payment}
		if cpn.Code != "" {
			meta["coupon"] = cpn.Code
		}
		var err error
		sub, err = createSubscription(db, p, &createSubscriptionRequest{
			UserId:               in.Subject,
			PlanId:               sale.PlanID,
			StoreId:              in.StoreID,
			DefaultPaymentMethod: sale.PaymentMethodID,
			Quantity:             qty,
			Metadata:             meta,
			Test:                 org.TestMode(),
			priced:               lines,
		})
		if err != nil {
			uncredited(ctx, in.Events, org.Name, in.Subject, d.Payment,
				"the first-period charge settled and no subscription was created: "+err.Error(), sale.AmountCents, false)
			return nil, err
		}
	}

	// Mark the FIRST period PAID by the card charge — a paid BillingInvoice
	// referencing the payment — and keep the row on that period. This also makes
	// the subscription payment-backed (Square provider + a linked invoice), so its
	// INCLUDED monthly allotment flows (subscriptionPaymentBacked). The promo and
	// the coupon are stamped BEFORE the invoice is built — buildPeriodInvoice
	// prices both off the subscription, so setting them after would invoice the
	// first period at full price against a discounted charge.
	sub.ProviderType = cmp.Or(d.Via, string(processor.Square))
	sub.DiscountPercent, sub.DiscountName = d.Promo, d.PromoName
	sub.CustomerCents = d.Customer
	if q := d.Sale.Quote; q != nil {
		sub.BillingCurrency = q.Currency // renewals convert the plan's dollars at a fresh quote
	}
	engine.Grant(sub, cpn, d.CouponPlans, sub.PeriodStart)
	inv, err := paidBy(db, sub, d.Payment)
	if err == nil && d.Sale.Quote != nil {
		bindRenewalTerms(inv, d.Sale.Quote)
		err = inv.Update()
	}
	if err == nil {
		_, _, err = paymentorg.Change(d.Payment, func(r *paymentorg.PaymentOrg) bool {
			if r.Invoice == inv.Id() {
				return false
			}
			r.Invoice = inv.Id()
			return true
		})
	}
	if err != nil {
		uncredited(ctx, in.Events, org.Name, in.Subject, d.Payment,
			"the first-period charge settled and its paid invoice was not recorded: "+err.Error(), sale.AmountCents, false)
		return nil, unfinished
	}
	if err := sub.Update(); err != nil {
		log.Error("subscribe: failed to update subscription after first invoice (subject=%s): %v", in.Subject, err)
	}

	sale.SubscriptionID, sale.InvoiceID = sub.Id(), inv.Id()
	if sale.BalanceCents == 0 && sub.Plan.Interval != types.OneTime {
		// Nothing is owed: a recurring plan whose row states a reload switches the
		// buyer's auto-recharge on now the first period is paid, before the receipt
		// is sealed so a retry replays it.
		sale.Reload = armSale(ctx, org, in, sale.PlanID, currency.Type(sale.Currency))
	}
	// Seal the guard with the exact success body so a retry replays it verbatim (no
	// second vault/charge/subscribe, identical response). An order's starting
	// balance is credited LAST, after this seal names it owed (no balanceId): a
	// credit that fails leaves the receipt owing it, and the same order sent again
	// completes it (complete), once.
	sealSale(rec, &sale)
	noticeSale(ctx, saleNote{
		Org: org.Name, Email: in.Email, Plan: p, Seats: sale.Seats, Sale: &sale,
		ListCents: d.List, PromoName: d.PromoName, Coupon: cpn, Test: org.TestMode(),
	})
	if sale.Replaced != "" && sale.Replaced != sub.Id() {
		was := subscription.New(db)
		if err := was.GetById(sale.Replaced); err == nil {
			_ = engine.CancelSubscription(was, false)
			_ = was.Update()
			if slug := subscriptionSlug(was); slug != sale.PlanID {
				disarm(ctx, org, in.Subject, slug)
			}
		}
	}
	if sale.BalanceCents == 0 {
		return &saleOutcome{Sale: &sale, Sub: sub, Inv: inv}, nil
	}
	return conclude(ctx, db, org, in, rec, &sale, d.Payment, sub, inv)
}

// paidBy is the paid first-period invoice payment paid for sub: the one already
// recorded, or a new one.
func paidBy(db *datastore.Datastore, sub *subscription.Subscription, payment string) (*billinginvoice.BillingInvoice, error) {
	inv := billinginvoice.New(db)
	found, err := inv.Query().Filter("PaymentRef=", payment).Filter("SubscriptionId=", sub.Id()).Get()
	switch {
	case err != nil:
		return nil, err
	case found:
		return inv, nil
	}
	return engine.CreatePaidFirstInvoice(db, sub, "card", payment)
}

// saleScope and saleKey name the one lock a subject's sale holds while it is in
// flight (subscribe): one key per subject, whatever plan or retry key it is for.
const (
	saleScope = "billing-sale:"
	saleKey   = "sale"
)

// sealSale seals the guard with a sale's receipt, so a retry under its key
// replays it.
func sealSale(rec *idempotencykey.IdempotencyKey, sale *Sale) {
	if rec == nil {
		return
	}
	if body, err := json.Marshal(sale); err == nil {
		_ = idempotencykey.Complete(rec, string(body))
	}
}

// owing reports whether a sealed receipt still owes its starting balance.
func (s *Sale) owing() bool {
	return s.BalanceCents > 0 && s.BalanceID == ""
}

// factsOf is the digest of the order a request sends — every field that says what
// is bought, as sent: the store, the plan, its level and term, the seats of every
// seat type, the starting balance, the coupon and how it is paid. Never the card
// token, which a retry mints afresh.
func factsOf(in SubscribeIn) string {
	h := sha256.New()
	fmt.Fprintf(h, "store=%s\nplan=%s\nlevel=%d\ninterval=%s\nquantity=%d\nbalance=%d\ncoupon=%s\nwallet=%t\n",
		strings.TrimSpace(in.StoreID), strings.TrimSpace(in.PlanID), in.Level, in.Interval, max(in.Quantity, 1),
		in.BalanceCents, promo.CouponCode(strings.TrimSpace(in.Coupon)), in.Wallet)
	for _, l := range in.Lines {
		fmt.Fprintf(h, "line=%s:%d\n", strings.TrimSpace(l.PlanID), l.Quantity)
	}
	return hex.EncodeToString(h.Sum(nil))
}
