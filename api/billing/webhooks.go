package billing

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	nethttp "net/http"
	"strings"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/billing/creditledger"
	"hanzo.ai/commerce/checkout"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/mintauth"
	"hanzo.ai/commerce/models/billingevent"
	"hanzo.ai/commerce/models/idempotencykey"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/paymentorg"
	"hanzo.ai/commerce/models/pendingintent"
	"hanzo.ai/commerce/models/transaction"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/util/nscontext"

	// Blank-import the provider barrel so every provider's init() registers
	// with processor.Global() before HandleProviderWebhook runs. Without this
	// the global registry is empty and tryValidateWebhook can never reach any
	// provider's ValidateWebhook (the per-org payment.ProcessorsForOrg path is
	// separate and unaffected). This is the single owning import for the
	// generic webhook dispatcher; do not scatter barrel imports elsewhere.
	_ "hanzo.ai/commerce/payment/providers"
	jsonhttp "hanzo.ai/commerce/util/json/http"

	. "hanzo.ai/commerce/types"
)

// HandleProviderWebhook is the single ingress for payment-provider webhooks.
//
//	POST /v1/commerce/webhooks/:provider
//
// The path names the processor, and only that processor verifies the delivery: a
// name no processor is registered under is refused, never tried against the rest.
// The verified event is recorded once — globally, by (processor, event id) — then
// written to the billing events of the org the processor account belongs to, and
// its settlement, subscription and clawback effects are applied.
//
// Nothing about WHERE an event lands comes from the request. The org is the one
// the verifying processor names (processor.WebhookEvent.Org), else the
// deployment's own brand: a provider sends no identity, and a header or session
// on a replayed delivery is the replayer's.
func HandleProviderWebhook(c *zip.Ctx) error {
	providerHint := strings.ToLower(strings.TrimSpace(c.Param("provider")))
	payload := c.Body()

	// Every provider puts its signature in a different header.
	reqHeaders := http.Header{}
	for k, vals := range c.Fiber().GetReqHeaders() {
		for _, v := range vals {
			reqHeaders.Add(k, v)
		}
	}
	signature := pickSignatureHeader(reqHeaders, providerHint)
	if signature == "" {
		return jsonhttp.Fail(c, nethttp.StatusBadRequest, "missing webhook signature header", nil)
	}

	ctx, cancel := context.WithTimeout(c.Context(), 15*time.Second)
	defer cancel()

	if err := WaitRuntimeReady(ctx); err != nil {
		return jsonhttp.Fail(c, nethttp.StatusServiceUnavailable, "billing runtime is still initializing; please retry", err)
	}

	event, err := tryValidateWebhook(ctx, providerHint, payload, signature)
	if err != nil || event == nil {
		log.Warn("webhook signature validation failed (provider hint=%s): %v", providerHint, err)
		return jsonhttp.Fail(c, nethttp.StatusUnauthorized, "invalid webhook signature", err)
	}

	// ONCE, AND FOR THE WHOLE DEPLOYMENT. A provider retries a delivery until it
	// sees a 2xx, and resends the same body each time, so the event id is what
	// makes the second one a duplicate. The guard is keyed on the processor that
	// verified it and the event id, in the system namespace, and taken with an
	// insert-if-absent swap — not on the path segment and not inside one org's
	// books, either of which a replayer chooses.
	guard, seen, err := idempotencykey.Begin(webhookGuardDB(ctx), "webhook", string(event.Processor)+":"+event.ID)
	switch {
	case err != nil:
		log.Error("webhook %s %s: the delivery guard could not be read: %v", event.Processor, event.ID, err)
		return jsonhttp.Fail(c, nethttp.StatusServiceUnavailable, "webhook guard unavailable", err)
	case seen && guard.Status == idempotencykey.StatusCompleted:
		return c.JSON(nethttp.StatusOK, map[string]any{
			"received":  true,
			"type":      event.Type,
			"id":        event.ID,
			"duplicate": true,
		})
	case seen:
		// Another delivery of this event is being applied right now. Refuse this one
		// so the provider retries it, rather than acknowledging work that may not land.
		return jsonhttp.Fail(c, nethttp.StatusConflict, "webhook delivery already in progress", nil)
	}

	org := bookedOrg(c.Context(), event)
	if org == nil {
		return jsonhttp.Fail(c, nethttp.StatusServiceUnavailable, "organization context unavailable", nil)
	}
	db := datastore.New(org.Namespaced(c.Context()))

	// The effects. Each one is safe to apply again — a credit is keyed on the
	// payment id, a clawback on the refund or dispute id, a dispute report on its
	// version — so one that could not land (a store or ledger that did not answer)
	// is reported here and the delivery is left OPEN: no Complete, a 503, and the
	// provider redelivers. The guard is re-claimed once StartedTTL has passed.
	var effects []error
	if strings.HasPrefix(event.Type, "subscription.") || strings.HasPrefix(event.Type, "invoice.") {
		effects = append(effects, applySubscriptionEvent(db, event))
	}
	// Settle funds for completed payments. This is the path Square's
	// payment.updated(status=COMPLETED) callback exercises once a card
	// authorization captures — the moment funds are guaranteed.
	if isSettlementEvent(event.Type) {
		effects = append(effects, applySettlementEvent(ctx, db, org, event))
	}
	// A cancelled payment credits nothing and closes its waiting record, so the
	// reconciler never looks at it again. (payment.failed leaves the record open: the
	// buyer may try the same intent with another method.)
	if event.Type == "payment.canceled" && event.Processor == processor.Stripe {
		if pi := stringField(event.Data, "payment_intent"); pi != "" {
			settleWallet(pi)
		}
	}
	if isClawbackEvent(event.Type) {
		effects = append(effects, applyClawbackEvent(ctx, db, org, event))
	}
	if event.Processor == processor.Square && (event.Type == "payment.completed" || event.Type == "payment.updated") {
		effects = append(effects, applyFoundersEditionGrant(ctx, db, org, event))
	}
	if event.Processor == processor.Square && event.Type == "refund.updated" {
		effects = append(effects, applyFoundersEditionRefund(ctx, db, org, event))
	}
	// A payment that fails AFTER its credit posted (a bank debit that bounces) takes the credit
	// back through the refund path, once, by the intent's id. A failure before any credit posted
	// moves nothing.
	if event.Processor == processor.Stripe && event.Type == "payment.failed" {
		effects = append(effects, reverseFailedPayment(ctx, db, org, event))
	}
	// charge.refunded names the charge; the refunds on it are read from Stripe and
	// each taken back once, by its own id.
	if event.Processor == processor.Stripe && event.Type == "refund.succeeded" {
		test, _ := event.Data["stripe_test"].(bool)
		refunds, rerr := stripeRefunds(ctx, org, stringField(event.Data, "charge"), test)
		effects = append(effects, rerr)
		for _, r := range refunds {
			r.ID = event.ID
			effects = append(effects, applyClawbackEvent(ctx, db, org, r))
		}
	}
	if err := errors.Join(effects...); err != nil {
		log.Error("webhook %s %s: an effect did not land; the delivery stays open for the provider to redeliver: %v", event.Processor, event.ID, err)
		return jsonhttp.Fail(c, nethttp.StatusServiceUnavailable, "webhook effect did not land; redeliver", err)
	}

	// The org's own record of the event, an audit trail independent of the
	// processor's retention. Written once, by the delivery that applied it.
	evt := billingevent.New(db)
	evt.Type = event.Type
	evt.ObjectType = string(event.Processor)
	evt.ObjectId = event.ID
	evt.Livemode = !org.TestMode() // one authority for the books and the record of them: the org
	if event.Data != nil {
		evt.Data = event.Data
	}
	if err := evt.Create(); err != nil {
		log.Warn("failed to persist billing event %s: %v", event.ID, err)
	}

	if err := idempotencykey.Complete(guard, ""); err != nil {
		log.Warn("webhook %s %s: applied, and the delivery guard was not marked complete: %v", event.Processor, event.ID, err)
	}
	return c.JSON(nethttp.StatusOK, map[string]any{
		"received": true,
		"type":     event.Type,
		"id":       event.ID,
	})
}

