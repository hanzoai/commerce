package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"hanzo.ai/commerce/api/promo"

	"hanzo.ai/commerce/billing/engine"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/idempotencykey"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/paymentmethod"
	"hanzo.ai/commerce/models/pendingintent"
	"hanzo.ai/commerce/models/plan"
	storemodel "hanzo.ai/commerce/models/store"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/payment/routing"
	types "hanzo.ai/commerce/types"
)

// subscribe is the worker: it returns the ROWS alongside the receipt, so the
// HTTP endpoint emits from the models and answers 201 or 200 as it always has, while
// the typed caller reads Sale. Two projections of one result, never two
// implementations.
//
// The order is the money order and is not incidental: everything that can refuse
// refuses BEFORE the card is touched, the idempotency guard is taken before the
// charge, the one-paid-subscription check sits AFTER the guard so a lost-response
// retry replays its receipt instead of being told it already pays, and the
// subscription is created only once the charge has settled.
func subscribe(ctx context.Context, org *organization.Organization, in SubscribeIn) (*saleOutcome, error) {
	if org == nil {
		return nil, errors.New("subscribe: no organization")
	}
	if in.Subject == "" {
		return nil, errors.New("subscribe: no subject")
	}
	if strings.EqualFold(strings.TrimSpace(in.Provider), string(processor.PayPal)) {
		in.Wallet = true
	}
	db := datastore.New(org.Namespaced(ctx))

	sourceID := strings.TrimSpace(in.SourceID)
	methodID := strings.TrimSpace(in.MethodID)
	planID := strings.TrimSpace(in.PlanID)
	if prepaidSource(sourceID) {
		// A plan is never bought from prepaid money: credits and the balance pay for
		// usage, and a plan is billed to a card every period.
		return nil, coded(saleRefused, "plan_needs_card", "a plan is bought with a card: prepaid credit and the balance pay for usage only")
	}
	// One of a new card or a saved one — except that a PaymentIntent the buyer
	// finished ("pi_…") may name the saved card it was charged on.
	if (sourceID == "") == (methodID == "") && !(sourceID != "" && strings.HasPrefix(sourceID, "pi_")) {
		return nil, saleRefusal{saleRefused, "send exactly one of sourceId (a new card) or paymentMethodId (a saved card)"}
	}
	if in.Wallet && sourceID == "" {
		return nil, saleRefusal{saleRefused, "a wallet pays with the token it minted: send it as sourceId"}
	}
	if planID == "" {
		return nil, saleRefusal{saleRefused, "planId is required"}
	}
	if in.StoreID != "" {
		s := storemodel.New(db)
		if err := s.GetById(in.StoreID); err != nil {
			return nil, saleRefusal{saleMissing, "store not found"}
		}
	}
	// The order this request sends, whole: one key sent with another order is
	// refused, and an order whose starting balance is still owed is finished by
	// sending it again, under any key and whatever the catalog says now.
	facts := factsOf(in)
	if out, ok, err := owedSale(ctx, db, org, in, facts); ok {
		return out, err
	}

	q, err := price(db, org, in, planID, sourceID)
	if err != nil {
		return nil, err
	}
	p, planID, cur, lines, qty := q.plan, q.slug, q.cur, q.lines, q.qty
	bal, seatMult, seats, chargeCents := q.balance, q.seatMult, q.seats, q.charge
	promoPercent, promoName := q.promoPercent, q.promoName
	customer := q.customer
	if in.ExpectedCents > 0 && chargeCents+bal != in.ExpectedCents {
		return nil, coded(saleRefused, "price_changed",
			fmt.Sprintf("the price is now %d (minor units) and the quote was %d; ask for the price again to confirm it", chargeCents+bal, in.ExpectedCents))
	}

	// A coupon's request shape is checked here, before anything is held. Whether
	// the coupon stands, covers this plan and is still this org's to redeem is
	// state, and is asked after the idempotency guard, for the reason the
	// one-paid-subscription check is: a lost-response retry of a sale that used
	// the last redemption must replay its receipt, not be told the coupon is
	// exhausted.
	couponCode := ""
	if raw := strings.TrimSpace(in.Coupon); raw != "" {
		couponCode = promo.CouponCode(raw)
		switch {
		case couponCode == "":
			return nil, saleRefusal{saleRefused, "coupon is not valid"}
		case !engine.BillsMonthly(p) && !promo.IsTestModeCoupon(couponCode):
			return nil, saleRefusal{saleRefused,
				fmt.Sprintf("coupon %s takes a percent off monthly periods, so it applies to monthly billing only", couponCode)}
		}
	}

	// Idempotency (money-critical). The client SHOULD send a STABLE X-Idempotency-Key
	// per checkout attempt (the SPA does), so a lost-response retry — even with a
	// FRESH single-use nonce — replays instead of vaulting + charging again. Absent a
	// key, fall back to the STABLE (store, plan, level): the single-use nonce is NOT a
	// stable key (a re-tokenized retry mints a new nonce), which is exactly the
	// double-charge to avoid. Scoped to the subject so keys never collide across tenants.
	//
	// The LEVEL is part of those facts, for the same reason the seat count is: a
	// different level is a different purchase. Keyed on the plan alone, a customer
	// who came back and moved Max from $99 to $299 inside the window would reuse
	// the first attempt's key, and the server would REPLAY the $99 charge and hand
	// back its receipt — selling the wrong thing quietly. Scoping by level keeps
	// the retry guard doing its job without letting it mask a genuine change.
	//
	// The PERIOD is one of those facts too, and the same size of one: a buyer who
	// switched Dev from monthly to annual inside the window would replay the $19
	// charge and be handed a receipt for a year. It is the RESOLVED period that
	// scopes the key, not the field as sent, because an absent interval and "month"
	// are the same purchase and must share a key rather than charge twice.
	//
	// The COUPON is one of those facts when one is sent: a buyer who retried with a
	// different code, or with none, is making a different purchase. It is absent
	// from the facts when no coupon is sent, so a coupon-less sale keys exactly as
	// it always has.
	guard := in.IdempotencyKey
	if guard == "" {
		facts := "store:" + in.StoreID + ":plan:" + planID +
			":level:" + strconv.Itoa(in.Level) + ":interval:" + string(p.Interval)
		if couponCode != "" {
			facts += ":coupon:" + couponCode
		}
		// A team's other seat types are facts too: another mix is another purchase.
		for _, l := range lines {
			facts += ":line:" + l.Plan + ":" + strconv.Itoa(l.Quantity)
		}
		// So is a starting balance: another balance is another payment.
		if bal > 0 {
			facts += ":balance:" + strconv.FormatInt(bal, 10)
		}
		guard = windowKey(facts)
	}
	// The Square idempotency key is derived from the SAME stable guard key (never the
	// single-use nonce), so Square itself de-dups the money move even if the local
	// guard store is unavailable OR two submits race — the definitive backstop.
	squareKey := gatewayKey("subscribe", in.Subject, guard)

	rec, replay, gerr := idempotencykey.Begin(db, "billing-subscribe:"+in.Subject+":"+in.StoreID, guard)
	if gerr == nil && rec.Facts != "" && rec.Facts != facts {
		// A key names one order. The same key sent with another order — more
		// seats, another mix of them, another balance, plan, term or coupon — is
		// refused rather than answered with the first order's receipt.
		return nil, saleRefusal{saleHeld, "this X-Idempotency-Key was used for another order: send a new key for a new order"}
	}
	if gerr != nil {
		// Guard store unavailable. Proceed WITHOUT the local guard: the stable Square
		// idempotency key above still makes the CHARGE exactly-once at the processor,
		// so a retry can't double-charge (at worst a duplicate sub row, far less
		// severe than a double charge) rather than block a legitimate first subscribe.
		log.Error("subscribe idempotency Begin failed (subject=%s): %v", in.Subject, gerr)
		rec = nil
	} else if replay {
		if rec.Status != idempotencykey.StatusCompleted || rec.Response == "" {
			return nil, saleRefusal{saleHeld, "subscription already in progress"}
		}
		return &saleOutcome{Replayed: json.RawMessage(rec.Response)}, nil
	} else {
		rec.Facts = facts
	}
	if rec == nil && bal > 0 {
		// An order's starting balance is owed between its charge and its credit,
		// and the guard is what finishes it: without one, nothing is charged.
		return nil, saleRefusal{saleUnavailable, "billing could not be reached; nothing was charged, try again"}
	}
	// abandon releases the guard on pre-charge failures where no money moved, so a
	// later attempt is not wedged. A guard a stopped sale marked after its charge
	// (draftOf) holds that payment's sale, and is never released.
	abandon := func() {
		if rec != nil && rec.RecoveryPoint == "" {
			_ = rec.Delete()
		}
	}

	// ONE SALE PER SUBJECT IN FLIGHT, whatever key it came under. The guard above
	// is one key's; an order sent twice under two keys (two tabs, a key minted per
	// click) is two keys, and the one-paid-subscription check below reads the
	// subscriptions before either has written its own, so both would pass it and
	// both be charged. This lock is taken atomically and held until the sale
	// returns, so the second finds the first in flight, and once the first has
	// written its subscription the check below refuses the second by name. A store
	// that cannot be asked refuses the sale, with nothing charged.
	lease, lerr := holdSale(db, in.Subject)
	if lerr != nil {
		abandon()
		return nil, lerr
	}
	defer lease.Release()

	// A sale under this key stopped after its charge settled: it is finished from
	// what it recorded then, never charged or refused again.
	if d := draftOf(rec); d != nil {
		sub, err := opened(db, in.Subject, org.TestMode(), d.Payment)
		if err != nil {
			return nil, unfinished
		}
		return sell(ctx, db, org, in, rec, p, sub, qty, lines, d)
	}

	// ONE PAID SUBSCRIPTION PER SUBJECT — refused BEFORE the card is touched.
	//
	// This endpoint only ever STARTED a subscription: it charged, then called
	// createSubscription unconditionally, and nothing looked for one the subject
	// already had. The idempotency guard did not help — it keys on (subject, store,
	// plan), so a DIFFERENT plan is a different key and replays nothing. A paying
	// Pro customer clicking Upgrade on Max was therefore charged $99 in full, got a
	// SECOND active subscription, and kept renewing the first one. billingSubscription
	// explains why a second row also shadows the first's allotment.
	//
	// Refusing is the honest answer rather than the complete one: MOVING the
	// subscription is what the customer asked for, and doing that correctly means
	// pricing a mid-period change (what is owed today versus at renewal), which is a
	// policy decision this act cannot invent. PATCH /v1/billing/subscriptions/:id is
	// where a move belongs, and it currently refuses an allotment increase without
	// mint credentials precisely because engine.ChangePlan swaps the plan for free.
	// Until that endpoint can charge, a customer who wants a different tier is told so by
	// name — which is strictly better than being billed twice for it.
	//
	// It sits AFTER the idempotency guard on purpose. A retry carrying the SAME key
	// is a lost-response retry of the attempt that created the subscription, and it
	// must replay that receipt — asking first would answer a conflict to the customer
	// whose payment actually went through.
	held, err := billingSubscription(db, in.Subject, org.TestMode())
	if err != nil {
		abandon()
		return nil, saleRefusal{saleUnavailable, "the subscriptions could not be read; nothing was charged, try again"}
	}
	testModeCoupon := promo.IsTestModeCoupon(couponCode)
	if testModeCoupon && !promo.TestModeAllowed(in.Subject, in.Email) {
		abandon()
		return nil, saleRefusal{saleRefused, couponRefusal(couponCode, p.Slug, promo.CouponUnknown)}
	}
	// A card plan already waiting to start is this subject's next plan, so a second
	// one is refused as a second paid plan is. Test-mode QA checkouts bypass
	// subscription conflict guards because they never touch or replace subscriptions.
	starts := time.Time{}
	if !testModeCoupon {
		waiting, err := scheduledFor(db, in.Subject, org.TestMode())
		if err != nil {
			abandon()
			return nil, saleRefusal{saleUnavailable, "the subscriptions could not be read; nothing was charged, try again"}
		}
		if waiting != nil {
			abandon()
			return nil, saleRefusal{saleHeld, fmt.Sprintf(
				"this account's %q plan already starts by card on %s (subscription %s); cancel it to buy another",
				subscriptionSlug(waiting), waiting.PeriodStart.UTC().Format(time.DateOnly), waiting.Id())}
		}
		// A plan paid outside checkout, or one the balance used to renew, does not renew
		// by card. Bought by card while it runs, the card plan starts when it ends, so
		// nothing is paid twice: the card is kept now and charged at that start.
		if held != nil && followed(held) {
			starts = held.PeriodEnd
		}
		switch {
		case starts.IsZero():
		case in.Wallet:
			abandon()
			return nil, saleRefusal{saleRefused, fmt.Sprintf(
				"this account's plan runs to %s, and a plan that starts then is charged to a card on file: a wallet keeps none, so pay with a card",
				starts.UTC().Format(time.DateOnly))}
		case bal > 0:
			abandon()
			return nil, coded(saleRefused, "balance_out_of_range", fmt.Sprintf(
				"this account's plan runs to %s and the card plan starts then, charging nothing today, so it takes no starting balance",
				starts.UTC().Format(time.DateOnly)))
		case couponCode != "":
			abandon()
			return nil, saleRefusal{saleRefused, fmt.Sprintf(
				"this account's plan runs to %s and the card plan starts then, charging nothing today; a coupon is redeemed on a charge made today",
				starts.UTC().Format(time.DateOnly))}
		}
		if held != nil && starts.IsZero() {
			heldSlug := held.Plan.Slug
			if heldSlug == "" {
				heldSlug = held.PlanId
			}
			isYear := in.Interval == types.Yearly
			heldYear := held.Plan.Interval == types.Yearly || string(held.Plan.Interval) == "year"
			samePlan := (heldSlug == planID || held.PlanId == planID) && held.Plan.Price == p.Price
			sameInterval := (isYear == heldYear)
			sameQty := in.Quantity <= 1 || held.Quantity == in.Quantity
			// A trial opened before commerce stopped selling them converts to nothing, so
			// its holder buys the plan like anyone else: the sale replaces the trial once
			// its payment settles.
			if held.Status != subscription.Trialing && samePlan && sameInterval && sameQty {
				abandon()
				return nil, saleRefusal{saleHeld, fmt.Sprintf(
					"this account already pays for the %q plan (subscription %s); change that subscription instead of buying a second one",
					heldSlug, held.Id())}
			}
		}
	}

	slug := p.Slug
	if slug == "" {
		slug = planID
	}

	// The coupon, resolved now that the guard is held: it must stand, cover this
	// plan, and not have been redeemed by this org. Its percent comes off what
	// the promo left, through the function the invoice prices with, so the charge
	// equals the first invoice's AmountDue. The subscription is granted it for its
	// first months (engine.Grant), so the renewals inside them bill it too and
	// every renewal after them bills the catalog price.
	cpn := engine.Coupon{}
	var couponPlans []string
	if couponCode != "" {
		if testModeCoupon {
			cpn = engine.Coupon{Code: promo.TestModeCoupon, Percent: 99, Month: 1, Months: 1}
			chargeCents = promo.TestModePriceCents
			bal = 0
		} else {
			offer, reason := promo.FindCoupon(ctx, couponCode, time.Now())
			if reason == "" && !everyLine(slug, lines, offer.AppliesTo) {
				reason = promo.CouponNotApplicable
			}
			if reason != "" {
				abandon()
				return nil, saleRefusal{saleRefused, couponRefusal(couponCode, slug, reason)}
			}
			if promo.Redeemed(ctx, couponCode, org.Name) {
				abandon()
				return nil, saleRefusal{saleHeld, fmt.Sprintf("%v (%s)", promo.ErrCouponRedeemedByOrg, couponCode)}
			}
			cpn, couponPlans = offer.Coupon(), offer.Plans
			chargeCents = engine.Discounted(chargeCents, cpn.Percent)
			if chargeCents <= 0 {
				abandon()
				return nil, saleRefusal{saleRefused,
					fmt.Sprintf("coupon %s leaves nothing to charge for plan %q, and a card sale must charge something", couponCode, planID)}
			}
		}
	}
	listCents := int64(p.Price)*seatMult + lineCents(lines)
	// What the receipt says of the sale beside its money: the paid plan it
	// replaces, if any.
	replaced := ""
	if held != nil {
		replaced = held.Id()
	}

	if err := WaitRuntimeReady(ctx); err != nil {
		abandon()
		return nil, saleRefusal{saleUnchargeable, "payment processors are still initializing; please retry"}
	}

	if in.Wallet {
		return walletSale(ctx, db, org, in, walletTerms{
			plan: p, planID: planID, slug: slug, qty: qty, seats: seatMult, lines: lines,
			charge: chargeCents, list: listCents, cur: cur, coupon: cpn, couponPlans: couponPlans,
			promoPercent: promoPercent, promoName: promoName, customer: customer,
			sourceID: sourceID, guard: guard, rec: rec, abandon: abandon,
		})
	}

	// Resolve the card to charge. A fresh nonce is vaulted through saveCard (the
	// ONE constructor — validates by vaulting, stamps brand/last4, and returns
	// the existing row instead of stacking a duplicate); a paymentMethodId names
	// a card the subject already saved, charged directly with nothing re-entered.
	reg := processorsForOrg(org)
	cp, ok := cardVaultFrom(reg, processor.ProcessorType(strings.ToLower(strings.TrimSpace(in.Provider))))
	if !ok {
		abandon()
		return nil, saleRefusal{saleUnchargeable, "no card-on-file payment processor available for this organization"}
	}
	var pm *paymentmethod.PaymentMethod
	fresh := false // whether THIS request vaulted a new card (decline cleanup)
	// A PaymentIntent the buyer authenticated in the browser is the source of the
	// retry that finishes a sale whose card needed its bank ("pi_…"): the card it
	// was charged on is the one already saved.
	finished := ""
	if strings.HasPrefix(sourceID, "pi_") {
		finished = sourceID
		// Only an intent registered for THIS sale — a plan's, this buyer's, for this
		// amount — finishes it: a top-up's is a wallet's, and an unregistered one was
		// never sent to the buyer's bank by this sale.
		if reg, found, rerr := pendingintent.Get(finished); rerr != nil || !found || reg.Purpose != pendingintent.Sale ||
			!strings.EqualFold(reg.Subject, in.Subject) || reg.Cents != chargeCents+bal {
			abandon()
			return nil, saleRefusal{saleDeclined, "this payment was not made for this purchase"}
		}
	}
	if finished != "" && methodID == "" {
		var ierr error
		if pm, ierr = cardOfIntent(ctx, db, reg, in.Subject, finished); ierr != nil {
			abandon()
			return nil, saleRefusal{saleDeclined, "this payment was not made for this account"}
		}
	} else if methodID != "" {
		pm = paymentmethod.New(db)
		if err := pm.GetById(methodID); err != nil {
			abandon()
			return nil, fmt.Errorf("%w: %v", errNoMethod, err)
		}
		// The subject is the pinned caller; another subject's method inside the org
		// is unreachable — the same answer as one that does not exist, so nothing
		// here is an existence oracle.
		if pm.CustomerId != in.Subject && pm.UserId != in.Subject {
			abandon()
			return nil, errNoMethod
		}
		if strings.TrimSpace(pm.ProviderRef) == "" || customerIDOf(pm) == "" {
			abandon()
			return nil, errMethodUnchargeable
		}
	} else {
		var err error
		pm, fresh, err = saveCard(ctx, db, cp, in.Subject, payerFor(org, in.Subject, PayerIn{Name: in.Name, Email: in.Email, Phone: in.Phone, Address: in.BillingAddress}), sourceID)
		if err != nil {
			abandon()
			return nil, saleRefusal{saleDeclined, parseCardDeclineReason(&processor.PaymentResult{ErrorMessage: err.Error()}, err)}
		}
	}
	if finished != "" {
		methodID = pm.Id() // the card is a saved one from here on
	}
	// unvault removes a card vaulted BY THIS REQUEST when the sale ends without
	// taking money, so the attempt leaves no orphan — but a card the customer
	// already had on file (saved earlier, or the dedupe match) is theirs and stays.
	unvault := func() {
		if fresh {
			_ = cp.RemovePaymentMethod(ctx, customerIDOf(pm), pm.ProviderRef)
			_ = pm.Delete()
		}
	}

	if !starts.IsZero() {
		return scheduleSale(ctx, db, org, in, rec, p, pm, held, starts, saleTerms{
			planID: planID, slug: slug, qty: qty, lines: lines, seats: seats, charge: chargeCents,
			list: listCents, cur: cur, promoPercent: promoPercent, promoName: promoName, customer: customer,
		}, unvault, abandon)
	}

	// The coupon's use is RESERVED before the card is charged, under the coupon's
	// lock: the redemption rows for this org and this card are written and the use
	// counted against the limit, so two buyers racing for the last use cannot both
	// be charged for it. A card that already redeemed the code is refused here,
	// once the card is known and before any money moves. A decline gives the use
	// back; once the charge settles it is spent, whatever happens after.
	var hold *promo.Hold
	if cpn.Code != "" && !promo.IsTestModeCoupon(cpn.Code) {
		h, herr := promo.Reserve(ctx, cpn.Code, org.Name, instrumentOf(pm), time.Now())
		if herr != nil {
			unvault()
			abandon()
			return nil, holdRefusal(cpn.Code, herr)
		}
		hold = h
	}

	// Charge the SAVED card (card-on-file id + Square customer id) for the first
	// period at the server-authoritative price × seats, and the order's starting
	// balance with it — one payment — with the stable Square idempotency key.
	// All-or-nothing: on a decline no subscription is created and nothing is
	// credited.
	// What the buyer sees on their statement line and receipt: the plan, how many
	// seats, and the period it pays from.
	desc := fmt.Sprintf("Subscription %s — first period, %d seat%s, %s", p.Name, seatMult, plural(seatMult), time.Now().UTC().Format("Jan 2 2006"))
	if bal > 0 {
		desc = fmt.Sprintf("Subscription %s — first period and starting usage balance, %d seat%s, %s", p.Name, seatMult, plural(seatMult), time.Now().UTC().Format("Jan 2 2006"))
	}
	// A finished intent is spent for good: the card is charged by naming it, once.
	var spent *idempotencykey.IdempotencyKey
	if finished != "" {
		g, replayed, gerr := idemBegin(webhookGuardDB(ctx), "billing-intent", finished)
		switch {
		case gerr != nil:
			hold.Release()
			abandon()
			return nil, saleRefusal{saleUnavailable, "billing is temporarily unavailable; please retry"}
		case replayed:
			hold.Release()
			abandon()
			return nil, saleRefusal{saleHeld, "this payment was already applied"}
		}
		spent = g
	}
	if finished == "" && providerOf(pm) == processor.Stripe {
		if cerr := atCap(in.Subject); cerr != nil {
			hold.Release()
			abandon()
			return nil, saleRefusal{saleDeclined, cerr.Error()}
		}
	}
	// Billed in the buyer's currency when the policy resolves one for their country and
	// the card's processor can present it: the locked quote the buyer was shown is what
	// is charged, and the plan stays dollars. A sale finished after the bank's step is
	// charged as it was registered. Anything else stays in the plan's currency.
	var lq *routing.Quote
	switch {
	case finished != "":
		if rg, found, _ := pendingintent.Get(finished); found && rg.PaidCurrency != "" {
			lq = quoteOfIntent(rg)
		}
	case providerOf(pm) == processor.Stripe && cur == currency.USD && strings.TrimSpace(in.Country) != "":
		var rerr error
		if lq, rerr = saleQuote(ctx, org, in, chargeCents+bal); rerr != nil {
			hold.Release()
			unvault()
			abandon()
			return nil, saleRefusal{saleRefused, rerr.Error()}
		}
	}
	var res *processor.PaymentResult
	switch {
	case finished != "" && lq != nil:
		res, err = chargeFinished(ctx, reg, pm, finished, lq.Amount, currency.Type(lq.Currency), desc)
	case finished != "":
		res, err = chargeFinished(ctx, reg, pm, finished, chargeCents+bal, cur, desc)
	case lq != nil:
		res, err = chargeSavedCardAt(ctx, reg, pm, lq.Amount, currency.Type(lq.Currency), squareKey+":"+lq.Currency, desc, true, lq.QuoteID)
	default:
		res, err = chargeSavedCard(ctx, reg, pm, chargeCents+bal, cur, squareKey, desc, true)
	}
	// A buyer who comes back after the rate lock lapsed, and whose payment did not go
	// through, is re-quoted and shown the new amount before they authorize anything.
	if finished != "" && lq != nil && (err != nil || res == nil || !res.Success) && lq.LockExpiresAt > 0 && time.Now().Unix() >= lq.LockExpiresAt {
		hold.Release()
		abandon()
		msg := "the rate locked for this payment has lapsed; start the purchase again to see the new price"
		fresh := in
		fresh.QuotedAmount, fresh.QuotedCurrency = 0, "" // the price now, not a comparison with the old one
		if nq, qerr := saleQuote(ctx, org, fresh, chargeCents+bal); qerr == nil && nq != nil {
			msg = fmt.Sprintf("the rate locked for this payment has lapsed; the price is now %d %s (minor units, %d decimals); confirm it to continue", nq.Amount, nq.Currency, nq.Decimals)
		}
		return nil, saleRefusal{saleRefused, msg}
	}
	// The card needs its bank: the intent is recorded for its buyer (the sale is
	// finished by the retry, or the intent refunded if it never is), the card
	// stays saved, and the answer is the step, not a decline.
	if actionOf(res, err) != nil {
		var rerr error
		if lq != nil && finished == "" {
			rerr = registerQuotedAction(res, err, org, in.Subject, pendingintent.Sale, "", chargeCents+bal, lq)
		} else {
			rerr = registerAction(res, err, org, in.Subject, pendingintent.Sale, chargeCents+bal, cur)
		}
		if rerr != nil {
			hold.Release()
			abandon()
			return nil, saleRefusal{saleDeclined, rerr.Error()}
		}
		hold.Release()
		abandon()
		return nil, saleRefusal{saleDeclined, authRequiredIn(res, err)}
	}
	// A Stripe call that got NO answer may have charged the card: the attempt, its
	// card and its coupon use stay as they are, and the buyer is told to wait.
	if err != nil && providerOf(pm) == processor.Stripe && !answered(err) {
		log.Error("RECONCILE: Stripe sale for %s got no answer; the attempt stays held: %v", in.Subject, err)
		return nil, saleRefusal{saleUnavailable, "the payment could not be confirmed and may have gone through; check your plan before trying again"}
	}
	if err != nil || res == nil || !res.Success {
		hold.Release()
		unvault()
		abandon()
		log.Error("saved-card charge failed for subscribe (subject=%s): %v", in.Subject, err)
		return nil, saleRefusal{saleDeclined, parseCardDeclineReason(res, err)}
	}

	// The charged card is the subscription's default from here on.
	if !pm.IsDefault {
		pm.IsDefault = true
		if err := pm.Update(); err != nil {
			log.Error("subscribe: failed to mark method %s default (subject=%s): %v", pm.Id(), in.Subject, err)
		}
	}

	// The payment is recorded before anything else is written: its order, with the
	// starting balance it owes, beside the receipt the sale will answer. From here
	// every step is keyed on the payment, so a sale that stops part-way is
	// finished by the same order sent again (draftOf), and a refund or a dispute
	// that arrives meanwhile is netted against the credit rather than lost.
	d := &draft{
		Via:     string(providerOf(pm)),
		Payment: res.ProcessorRef,
		Sale: Sale{
			PlanID:          planID,
			Level:           in.Level,
			Interval:        p.Interval,
			PaymentMethodID: pm.Id(),
			AmountCents:     chargeCents + bal,
			BalanceCents:    bal,
			Seats:           seats,
			Category:        p.Category,
			Replaced:        replaced,
			Currency:        string(cur),
			Status:          "ok",
			Coupon:          cpn.Code,
			CouponPercent:   cpn.Percent,
			CouponMonths:    cpn.Months,
			Quote:           lq,
		},
		List:        listCents,
		Promo:       promoPercent,
		PromoName:   promoName,
		Customer:    customer,
		CouponPlans: couponPlans,
	}
	if err := enter(org, in, rec, d); err != nil {
		uncredited(ctx, in.Events, org.Name, in.Subject, d.Payment, "the charge settled and the sale could not record it: "+err.Error(), chargeCents+bal, false)
		return nil, unfinished
	}
	if finished != "" {
		if spent != nil {
			_ = idempotencykey.Complete(spent, d.Payment)
		}
		_, _ = pendingintent.Settle(finished)
	}
	return sell(ctx, db, org, in, rec, p, nil, qty, lines, d)
}

// priced is an order priced from the catalog: the plan at the level and period
// asked for, its currency, the team's other seat types, the seats, the starting
// balance and the first period's charge under the current promotion. The card
// sale and the invoice sale price an order through it, so both charge the same.
type priced struct {
	plan                     *plan.Plan
	slug                     string
	cur                      currency.Type
	lines                    []subscription.Line
	qty                      int
	balance, seatMult, seats int64
	charge                   int64
	promoPercent             int
	promoName                string
	// customer is the price staff agreed this subject pays for one seat of the
	// plan each period (customerprice); 0 when none was.
	customer int64
}
