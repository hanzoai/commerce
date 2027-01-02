package billing

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/account"

	"hanzo.ai/commerce/api/promo"
	"hanzo.ai/commerce/billing/creditledger"
	"hanzo.ai/money"

	"hanzo.ai/commerce/billing/engine"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/events"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/billinginvoice"
	"hanzo.ai/commerce/models/idempotencykey"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/paymentmethod"
	"hanzo.ai/commerce/models/paymentorg"
	"hanzo.ai/commerce/models/pendingintent"
	"hanzo.ai/commerce/models/plan"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment/processor"
	pkgauth "hanzo.ai/commerce/pkg/auth"
	types "hanzo.ai/commerce/types"
	"hanzo.ai/commerce/util/json/http"
)

// owedSale finishes an order whose starting balance is still owed when this
// request is that order: the same facts, under any key. It is asked before the
// catalog is read, so neither a new key nor an edit of the plan since strands the
// money the order paid. Only an order buys a balance, so a request that buys none
// asks nothing.
func owedSale(ctx context.Context, db *datastore.Datastore, org *organization.Organization, in SubscribeIn, facts string) (*saleOutcome, bool, error) {
	if in.BalanceCents <= 0 {
		return nil, false, nil
	}
	orders, err := paymentorg.Orders(org.Name, in.Subject)
	if err != nil {
		return nil, true, saleRefusal{saleUnavailable, "billing could not be reached; nothing was charged, try again"}
	}
	for _, payment := range orders {
		po, found, err := paymentorg.Get(payment)
		if err != nil || !found {
			continue
		}
		rec := idempotencykey.New(db)
		if rec.Get(db.NewKey(rec.Kind(), po.Order, 0, nil)) != nil || rec.Facts != facts ||
			rec.Status != idempotencykey.StatusCompleted {
			continue
		}
		var sale Sale
		if json.Unmarshal([]byte(rec.Response), &sale) != nil || !sale.owing() {
			continue
		}
		out, err := complete(ctx, db, org, in, rec, &sale, payment)
		return out, true, err
	}
	return nil, false, nil
}

// complete finishes a sale whose starting balance was owed when its receipt was
// sealed: it credits what the payment's record says is owed now (endow), switches
// the plan's reload on, seals the receipt with the credit, and answers it as the
// sale — the first answer was the failure. It holds the subject's sale lease, so it
// never runs beside the sale it completes.
func complete(ctx context.Context, db *datastore.Datastore, org *organization.Organization, in SubscribeIn, rec *idempotencykey.IdempotencyKey, sale *Sale, payment string) (*saleOutcome, error) {
	lease, err := holdSale(db, in.Subject)
	if err != nil {
		return nil, err
	}
	defer lease.Release()
	var sub *subscription.Subscription
	if s := subscription.New(db); s.GetById(sale.SubscriptionID) == nil {
		sub = s
	}
	var inv *billinginvoice.BillingInvoice
	if i := billinginvoice.New(db); i.GetById(sale.InvoiceID) == nil {
		inv = i
	}
	return conclude(ctx, db, org, in, rec, sale, payment, sub, inv)
}

// conclude credits an order's starting balance as its payment's record now stands
// (endow), then switches the plan's reload on — only once the balance is credited,
// and only for a payment no refund or dispute took back — and seals the receipt
// with the credit: the amount that reached the wallet and its receipt. A balance
// refunds and disputes took in full is credited nothing, and the receipt then
// owes nothing.
func conclude(ctx context.Context, db *datastore.Datastore, org *organization.Organization, in SubscribeIn, rec *idempotencykey.IdempotencyKey, sale *Sale, payment string, sub *subscription.Subscription, inv *billinginvoice.BillingInvoice) (*saleOutcome, error) {
	cur := currency.Type(sale.Currency)
	po, err := endow(ctx, in.Events, org, db, cur, payment)
	if err != nil {
		return nil, err
	}
	sale.BalanceCents, sale.BalanceID = po.Credit, po.Deposit
	if po.Taken() == 0 {
		sale.Reload = armSale(ctx, org, in, sale.PlanID, cur)
	}
	sealSale(rec, sale)
	return &saleOutcome{Sale: sale, Sub: sub, Inv: inv}, nil
}

// paymentScope names the lease a payment is changed under: the credit of an
// order's starting balance, and every refund and dispute of the payment, one at a
// time.
const paymentScope = "billing-payment:"

// paymentWait is how long a refund or a dispute of a payment waits for another
// change of it to finish: each holds the lease for one read and a few writes, so
// deliveries that arrive together are applied one after the other, not refused. A
// sale crediting the payment does not wait: its buyer is answered at once, and
// sends the order again.
const paymentWait = 3 * time.Second

// holdPayment takes payment's lease, waiting up to paymentWait for its holder;
// held=false means it was still held then.
func holdPayment(db *datastore.Datastore, payment string) (*idempotencykey.Lease, bool, error) {
	return hold(db, paymentScope, payment)
}