// webhookGuardDB is the deployment-wide namespace the delivery guard lives in, so
// one event is one record whichever org it is booked to.
func webhookGuardDB(ctx context.Context) *datastore.Datastore {
	return datastore.New(nscontext.WithNamespace(ctx, "system"))
}

// bookedOrg is the org a verified delivery is booked to: the org the verifying
// processor's account belongs to, or the deployment's own brand when the
// processor names none (the deployment's Square account, seeded from its
// environment). The request contributes nothing — no header, no session.
//
// THE ORG RECORD SAYS WHICH BOOKS. It is loaded and believed, never forced live:
// an org that does not say Live transacts in sandbox, so a sandbox callback can
// never credit the spendable books.
func bookedOrg(ctx context.Context, event *processor.WebhookEvent) *organization.Organization {
	name := strings.TrimSpace(event.Org)
	if name == "" {
		name = checkout.DefaultBrandSlug()
	}
	org := organization.New(datastore.New(ctx))
	org.Name = name
	if err := org.GetOrCreate("Name=", name); err != nil {
		log.Warn("webhook org resolve for '%s' failed: %v", name, err)
		return nil
	}
	if event != nil && event.Data != nil {
		sb, _ := event.Data["paypal_sandbox"].(bool)
		if st, _ := event.Data["stripe_test"].(bool); st {
			sb = true
		}
		if sb {
			cp := org.In(organization.Test)
			return &cp
		}
	}
	return org
}