// hold takes the lease on (scope, key), waiting up to paymentWait for its holder.
func hold(db *datastore.Datastore, scope, key string) (*idempotencykey.Lease, bool, error) {
	for wait := time.Duration(0); ; wait += 25 * time.Millisecond {
		lease, held, err := idempotencykey.Hold(db, scope, key)
		if err != nil || held || wait >= paymentWait {
			return lease, held, err
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// endow credits an order's starting balance to its wallet as the payment's record
// stands, under the payment's lease so no refund or dispute of it is applied
// beside. The credit is decided once (paymentorg.PaymentOrg.Decide): the balance
// less what refunds took — final, so netted — with every dispute's standing take
// moved to the wallet, to be taken from it once the credit lands, so a dispute won
// later is given back through the ledger that took it, once. A refund is either
// netted in the credit or taken after it (takeOrder), never neither. The decided
// credit then lands (land). A credit already decided is landed again, which
// credits nothing twice, and one refunds took in full credits nothing.
func endow(ctx context.Context, ev *events.Client, org *organization.Organization, db *datastore.Datastore, cur currency.Type, payment string) (*paymentorg.PaymentOrg, error) {
	lease, held, err := idempotencykey.Hold(db, paymentScope, payment)
	switch {
	case err != nil:
		return nil, owedBalance
	case !held:
		return nil, saleRefusal{saleHeld, "a refund or a dispute of this payment is being recorded; send the order again in a moment"}
	}
	defer lease.Release()
	po, found, err := paymentorg.Change(payment, func(r *paymentorg.PaymentOrg) bool {
		return r.Decide()
	})
	switch {
	case err != nil:
		return nil, owedBalance
	case !found:
		uncredited(ctx, ev, org.Name, "", payment, "the order's payment is not on record, so its starting balance was not credited", 0, true)
		return nil, saleRefusal{saleUnsettled, "the order's payment is not on record, so its starting balance was not credited"}
	}
	return land(ctx, ev, org, db, cur, po, payment)
}

// land puts an order's decided credit into both books, once: the deposit in
// commerce's own (fund) and the ledger the spend gate reads (bank), both keyed on
// the payment, then records the credit's receipt on the payment's record. Then
// every take moved to the wallet and not given back is taken from it, once each
// (clawback). org is the payer's, and only read to credit. The caller holds the
// payment's lease.
func land(ctx context.Context, ev *events.Client, org *organization.Organization, db *datastore.Datastore, cur currency.Type, po *paymentorg.PaymentOrg, payment string) (*paymentorg.PaymentOrg, error) {
	if po.Credit > 0 && po.Deposit == "" {
		id, err := fund(ctx, ev, org, db, po.Subject, po.Credit, cur, processor.ProcessorType(cmp.Or(po.Via, string(processor.Square))), payment)
		if err != nil {
			return nil, owedBalance
		}
		if err := bank(ctx, org, po.Subject, cur, receipt{ProcessorRef: payment, AmountCents: po.Credit}, "starting balance"); err != nil {
			uncredited(ctx, ev, org.Name, po.Subject, payment, "the order's starting balance was not credited to the spendable balance: "+err.Error(), po.Credit, false)
			return nil, owedBalance
		}
		if po, _, err = paymentorg.Change(payment, func(r *paymentorg.PaymentOrg) bool {
			r.Deposit = id
			return true
		}); err != nil {
			return nil, owedBalance
		}
	}
	for _, t := range po.Takes {
		if !t.Moved || t.Restored || t.Cents <= 0 {
			continue
		}
		in := creditledger.ClawbackInput{
			Org: po.Org, Subject: po.Subject, Payment: payment,
			Ref: t.Ref, AmountCents: t.Cents, Reason: t.Ref, Test: po.Test,
		}
		if err := clawback(ctx, db, in, cur, false); err != nil {
			log.Error("RECONCILE: payment %s: %v", payment, err)
			return nil, owedBalance
		}
	}
	return po, nil
}

// couponRefusal is the sentence a buyer reads when the coupon they sent cannot
// be used for this plan, by the reason the plans quote names.
func couponRefusal(code, slug, reason string) string {
	switch reason {
	case promo.CouponExpired:
		return fmt.Sprintf("coupon %s has expired", code)
	case promo.CouponExhausted:
		return fmt.Sprintf("coupon %s has been fully redeemed", code)
	case promo.CouponNotApplicable:
		return fmt.Sprintf("coupon %s does not apply to plan %q", code, slug)
	}
	return fmt.Sprintf("coupon %s is not valid", code)
}

// orderRefusal is why a sale breaks the order terms the plan's row states, and its
// code ("org_required" or "balance_out_of_range"), or "" when it keeps them.
//
// A row whose limits state how an organization orders it (plan.Limits Ordered) is
// an organization's plan, so it is bought for the organization's own account and
// never for a member's wallet. The endpoint resolved Subject from the caller's own
// credential, and only an admin of the organization (or the platform) resolves to
// its account, so this is where an order from anyone else is refused, before
// anything is held or charged.
//
// A starting balance is whole dollars, no more than the row's balanceCeiling, and
// bought with a card in the payment that charges today: not from prepaid money,
// not by a wallet token (kept nowhere, so there is no card to stand behind the
// credit). A row that states no ceiling takes none.
func orderRefusal(org *organization.Organization, p *plan.Plan, slug string, in SubscribeIn, source string) (code, why string) {
	l := p.Limits
	if l.Ordered() && !strings.EqualFold(in.Subject, org.Name) {
		return "org_required", fmt.Sprintf("plan %q is ordered by an organization: an admin of %s buys it for the organization", slug, org.Name)
	}
	const balance = "balance_out_of_range"
	bal := in.BalanceCents
	switch {
	case bal == 0:
		return "", ""
	case bal < 0 || bal%100 != 0:
		return balance, "balanceCents is a whole number of dollars, 0 or more"
	case l == nil || l.BalanceCeiling == nil || *l.BalanceCeiling <= 0:
		return balance, fmt.Sprintf("plan %q takes no starting balance", slug)
	case bal > int64(*l.BalanceCeiling)*100:
		return balance, fmt.Sprintf("plan %q takes a starting balance of at most $%d (got $%d)", slug, *l.BalanceCeiling, bal/100)
	case in.Wallet:
		return balance, "a starting balance is bought with a card: send sourceId or paymentMethodId"
	}
	return "", ""
}

// holdRefusal is a coupon reservation's refusal as a sale refusal: the coupon
// no longer standing is the request's 400, an org or card that already redeemed
// it, or another code of its campaign, is a 409, and a store that could not
// record the use is the sale failing.
func holdRefusal(code string, err error) error {
	var cr promo.CouponRefusal
	switch {
	case errors.As(err, &cr):
		return saleRefusal{saleRefused, couponRefusal(code, "", cr.Reason)}
	case errors.Is(err, promo.ErrCouponRedeemedByOrg), errors.Is(err, promo.ErrCouponRedeemedByCard), errors.Is(err, promo.ErrCouponCampaignRedeemed):
		return saleRefusal{saleHeld, fmt.Sprintf("%v (%s)", err, code)}
	}
	return fmt.Errorf("coupon %s: the use was not recorded, so the card was not charged: %w", code, err)
}

// instrumentOf is a saved card's identity across orgs and vaults, for the
// one-use-per-card rule: the processor's fingerprint of the card number, else
// its brand, last four and expiry, else the vaulted card itself.
func instrumentOf(pm *paymentmethod.PaymentMethod) string {
	if fp := metaStr(pm, "fingerprint"); fp != "" {
		return "fp:" + fp
	}
	if c := pm.Card; c != nil && c.Brand != "" && c.Last4 != "" {
		return fmt.Sprintf("card:%s:%s:%d/%d", strings.ToLower(c.Brand), c.Last4, c.ExpMonth, c.ExpYear)
	}
	return "ref:" + strings.TrimSpace(pm.ProviderRef)
}

// SubscribeWithCard vaults a Square card nonce as a reusable card-on-file, charges
// it for the plan's FIRST period at the SERVER-AUTHORITATIVE catalog price, and
// creates the subscription — all server-side, in one transaction of intent.
//
//	POST /v1/billing/subscribe/card
//
// Body: { sourceId | paymentMethodId, planId, userId?, quantity?, lines?, level?, interval?, currency?, coupon?, balanceCents? }
// — lines are a team's other seat types, [{planId, quantity}]: a team of one
// standard and one premium seat is planId "team", quantity 1, lines
// [{"planId":"team-premium","quantity":1}], charged both seats' prices
// — NO client price: the price is the plan's catalog price, always. coupon is a
// plan coupon code for a percent off the first months it names, monthly only.
// balanceCents is an organization's starting usage balance, charged in the same
// payment and credited to its prepaid balance: whole dollars, at most the row's
// limits.balanceCeiling (orderRefusal).
// Header (optional): X-Idempotency-Key — a retry/double-submit with the same key
// (or, absent a key, the same store/plan/level inside a window) never
// double-charges: it replays the first result verbatim.
// Returns: { subscriptionId, invoiceId, planId, level, interval, paymentMethodId, amountCents, balanceCents?, balanceId?, seats, category, replaced?, currency, status, coupon?, couponPercent?, couponMonths?, reload? }
//
// Everything below the bind is reading values off the request and handing them to
// Subscribe: the buyer bounded to the caller's own org, the retry key from the
// header, the buyer's email and the KMS and analytics clients from the request
// locals, and the platform promo, which needs a request to read and so is
// resolved here rather than inside the act.
func SubscribeWithCard(c *zip.Ctx) error {
	// The OK form, for the reason orgBillingKey states: GetOrganization
	// MustGet-PANICS on a missing org, and this handler is reachable without one.
	// IAMTokenRequired deliberately FALLS THROUGH without setting the local when
	// the gateway named no principal (`ownerID == "" || userID == ""`), so legacy
	// auth still gets its turn — every other billing read tolerates that; this
	// endpoint dereferenced it and took the whole request down at line one.
	//
	// Measured in production 2026-08-06: the panic recovered as a bare 500 with no
	// body, so the console could not say what went wrong, and `zero subscriptions
	// exist platform-wide` was the visible symptom. It also starves the serving
	// plane — ai's funding gate requires a confirmed paying subscriber for any
	// prepaid SKU and fails closed, so with no subscription anywhere every prepaid
	// model is refused for everyone.
	org, ok := middleware.GetOrganizationOK(c)
	if !ok || org == nil {
		return http.Fail(c, 401, "sign in to subscribe", nil)
	}

	if !sold(c) {
		return http.Fail(c, 404, "plan not found", nil)
	}

	var req subscribeCardRequest
	if err := c.Bind(&req); err != nil {
		return http.Fail(c, 400, "invalid request body", err)
	}

	// A founders licence is personal, never an org or delegated purchase. Its
	// subject comes only from the verified IAM identity; a body userId is ignored.
	founders := strings.TrimSpace(req.PlanID) == foundersEditionSlug
	subject := subscribeSubject(c, req.UserID)
	if founders {
		userID := strings.TrimSpace(pkgauth.UserID(c.Context()))
		if userID == "" {
			return http.Fail(c, 401, "sign in as a named user to buy founders-edition", nil)
		}
		subject = account.Person(org.Name, userID).Subject()
		req.Quantity, req.Level, req.Interval = 1, 0, types.OneTime
		req.Currency, req.Coupon, req.BalanceCents = string(currency.USD), "", 0
		req.Lines, req.Wallet = nil, false
	}
	if subject == "" {
		return http.Fail(c, 401, "missing identity headers", nil)
	}
	// A member subscribes, and pays from, their own account whatever userId names.
	// The org's own account, and another member's, are the org's to subscribe: its
	// admins, a platform SuperAdmin or a service.
	if !founders && !mayActForOrg(c) {
		own := userBillingKey(c)
		if own == "" || own == orgBillingKey(c) {
			return http.Fail(c, 403, "only an admin of this organization may subscribe it", nil)
		}
		subject = own
	}

	iamEmail, _ := c.Locals("iam_email").(string)
	offer := promo.Active(c)
	if founders {
		offer = nil // the lifetime SKU has one server-published price
	}
	out, err := subscribe(c.Context(), org, SubscribeIn{
		SourceID:       req.SourceID,
		MethodID:       req.MethodID,
		PlanID:         req.PlanID,
		Subject:        subject,
		StoreID:        req.StoreID,
		Quantity:       req.Quantity,
		Lines:          req.Lines,
		Level:          req.Level,
		Interval:       req.Interval,
		Currency:       req.Currency,
		Email:          iamEmail,
		Coupon:         req.Coupon,
		Wallet:         req.Wallet,
		Provider:       req.Provider,
		IdempotencyKey: strings.TrimSpace(c.Header("X-Idempotency-Key")),
		Promo:          offer,
		Events:         eventsOf(c),
		Delegated:      subject != userBillingKey(c),
		BalanceCents:   req.BalanceCents,
		DeclineReload:  req.DeclineReload,
		Country:        req.Country, QuotedAmount: req.QuotedAmount, QuotedCurrency: req.QuotedCurrency,
	})
	if err != nil {
		switch {
		case IsSaleRefused(err):
			return http.Fail(c, 400, err.Error(), nil)
		case IsSaleNotFound(err):
			return http.Fail(c, 404, err.Error(), nil)
		case IsSaleConflict(err):
			return http.Fail(c, 409, err.Error(), nil)
		case IsSaleUnchargeable(err):
			return http.Fail(c, 422, err.Error(), nil)
		case IsSaleDeclined(err):
			return http.Fail(c, 402, err.Error(), nil)
		case IsSaleUnavailable(err):
			return http.Fail(c, 503, err.Error(), nil)
		case IsSaleUnsettled(err):
			return http.Fail(c, 502, err.Error(), nil)
		case IsMethodNotFound(err):
			return http.Fail(c, 404, "payment method not found", err)
		case IsMethodUnchargeable(err):
			return http.Fail(c, 422, "saved payment method has no chargeable card — add the card again", nil)
		case IsTopupUncredited(err):
			return http.Fail(c, 500, "the payment settled and its starting balance was not credited; contact support", err)
		}
		// What is left is the subscription create itself failing after the money
		// settled: a seat refusal is the caller's 400, anything else a 500.
		return subscriptionCreateError(c, err)
	}

	if len(out.Replayed) > 0 {
		// The sealed body IS the answer, verbatim — the same bytes the first
		// attempt sent, not a second rendering of them.
		c.SetHeader("Content-Type", "application/json")
		return c.Bytes(200, out.Replayed)
	}

	emitSubscriptionCreated(c, org.Name, out.Sub)
	if out.Inv != nil {
		emitInvoicePaid(c, org.Name, out.Inv)
	}
	return c.JSON(201, out.Sale)
}

// errNoProcessorFor is a saved card whose processor this org cannot reach.
var errNoProcessorFor = errors.New("no payment processor for saved-card charge")

// chargeSavedCard charges a card already on file, on the processor that vaulted
// it, for amountCents. It is the ONE saved-card charge path — shared by
// SubscribeWithCard's first charge, the renewal ProviderCharger, the saved-card
// top-up and the auto-reload. reg MUST be a per-org registry (processorsForOrg).
//
// The processor is the CARD'S, never chosen by currency or policy: a card id
// belongs to the processor that minted it, and the deployment's charge policy
// governs where NEW cards are saved, not whether a customer's card on file keeps
// being charged. So a subscription bought with a Square card renews on Square
// until its owner saves a card with a processor the policy allows.
//
// buyerPresent says the buyer is here (a sale, a top-up): their bank may then ask
// them to authenticate. A renewal or a reload is off-session.
func chargeSavedCard(ctx context.Context, reg *processor.Registry, pm *paymentmethod.PaymentMethod, amountCents int64, cur currency.Type, idempotencyKey, desc string, buyerPresent bool) (*processor.PaymentResult, error) {
	return chargeSavedCardAt(ctx, reg, pm, amountCents, cur, idempotencyKey, desc, buyerPresent, "")
}

// chargeSavedCardAt is chargeSavedCard bound to quoteID, the processor's locked rate the
// amount was priced at ("" for none).
func chargeSavedCardAt(ctx context.Context, reg *processor.Registry, pm *paymentmethod.PaymentMethod, amountCents int64, cur currency.Type, idempotencyKey, desc string, buyerPresent bool, quoteID string) (*processor.PaymentResult, error) {
	req := processor.PaymentRequest{
		Token:      strings.TrimSpace(pm.ProviderRef), // the card-on-file token
		CustomerID: customerIDOf(pm),                  // the customer that owns it
		Amount:     currency.Cents(amountCents),
		Currency:   cur,
		// The processor de-dups the money move on this key, and saves the first answer
		// under it — a decline included, replayed to any later request under the same
		// key. The card is part of the key so a buyer who is declined and tries
		// another card is not told the first one failed again.
		IdempotencyKey: idempotencyKey + ":" + pm.Id(),
		Description:    desc,
		ReceiptEmail:   payerOfCard(pm).Email,
		Metadata:       chargeMetadata(pm),
		// Off-session for a renewal or a reload; on-session when the buyer is here to
		// answer their bank's authentication step.
		Options: map[string]interface{}{"offSession": !buyerPresent, "quoteId": quoteID},
	}
	proc, err := reg.Existing(ctx, providerOf(pm))
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", errNoProcessorFor, providerOf(pm), err)
	}
	return proc.Charge(ctx, req)
}

// chargeMetadata is what a charge on a saved card records about whose it is: the
// billing key, and the org and user the card was saved for.
func chargeMetadata(pm *paymentmethod.PaymentMethod) map[string]interface{} {
	m := map[string]interface{}{"hanzo_subject": pm.CustomerId}
	p := payerOfCard(pm)
	if p.Org != "" {
		m["org"] = p.Org
	}
	if p.User != "" {
		m["user"] = p.User
	}
	return m
}

// chargeProviderForOrg returns an engine.ProviderCharger bound to org: given an
// open invoice, it resolves the invoice's subscription → DefaultPaymentMethod →
// the vaulted card (paymentmethod.ProviderRef = card-on-file id, Metadata
// squareCustomerId) and charges the remaining amount on it via the org's Square
// processor (processorsForOrg), returning the processor ref. A resolution/charge
// failure returns an error → CollectInvoice
// leaves the invoice OPEN (no double-charge on retry).
func chargeProviderForOrg(org *organization.Organization) engine.ProviderCharger {
	return chargeProvider(org, false)
}

// chargeProvider is chargeProviderForOrg with the buyer present or not. A renewal is
// off-session: a bank that wants the buyer ends it as a past-due invoice, never a
// lapse. The buyer's own press of "pay" on that invoice is ON-session: the same
// charge, which the bank may now ask them to authenticate — answered as the step,
// the intent recorded for the invoice, and finished by the next press of "pay"
// once the buyer has run it.
func chargeProvider(org *organization.Organization, buyerPresent bool) engine.ProviderCharger {
	return func(ctx context.Context, db *datastore.Datastore, inv *billinginvoice.BillingInvoice, amountCents int64) (string, error) {
		if amountCents <= 0 {
			return "", fmt.Errorf("nothing to charge")
		}
		if inv.SubscriptionId == "" {
			return "", fmt.Errorf("invoice %s has no subscription; no card on file to charge", inv.Id())
		}
		sub := subscription.New(db)
		if err := sub.GetById(inv.SubscriptionId); err != nil {
			return "", fmt.Errorf("subscription %s not found: %w", inv.SubscriptionId, err)
		}
		if strings.TrimSpace(sub.DefaultPaymentMethod) == "" {
			// A subscription bought on a one-time token has no method to renew on: the agent is
			// told how to supply one.
			announceTokenRenewal(ctx, sub, invoiceRef{ID: inv.Id(), Cents: amountCents}, "no_payment_method", "the subscription holds no payment method to renew on")
			return "", fmt.Errorf("subscription %s has no default payment method", sub.Id())
		}
		pm := paymentmethod.New(db)
		if err := pm.GetById(sub.DefaultPaymentMethod); err != nil {
			return "", fmt.Errorf("payment method %s not found: %w", sub.DefaultPaymentMethod, err)
		}
		if pm.Type == stablecoinMethod {
			// Paid by deposit: the renewal opens one and the subscription waits, past due, for it.
			return collectByDeposit(ctx, org, sub, pm, inv, amountCents)
		}
		cardID := strings.TrimSpace(pm.ProviderRef)
		if cardID == "" {
			return "", fmt.Errorf("payment method %s has no card-on-file token", pm.Id())
		}
		cur := inv.Currency
		if cur == "" {
			cur = currency.USD
		}
		// A subscription billed in the buyer's currency is re-quoted for this renewal.
		var local *RenewalQuote
		usdOwed := amountCents
		if bc := strings.ToLower(strings.TrimSpace(sub.BillingCurrency)); bc != "" && currency.Type(bc) != cur {
			lq, lerr := requoteLocalRenewal(ctx, db, org, sub, pm, inv, amountCents, cur, bc, buyerPresent)
			if lerr != nil {
				return "", lerr
			}
			local = lq
			amountCents, cur = lq.Quote.Amount, currency.Type(bc)
		}
		// Square idempotency key scoped to (subscription, period, attempt). The PERIOD
		// (not the invoice id) is the shared axis: concurrent renewals each build their
		// OWN invoice row for the same period, so an invoice-id key would NOT de-dup them
		// — the period does. AttemptCount makes each dunning RETRY a FRESH key so the
		// processor lets the re-collection through (a period-only key would make the
		// gateway replay the first decline forever and wedge dunning).
		squareKey := "collect:sub:" + inv.SubscriptionId +
			":period:" + strconv.FormatInt(inv.PeriodStart.Unix(), 10) +
			":attempt:" + strconv.Itoa(inv.AttemptCount)
		reg := processorsForOrg(org)
		desc := fmt.Sprintf("Subscription renewal invoice %s", inv.NumberStr)
		var res *processor.PaymentResult
		var err error
		open := finishedInvoiceIntent(inv)
		if open != nil && open.PaidCurrency != "" && open.LockExpiresAt > 0 && open.LockExpiresAt <= time.Now().Unix()+30 && releaseIntent(ctx, reg, open) {
			// The rate it was quoted at has lapsed and Stripe has cancelled it unpaid: the
			// buyer is charged afresh, at a new quote, below.
			open = nil
		}
		if open != nil {
			// The buyer was sent to their bank for this invoice: it is settled from that
			// intent if they finished, and NEVER charged again beside it — by the cron
			// or by another press of "pay" — while they have not.
			var settled bool
			res, err, settled = payInvoiceIntent(ctx, reg, pm, open, amountCents, cur, desc, buyerPresent)
			if !settled {
				if errors.Is(err, errWaitingOnBuyer) {
					return "", err
				}
				return "", fmt.Errorf("%s", parseCardDeclineReason(res, err))
			}
		} else {
			if buyerPresent && providerOf(pm) == processor.Stripe {
				if cerr := atCap(inv.UserId); cerr != nil {
					return "", cerr
				}
			}
			qid := ""
			if local != nil {
				qid = local.Quote.QuoteID
			}
			res, err = chargeSavedCardAt(ctx, reg, pm, amountCents, cur, squareKey, desc, buyerPresent, qid)
			if buyerPresent && actionOf(res, err) != nil {
				var rerr error
				if local != nil {
					rerr = registerQuotedAction(res, err, org, inv.UserId, pendingintent.Invoice, inv.Id(), usdOwed, local.Quote)
				} else {
					rerr = registerActionFor(res, err, org, inv.UserId, pendingintent.Invoice, inv.Id(), amountCents, cur)
				}
				if rerr != nil {
					return "", rerr
				}
			}
		}
		if err != nil || res == nil || !res.Success {
			if res != nil && res.Status == "processing" && res.TransactionID != "" && providerOf(pm) == processor.Stripe {
				// An off-session bank debit (ACH) starts in "processing" and settles 1–3 business
				// days later via webhook (finishInvoiceDeposit). Record it as delayed so the sweep
				// waits rather than charging a second time.
				if perr := pendingintent.PutRef(res.TransactionID, org.Name, strings.ToLower(inv.UserId), pendingintent.Invoice, inv.Id(), amountCents, string(cur), org.TestMode()); perr == nil {
					_ = pendingintent.Bind(res.TransactionID, pendingintent.Terms{Delayed: true})
					return "", errWaitingOnBuyer
				}
			}
			if pm.Type == agentToken {
				// A token that cannot cover the renewal (expired, revoked, over its limit, or not
				// recurring) leaves the invoice open and the subscription past due, and says how
				// an agent keeps it.
				if code, why := tokenCode(res, err); code != "" {
					announceTokenRenewal(ctx, sub, invoiceRef{ID: inv.Id(), Cents: amountCents}, code, why)
				}
			}
			return "", fmt.Errorf("%s", parseCardDeclineReason(res, err))
		}
		if err := paymentorg.Put(res.ProcessorRef, org.Name, inv.UserId, inv.Id(), 0, org.TestMode()); err != nil {
			log.Warn("renewal: payment %s: the index to invoice %s was not written, so its refund or dispute will not find the period it paid: %v", res.ProcessorRef, inv.Id(), err)
		}
		if local != nil {
			// Paid in the buyer's currency against a quote: both figures are kept, so a refund
			// or a dispute in that currency is taken back in the dollars credited, and the
			// invoice carries the terms this attempt was bound to.
			if _, _, cerr := paymentorg.Change(res.ProcessorRef, func(r *paymentorg.PaymentOrg) bool {
				r.PaidCents, r.PaidCurrency, r.CreditCents = local.Quote.Amount, string(cur), local.Quote.UsdCents
				return true
			}); cerr != nil {
				log.Error("RECONCILE: renewal payment %s was charged %d %s against a quote of %d usd cents and the quote was not recorded: %v", res.ProcessorRef, local.Quote.Amount, cur, local.Quote.UsdCents, cerr)
			}
			bindRenewalTerms(inv, local.Quote)
		}
		return res.ProcessorRef, nil
	}
}

// holdSale takes subject's sale lease: one sale, completion or staff record for a
// subject at a time, whatever key it came under (saleScope).
func holdSale(db *datastore.Datastore, subject string) (*idempotencykey.Lease, error) {
	lease, held, err := idempotencykey.Hold(db, saleScope+subject, saleKey)
	switch {
	case err != nil:
		log.Error("subscribe: the sale lease could not be taken (subject=%s): %v", subject, err)
		return nil, saleRefusal{saleUnavailable, "billing could not be reached; nothing was charged, try again"}
	case !held:
		return nil, coded(saleHeld, "order_placing", "a sale for this account is already in progress")
	}
	return lease, nil
}

// cardOfIntent is the card of subject's that a PaymentIntent was charged on: the
// intent must be for subject (its metadata names the account it was made for) and
// the card one subject has saved.
func cardOfIntent(ctx context.Context, db *datastore.Datastore, reg *processor.Registry, subject, intent string) (*paymentmethod.PaymentMethod, error) {
	sp, err := reg.Existing(ctx, processor.Stripe)
	if err != nil {
		return nil, err
	}
	tx, err := sp.GetTransaction(ctx, intent)
	if err != nil {
		return nil, err
	}
	if fmt.Sprint(tx.Metadata["hanzo_subject"]) != subject {
		return nil, errNoMethod
	}
	ref, _ := tx.Metadata["payment_method"].(string)
	rootKey := db.NewKey("synckey", "", 1, nil)
	iter := paymentmethod.Query(db).Ancestor(rootKey).Filter("CustomerId=", subject).Run()
	defer closeIter(iter)
	for {
		pm := paymentmethod.New(db)
		if _, err := iter.Next(pm); err != nil {
			break
		}
		if ref != "" && pm.ProviderRef == ref && providerOf(pm) == processor.Stripe {
			return pm, nil
		}
	}
	return nil, errNoMethod
}

// chargeFinished charges a card by naming the PaymentIntent its buyer finished:
// for its own amount and account, which the processor checks.
func chargeFinished(ctx context.Context, reg *processor.Registry, pm *paymentmethod.PaymentMethod, intent string, amountCents int64, cur currency.Type, desc string) (*processor.PaymentResult, error) {
	proc, err := reg.Existing(ctx, processor.Stripe)
	if err != nil {
		return nil, fmt.Errorf("%w: stripe: %v", errNoProcessorFor, err)
	}
	return proc.Charge(ctx, processor.PaymentRequest{
		Token: intent, Amount: currency.Cents(amountCents), Currency: cur, Description: desc,
		Metadata: map[string]interface{}{"hanzo_subject": pm.CustomerId},
	})
}

// finishedInvoiceIntent is the intent recorded for inv when its buyer was last sent
// to their bank, or nil.
func finishedInvoiceIntent(inv *billinginvoice.BillingInvoice) *pendingintent.Intent {
	p, err := pendingintent.OpenFor(strings.ToLower(inv.UserId), inv.Id())
	if err != nil || p == nil || p.Purpose != pendingintent.Invoice {
		return nil
	}
	return p
}

// errWaitingOnBuyer is the off-session collector's answer for an invoice whose
// buyer has been sent to their bank and has not finished: not a decline, and no
// second charge.
var errWaitingOnBuyer = errors.New("this invoice is waiting for its buyer to confirm the payment with their bank")

// payInvoiceIntent settles an invoice from the intent its buyer was sent to their
// bank for. settled says the invoice IS paid by it (res is the charge); when not,
// err says why and nothing further may be charged for this invoice now:
//   - waiting on the buyer: the buyer present is answered the step again (the same
//     secret, not a second charge); the cron is answered errWaitingOnBuyer;
//   - paid, but for more than is owed now (a part-payment landed since): the excess
//     is refunded and the invoice settles from the rest;
//   - paid, but for less than is owed now: the payment is refunded in full, and the
//     buyer is asked again for the amount that is owed.
func payInvoiceIntent(ctx context.Context, reg *processor.Registry, pm *paymentmethod.PaymentMethod, p *pendingintent.Intent, owedCents int64, cur currency.Type, desc string, buyerPresent bool) (res *processor.PaymentResult, err error, settled bool) {
	sp, serr := reg.Existing(ctx, processor.Stripe)
	if serr != nil {
		return nil, fmt.Errorf("%w: stripe: %v", errNoProcessorFor, serr), false
	}
	tx, terr := sp.GetTransaction(ctx, p.Id())
	if terr != nil {
		return nil, terr, false
	}
	if tx.Status != "succeeded" {
		if !buyerPresent {
			return nil, errWaitingOnBuyer, false
		}
		secret, _ := tx.Metadata["client_secret"].(string)
		ar := &processor.ActionRequired{ID: p.Id(), ClientSecret: secret}
		return &processor.PaymentResult{Success: false, Error: ar, ErrorMessage: ar.Error()}, ar, false
	}
	claim, replayed, cerr := idemBegin(webhookGuardDB(ctx), "billing-intent", p.Id())
	if cerr != nil || replayed {
		return nil, fmt.Errorf("this payment is already being applied"), false
	}
	// What the intent took is in the currency it was charged in: the buyer's own for a
	// quoted payment, whose amount is what they authenticated, not the dollars it credits.
	taken, takenCur := p.Charged()
	if taken < owedCents || !strings.EqualFold(takenCur, string(cur)) {
		// Not enough for what is owed now: give it back and ask again for the right amount.
		if _, rerr := sp.Refund(ctx, processor.RefundRequest{TransactionID: p.Id(), Reason: "requested_by_customer", IdempotencyKey: "invoice-refund:" + p.Id()}); rerr != nil {
			_ = claim.Delete()
			return nil, rerr, false
		}
		_ = idempotencykey.Complete(claim, "refunded")
		_, _ = pendingintent.Settle(p.Id())
		return nil, errors.New("the amount due changed after you paid, so your payment was returned; pay again for the amount now due"), false
	}
	res, err = chargeFinished(ctx, reg, pm, p.Id(), taken, cur, desc)
	if err != nil || res == nil || !res.Success {
		_ = claim.Delete()
		return res, err, false
	}
	// The invoice is settled by the intent's charge. What it took beyond what was
	// owed is returned now (after the charge was verified: a refunded charge is not
	// money in hand), and said loudly if that fails.
	if excess := taken - owedCents; excess > 0 {
		if _, rerr := sp.Refund(ctx, processor.RefundRequest{TransactionID: p.Id(), Amount: money.FromMinor(excess, cur.Money()), Reason: "requested_by_customer", IdempotencyKey: "invoice-excess:" + p.Id(), Metadata: map[string]interface{}{excessRefund: "invoice"}}); rerr != nil {
			log.Error("RECONCILE: invoice paid from intent %s, which took %d more than was owed; returning the excess failed: %v", p.Id(), excess, rerr)
		}
	}
	_ = idempotencykey.Complete(claim, res.ProcessorRef)
	_, _ = pendingintent.Settle(p.Id())
	return res, nil, true
}

// excessRefund tags a refund commerce itself makes to return what an intent took
// beyond what an invoice owed. It is not the buyer getting back money they were
// owed: the invoice is paid in full, and the refund must not be recorded against it
// or stop the buyer's reload (api/billing applyClawbackEvent).
const excessRefund = "hanzo_excess"

// plural is "s" for a count other than one.
func plural(n int64) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// releaseIntent cancels an intent at its processor and closes its record, and says it did.
// An intent that cannot be cancelled (it has succeeded, or the processor will not say) is
// left as it is.
func releaseIntent(ctx context.Context, reg *processor.Registry, p *pendingintent.Intent) bool {
	sp, err := reg.Existing(ctx, processor.Stripe)
	if err != nil {
		return false
	}
	c, ok := sp.(interface {
		CancelIntent(context.Context, string) error
	})
	if !ok || c.CancelIntent(ctx, p.Id()) != nil {
		return false
	}
	_, _ = pendingintent.Settle(p.Id())
	return true
}