// isSettlementEvent reports whether an event represents settled (captured)
// funds that should credit a balance.
func isSettlementEvent(eventType string) bool {
	switch eventType {
	case "payment.completed", "payment.updated", "invoice.paid":
		return true
	default:
		return false
	}
}

// applySettlementEvent credits the balance a settled payment funds — in the ONE
// ledger the spend gate reads, at the address that gate will debit.
//
// # The money that arrived and never landed
//
// This callback used to write a row into commerce's OWN transaction store and stop
// there. Nothing in the embedded binary spends from that store: the prepaid balance
// every gate consults is the host's finance ledger, reached through [creditledger].
// So an asynchronously-settled payment moved real money, wrote a row, and the balance
// that decides whether a request is served never changed. The in-session endpoints close
// that half themselves (the host's settle.go, at the point their handler returns);
// this is the same half for the settlements that have no endpoint.
//
// # WHO PAID IS READ FROM WHAT WE WROTE, NEVER FROM THE CALLBACK
//
// Nothing on a provider's payment object names a wallet in our books, and the code
// that believed otherwise is what this replaces. `reference_id` is OUR field, but the
// only thing that ever sets it is checkout, which sets it to an ORDER id
// (api/checkout/square/authorize.go); `customer_id` is the PROVIDER's own customer,
// which is not an identity in this system at all. Both were being lowercased into
// DestinationId under DestinationKind "iam-user" — the gateway-spendable wallet — so
// a settled payment minted balance at an address that was an order id, a Square
// customer id, or nobody, and did it behind a 200.
//
// So the payer is resolved by looking the PAYMENT ID up in the records commerce
// itself wrote when it took the money ([settlementDestination]). Everything that cannot be
// resolved that way is REFUSED and reconciled by hand — see [reconcileSettlement].
// There is no fallback address, because every candidate for one is somebody else's
// wallet.
//
// # Idempotent, and idempotent about the SAME thing
//
// The key is the provider's payment id on both halves: the stamped transaction this
// writes is found by the next delivery, and the seam credit carries it as the
// idempotency key. The host dedups a credit on that key WITHIN one ledger, so the
// key is only exactly-once if every path that can credit one payment resolves the
// same (org, subject, test) — which is why the address comes from the one persisted
// record rather than from whichever endpoint happened to be looking.
//
// A "payment.updated" event only settles when the payment object reports a
// terminal completed/captured status; pending or failed updates are ignored.
func applySettlementEvent(ctx context.Context, db *datastore.Datastore, org *organization.Organization, event *processor.WebhookEvent) error {
	if event.Data == nil {
		return nil
	}

	// Square nests the changed resource under data.object.<kind> (e.g.
	// data.object.payment for payment.* events). The processor passes
	// data.object through as event.Data, so unwrap the payment object here.
	// Fall back to event.Data itself for processors that put fields at the
	// top level.
	pay := unwrapObject(event.Data, "payment")

	paymentID := stringField(pay, "id")
	if paymentID == "" {
		return nil
	}

	// Only act on CAPTURED funds. Whenever the payment object reports a status it
	// MUST mean settled — processor.Settled, the SAME definition the charge path
	// uses, so a callback can never credit something a charge would have refused.
	// One rule for every payment.* event, not a per-event-type special case.
	//
	// This is where an APPROVED authorization used to be credited: funds reserved
	// but never taken, so a void or an expiry left the balance standing against
	// money that never arrived (a card-verification pre-auth is authorized and
	// then deliberately voided). An authorization that is genuinely captured
	// emits a later status change to COMPLETED, which credits then.
	//
	// An event whose object carries no status at all (invoice.paid) is settled by
	// its event type, which isSettlementEvent already gated.
	if st := stringField(pay, "status"); st != "" && !processor.Settled(st) {
		return nil
	}

	kind := chargeSourceKind(event.Processor)
	if kind == "" {
		reconcileSettlement(org, event, paymentID, "the delivery names no processor, so this payment has no reference this ledger can key on")
		return nil
	}

	amount, cur := settlementAmount(pay)
	if amount <= 0 {
		log.Warn("settlement %s: non-positive amount, recorded event only", paymentID)
		return nil
	}

	// A stablecoin deposit that pays a plan's first period or a renewal is applied to that,
	// not credited to a wallet.
	if event.Processor == processor.Stripe {
		if pi := stringField(pay, "payment_intent"); pi != "" {
			if p, found, _ := pendingintent.Get(pi); found && deposits(p) {
				return finishDeposit(ctx, p, paymentID)
			}
		}
	}

	// WHOSE MONEY THIS IS, or nobody's. Everything below this line addresses the
	// wallet this answers with; nothing below it can invent one.
	who, why, err := settlementDestination(db, org, event, pay, kind, paymentID)
	if err != nil {
		return fmt.Errorf("settlement %s: %w", paymentID, err)
	}
	if who == nil {
		if why == "" {
			// Already accounted for by an endpoint that owns the credit: a registered
			// intent's row is closed with it.
			if pi := stringField(pay, "payment_intent"); event.Processor == processor.Stripe && pi != "" {
				settleWallet(pi)
			}
			return nil
		}
		reconcileSettlement(org, event, paymentID, why)
		return nil
	}

	// What the processor took, kept for the soundness check; what is CREDITED is the
	// quote the buyer agreed to when it differs (a local method), never the
	// processor's figure in another currency.
	charged, chargedCur := amount, cur
	if who.credit > 0 {
		amount, cur = who.credit, who.creditCur
	}

	// A Stripe intent is credited by ONE claimant across the webhook, the
	// reconciler, the browser's top-up and a sale (the claim `billing-intent`). One
	// that finds it taken has nothing to do; one that fails to credit gives it back
	// so the redelivery can.
	var claim *idempotencykey.IdempotencyKey
	if pi := stringField(pay, "payment_intent"); event.Processor == processor.Stripe && pi != "" {
		g, taken, cerr := idempotencykey.Begin(webhookGuardDB(ctx), "billing-intent", pi)
		if cerr != nil {
			return fmt.Errorf("settlement %s: the intent's claim could not be taken: %w", paymentID, cerr)
		}
		if taken {
			// Another holder is crediting it, or has. One still at it may yet give
			// the claim back, and then nothing else would credit: answer a retry.
			if g.Status != idempotencykey.StatusCompleted {
				return fmt.Errorf("settlement %s: another path holds the intent's claim; redeliver", paymentID)
			}
			settleWallet(pi)
			return nil
		}
		claim = g
		// Money in hand only: a charge already refunded or disputed is not credited.
		// The check is never skipped: a processor that cannot be asked is a retry, and
		// it is asked with the keys of the org the intent was recorded in, in the
		// mode it was recorded in.
		keysOrg := org
		if pr, found, _ := pendingintent.Get(pi); found {
			o, oerr := intentOrg(ctx, pr.Org, pr.Test)
			if oerr != nil {
				_ = g.Delete()
				return fmt.Errorf("settlement %s: %w", paymentID, oerr)
			}
			keysOrg = o
		}
		sp, serr := processorsForOrg(keysOrg).Existing(ctx, processor.Stripe)
		cs, ok := sp.(interface {
			ChargeSound(context.Context, string, int64) (bool, error)
		})
		if serr != nil || !ok {
			_ = g.Delete()
			return fmt.Errorf("settlement %s: Stripe cannot be asked about the charge: %v", paymentID, serr)
		}
		sound, cerr := cs.ChargeSound(ctx, paymentID, int64(charged))
		if cerr != nil {
			_ = g.Delete()
			return fmt.Errorf("settlement %s: the charge could not be read: %w", paymentID, cerr)
		}
		if !sound {
			// Taken money that is refunded in part, disputed or short is not credited,
			// and is said loudly: someone must place what is left of it.
			_ = idempotencykey.Complete(g, "unsound")
			settleWallet(pi)
			log.Error("RECONCILE: charge %s (intent %s, %d %s) was taken and is refunded, disputed or short, so nothing was credited; place what remains of it by hand", paymentID, pi, amount, cur)
			return nil
		}
	}
	release := func() {
		if claim != nil {
			_ = claim.Delete()
		}
	}

	// THE SPENDABLE LEDGER FIRST, the local receipt second, and that order is the
	// recovery. This write is what makes the money spendable; the row below is a
	// record of it AND the marker that stops the next delivery. Writing the marker
	// first would mean a failed credit is never retried — the redelivery would find
	// the marker and skip a payment that funded nothing. This way a lost credit is
	// simply re-attempted on the next delivery, and a repeated one is the host's
	// idempotent replay of the same key at the same address.
	if led := creditledger.Get(); led != nil {
		if _, _, err := led.Credit(ctx, creditledger.CreditInput{
			Org:            who.org,
			Subject:        who.subject,
			Currency:       string(cur),
			Reason:         "settlement " + paymentID,
			Tag:            "topup",
			IdempotencyKey: paymentID,
			AmountCents:    int64(amount),
			Test:           who.test,
			Cash:           true, // a provider-verified settlement of a captured payment
		}); err != nil {
			// The provider retries for up to 72h, so the honest answer is to leave no
			// marker and let the next delivery try again. Loud, because until one of
			// them succeeds this is a payment that settled and a balance that did not.
			log.Error("RECONCILE: settlement %s (%s %d %s) settled and the spendable balance was NOT credited: org=%s subject=%s test=%v: %v — retryable: the provider redelivers and the credit is keyed on the payment id",
				paymentID, event.Type, amount, cur, who.org, who.subject, who.test, err)
			release()
			return fmt.Errorf("settlement %s: credit: %w", paymentID, err)
		}
	}

	// The receipt is written in the books of the org the money was credited in.
	if who.org != strings.ToLower(strings.TrimSpace(org.Name)) {
		db = datastore.New(nscontext.WithNamespace(ctx, who.org))
	}

	// The local receipt: commerce's own record of the same payment, at the SAME
	// address the seam credit went to, stamped with the payment id so the next
	// delivery recognises it ([settlementDestination]). Standalone — no host ledger — this
	// row IS the balance, which is why it is written either way.
	trans := transaction.New(db)
	trans.Type = transaction.Deposit
	trans.DestinationId = who.subject
	trans.DestinationKind = transaction.IAMUserKind
	trans.Currency = cur
	trans.Amount = amount
	trans.SourceId = paymentID
	trans.SourceKind = kind
	trans.Event = event.ID
	trans.Tags = "topup"
	trans.Notes = string(event.Processor) + " settlement " + paymentID
	trans.Metadata = Map{"provider": string(event.Processor), "eventType": event.Type}
	if who.credit > 0 && event.Processor == processor.Stripe {
		// A payment in the buyer's currency: the record of what it cost and settled for.
		if sp, serr := processorsForOrg(org).Existing(ctx, processor.Stripe); serr == nil {
			for k, v := range fxRecord(ctx, sp, stringField(pay, "payment_intent"), int64(charged), chargedCur, int64(amount)) {
				trans.Metadata[k] = v
			}
		}
	}
	// The SAME bit the seam credit above carried, off the same value — one resolution
	// of which books, spent twice, so the two records of one payment can never
	// disagree about whether the money is spendable.
	trans.Test = who.test
	// A provider-signature-verified settlement for a real captured payment IS the
	// mint authority (the trust anchor is the per-provider signature checked in
	// HandleProviderWebhook), so authorize this write at the ledger sink.
	trans.SetContext(mintauth.WithAuthorized(trans.Context()))
	if err := trans.Create(); err != nil {
		log.Warn("settlement %s: failed to write the local receipt: %v", paymentID, err)
	}
	if err := paymentorg.Put(paymentID, who.org, who.subject, "", 0, who.test); err != nil {
		log.Warn("settlement %s: the org index was not written: %v", paymentID, err)
	} else if who.credit > 0 {
		// Paid in the buyer's currency against a quote: remember both figures, so a
		// refund or a dispute in that currency is taken back in the dollars credited.
		if _, _, err := paymentorg.Change(paymentID, func(r *paymentorg.PaymentOrg) bool {
			r.PaidCents, r.PaidCurrency, r.CreditCents = int64(charged), strings.ToLower(string(chargedCur)), int64(amount)
			return true
		}); err != nil {
			log.Error("RECONCILE: payment %s was credited %d against a quote of %d %s and the quote was not recorded, so a refund of it cannot be converted: %v", paymentID, amount, charged, chargedCur, err)
		}
	}
	if claim != nil {
		_ = idempotencykey.Complete(claim, paymentID)
	}
	if pi := stringField(pay, "payment_intent"); pi != "" {
		settleWallet(pi)
	}
	return nil
}

// settleWallet closes a pending intent that credited a wallet. It NEVER closes a
// plan's or an invoice's: those are finished by their own sale or payment, or
// refunded by the reconciler, and a webhook that closed one would leave a charge
// with no plan, no refund and no alarm.
func settleWallet(pi string) {
	p, found, err := pendingintent.Get(pi)
	if err != nil || !found || p.Purpose == pendingintent.Sale || p.Purpose == pendingintent.Invoice {
		return
	}
	if _, err := pendingintent.Settle(pi); err != nil {
		log.Warn("pending intent %s was not marked settled: %v", pi, err)
	}
}

// destination is WHERE a settled payment's money belongs: the ledger, the account
// inside it, and which books. It is the same three-part address
// [creditledger.CreditInput] names — and the same one the transaction model calls a
// Destination — because it is resolved once here and spent on both writes below.
type destination struct {
	org     string
	subject string
	test    bool
	// credit is what the payment funds when that is not what the processor took: a
	// local method's quoted USD. Zero means the settled amount itself.
	credit    currency.Cents
	creditCur currency.Type
}
