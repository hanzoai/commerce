package billing

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/billinginvoice"
	"hanzo.ai/commerce/models/dispute"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/paymentorg"
	"hanzo.ai/commerce/models/pendingintent"
	"hanzo.ai/commerce/models/subscription"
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

	. "hanzo.ai/commerce/types"
)

// settlementDestination answers who a settled payment funds, from what commerce
// ALREADY WROTE about that payment id — never from the callback's own fields.
//
// It returns one of three things, and the difference between the last two is the
// whole point:
//
//	an address — this payment funds prepaid balance and nothing has credited it yet.
//	(nil, "") — ACCOUNTED FOR. Some other path owns this payment's credit, so
//	crediting again would be the double-credit. Silent, because it is not a defect.
//	(nil, why) — UNATTRIBUTABLE. The money moved and this process cannot say whose
//	it is. Refused and reconciled by hand; there is no safe address to guess.
//
// An error means a record could not be READ, so none of the three is known yet:
// the delivery stays open and the provider redelivers it.
//
// The lookups are all keyed on the provider's payment id, and each one is a
// record commerce wrote itself:
//
//	THE PAYMENT INDEX names the org and wallet of every receipt a charge endpoint
//	wrote, wherever it wrote it. Indexed means credited, in whichever books.
//
//	A STAMPED LEDGER ROW is an in-session charge. Both card endpoints stamp the deposit
//	they write with (SourceKind, SourceId) at charge time, so this row means either
//	that an endpoint took this payment — in which case the host credited the spendable
//	ledger at its own resolved payer as the handler returned — or that an earlier
//	delivery of this very callback already credited it. Both are "already done".
//
//	A PAID INVOICE is a subscription charge. The money bought a PLAN: the collection
//	waterfall charges the card for the invoice REMAINDER and marks the invoice paid
//	with the processor's reference. Crediting a prepaid wallet for it would hand the
//	customer their subscription payment back as spendable balance.
//
//	A SUBSCRIPTION KEYED BY THE PROVIDER'S ID is a subscription billed OUTSIDE
//	commerce, reached only after the two above missed — so there is no local invoice
//	and no local deposit, and this callback is the only record of the money there
//	will be. Its UserId is the billing subject, the same <org> or <org>/<user> key
//	the endpoints resolve and the gate debits.
//
// EVERYTHING ELSE IS REFUSED: a payment link, a charge raised in the provider's
// dashboard, a checkout order's capture. Those really are unattributable here —
// commerce wrote nothing keyed on the payment id — and the previous code's habit of
// reaching for reference_id or customer_id is what put money in wallets that were an
// order id or a stranger's.
// pay is the SETTLED OBJECT, already unwrapped by the caller — the same map paymentID
// was read from. It is passed rather than re-derived because reading the subscription
// link off the ENVELOPE while the payment id came from the object inside it is how the
// two stopped describing one payment: a delivery nesting its object one level down
// answered a real id for the payment and nothing at all for the subscription, which is
// precisely the blank key the guard below now refuses.
func settlementDestination(db *datastore.Datastore, org *organization.Organization, event *processor.WebhookEvent, pay map[string]interface{}, kind, paymentID string) (*destination, string, error) {
	// THE PAYMENT INDEX FIRST, because it is the one record that is not in this
	// org's books. A charge taken in session writes its receipt in the PAYER's org
	// and then indexes the payment id to it (models/paymentorg); this delivery
	// resolved the org the processor account belongs to, which is a different
	// namespace for every payer but one. Without this read, every in-session charge
	// by a payer outside that org came back "no charge this process wrote", a
	// RECONCILE alarm for money that was already credited.
	if _, found, err := paymentorg.Get(paymentID); err != nil {
		return nil, "", fmt.Errorf("the payment index could not be read: %w", err)
	} else if found {
		return nil, "", nil
	}

	stamped := transaction.New(db)
	if found, err := stamped.Query().
		Filter("SourceKind=", kind).
		Filter("SourceId=", paymentID).
		Get(); err != nil {
		return nil, "", fmt.Errorf("the ledger could not be read: %w", err)
	} else if found {
		return nil, "", nil
	}

	inv := billinginvoice.New(db)
	if found, err := inv.Query().Filter("PaymentRef=", paymentID).Get(); err != nil {
		return nil, "", fmt.Errorf("the invoices could not be read: %w", err)
	} else if found {
		return nil, "", nil
	}

	// A PaymentIntent pre-registered for its buyer before their bank's step
	// (pendingintent) says whose it is and what for, whether or not the buyer's
	// browser ever came back. A sale's intent is finished by its sale, and a
	// reconciler refunds one that never is; a wallet's is credited here.
	if event.Processor == processor.Stripe {
		if pi := stringField(pay, "payment_intent"); pi != "" {
			p, found, err := pendingintent.Get(pi)
			if err != nil {
				return nil, "", fmt.Errorf("the pending intents could not be read: %w", err)
			}
			if found {
				amount, cur := settlementAmount(pay)
				wantCents, wantCur := p.Charged()
				switch {
				case p.Purpose == pendingintent.Sale || p.Purpose == pendingintent.Invoice:
					return nil, "", nil
				case int64(amount) != wantCents || !strings.EqualFold(string(cur), wantCur):
					return nil, fmt.Sprintf("intent %s was registered for %d %s and settled %d %s", pi, wantCents, wantCur, amount, cur), nil
				}
				// The receipt may already be in the PAYER's org, whose books are not the
				// event's org's: asked of both, or a payment the browser credited is
				// credited again.
				payer := transaction.New(datastore.New(nscontext.WithNamespace(db.Context, strings.ToLower(strings.TrimSpace(p.Org)))))
				if dup, derr := payer.Query().Filter("SourceKind=", kind).Filter("SourceId=", paymentID).Get(); derr != nil {
					return nil, "", fmt.Errorf("the payer's ledger could not be read: %w", derr)
				} else if dup {
					return nil, "", nil
				}
				d := &destination{org: strings.ToLower(strings.TrimSpace(p.Org)), subject: strings.ToLower(strings.TrimSpace(p.Subject)), test: p.Test}
				if p.PaidCurrency != "" {
					// The buyer paid the quoted local amount; the wallet gets the USD they agreed to buy.
					d.credit, d.creditCur = currency.Cents(p.Cents), currency.Type(p.Currency)
				}
				return d, "", nil
			}
		}
	}

	// Only a subscription lifecycle delivery carries a subscription to resolve. A
	// payment.* event that reached here named no subscription and matched no record
	// commerce wrote, which is exactly the unattributable case.
	if !strings.HasPrefix(event.Type, "subscription.") && !strings.HasPrefix(event.Type, "invoice.") {
		return nil, "no charge this process wrote carries this payment reference, and the payload names no subscription — the payer is unknown", nil
	}
	// A BLANK KEY IS NOT A LOOKUP, IT IS A WILDCARD, and this is the guard that says so.
	//
	// No production call site sets ProviderId — every subscription commerce creates
	// itself leaves it "" — so `Filter("ProviderId=", "")` does not miss. It MATCHES,
	// and .Get() answers with the first internal subscription in the org. A delivery
	// naming no subscription therefore credited a stranger's wallet for whatever
	// amount the payload asked for, which is the wildcard a signature forger would
	// aim at. The sibling reconciler has always refused a blank id up front
	// ([applySubscriptionEvent]); this asks the same question before the same query.
	//
	// It is stated here rather than left to the not-found branch because a blank key
	// never REACHES not-found: the emptier the payload, the more it matches.
	ref := subscriptionRef(event.Type, pay)
	if ref == "" {
		return nil, "the settlement names no subscription, so there is nothing to resolve a payer from", nil
	}
	sub := subscription.New(db)
	found, err := sub.Query().Filter("ProviderId=", ref).Get()
	if err != nil {
		return nil, "", fmt.Errorf("the subscriptions could not be read: %w", err)
	}
	if !found {
		return nil, "the subscription this settlement names is not in these books, so the payer is unknown", nil
	}
	subject := strings.ToLower(strings.TrimSpace(sub.UserId))
	if subject == "" {
		return nil, "the subscription this settlement names states no owner, so the payer is unknown", nil
	}
	return &destination{
		org:     strings.ToLower(strings.TrimSpace(org.Name)),
		subject: subject,
		// Which books, from the one authority the charge itself used: a sandbox
		// deployment's settlement funds the sandbox ledger and can never buy live
		// inference.
		test: org.TestMode(),
	}, "", nil
}

// subscriptionRef is the provider's SUBSCRIPTION id in a lifecycle delivery, or "".
//
// An explicit link is the only thing read for an INVOICE delivery. The object's own
// "id" used to be a general fallback, and it is a different thing on every event type
// this is asked about: on an invoice.paid it is the INVOICE's id, so the fallback
// quietly offered an invoice id as a subscription key. That is not merely a lookup
// that misses — paired with the blank-key wildcard it was the shape of a payload that
// resolves to somebody. A subscription is named or it is not.
//
// The one place the object's own id IS the subscription is a subscription.* delivery,
// where the object simply IS the subscription. That is a fact about the event type,
// so the event type is what decides it rather than a guess ordered by luck.
func subscriptionRef(eventType string, data map[string]interface{}) string {
	if s := firstNonEmpty(
		stringField(data, "subscription_id"),
		stringField(data, "subscriptionId"),
		stringField(data, "subscription"),
	); s != "" {
		return s
	}
	// THIS BRANCH IS SAFE ONLY BECAUSE [isSettlementEvent] EXCLUDES subscription.*.
	//
	// Read together, the bare id here and [settlementAmount]'s read of the same
	// attacker-supplied object are a mint: name any subscription's ProviderId, state
	// any amount, and its owner is credited. Nothing in THIS function prevents that.
	// What prevents it is that a subscription.* delivery never reaches
	// [applySettlementEvent] at all — only payment.completed, payment.updated and
	// invoice.paid settle, and this branch cannot fire for any of them.
	//
	// So the two guards are not equals: the event-type gate is the load-bearing one.
	// Adding ANY subscription.* type to isSettlementEvent turns this line into a live
	// mint, and it would look like a one-word change to whoever makes it. If a
	// subscription.* type ever has to settle, resolve its payer from a record commerce
	// wrote — the way the other branches do — before that type is added.
	if strings.HasPrefix(eventType, "subscription.") {
		return stringField(data, "id")
	}
	return ""
}

// chargeSourceKind is the ledger SourceKind under which a processor's own charge
// reference is filed. It is ONE function because two sides must spell it identically:
// the card endpoints stamp a settled charge with it, and this callback looks that charge
// up by it. Two literals drift, the lookup silently finds nothing, and "nothing" here
// reads exactly like "no endpoint ever took this payment" — which credits it twice.
//
// It carries the processor's name because the reference inside it is that processor's,
// and two processors' id spaces are not one space. For Square it is the same
// "square-payment" every row already written by this callback carries.
func chargeSourceKind(p processor.ProcessorType) string {
	name := strings.ToLower(strings.TrimSpace(string(p)))
	if name == "" {
		return ""
	}
	return name + "-payment"
}

// reconcileSettlement is the ONE answer to "money arrived and this process cannot say
// whose it is".
//
// It is loud and it credits nothing, and those are the same decision. Every address
// available to guess with belongs to somebody else — the service org whose token
// resolved the namespace, the provider's own customer id, an order id sitting in
// reference_id — so a guess is not a slightly-wrong credit, it is a customer's money
// in a stranger's wallet, reported as success. The refusal names the payment, the
// books it was refused in, and the endpoint that settles it, because a settled payment
// nobody is told about is the defect this whole path exists to end.
func reconcileSettlement(org *organization.Organization, event *processor.WebhookEvent, paymentID, why string) {
	log.Error("RECONCILE: a settled payment could not be attributed and NO balance was credited — "+
		"payment=%s provider=%s eventType=%s books=%s test=%v why=%s recovery=identify the payer and issue the balance with POST /v1/admin/grants, or refund the charge with the processor",
		paymentID, event.Processor, event.Type, org.Name, org.TestMode(), why)
}

// settlementAmount extracts the captured amount (cents) and currency from a
// provider payment object. Square nests it under amount_money{amount,currency}.
func settlementAmount(data Map) (currency.Cents, currency.Type) {
	cur := currency.USD
	if m, ok := data["amount_money"].(map[string]interface{}); ok {
		amt, ok := numberField(m, "amount")
		if !ok {
			return 0, cur
		}
		if c := stringField(m, "currency"); c != "" {
			cur = currency.Type(strings.ToLower(c))
		}
		return currency.Cents(amt), cur
	}
	// Flat fallbacks used by other processors.
	if c := stringField(data, "currency"); c != "" {
		cur = currency.Type(strings.ToLower(c))
	}
	amt, ok := numberField(data, "amount")
	if !ok {
		return 0, cur
	}
	return currency.Cents(amt), cur
}

// unwrapObject returns data[key] as a map when present (Square nests the
// changed resource one level deep, e.g. data.object.payment), otherwise the
// data map itself (processors that expose fields at the top level).
func unwrapObject(data Map, key string) map[string]interface{} {
	if inner, ok := data[key].(map[string]interface{}); ok {
		return inner
	}
	return data
}

func stringField(m map[string]interface{}, key string) string {
	v, _ := m[key].(string)
	return strings.TrimSpace(v)
}

// numberField reads a MINOR-UNIT amount out of a decoded webhook body, and
// reports whether it could be read exactly.
//
// Every processor that reaches here states the amount in minor units as a whole
// number — Square's amount_money.amount and Stripe's amount are both integer
// cents — but the body arrives as map[string]interface{}, so encoding/json has
// already turned each one into a float64. A whole number survives that exactly.
//
// A FRACTIONAL value therefore does not mean "cents with a fraction", it means
// the payload is not the shape this code assumes — most likely major units, so
// 19.99 is a $19.99 payment and not 19 cents. int64() truncated it, and because
// this feeds a Deposit credited to a customer, it under-credited them by two
// orders of magnitude and did it silently.
//
// There is no safe guess between the two readings, so this refuses. The caller
// already treats a non-positive amount as "record the event, write no ledger
// row" and warns, which is exactly the right outcome for an amount we cannot
// read.
func numberField(m map[string]interface{}, key string) (int64, bool) {
	switch n := m[key].(type) {
	case float64:
		if n != math.Trunc(n) {
			return 0, false
		}
		return int64(n), true
	case int64:
		return n, true
	case int:
		return int64(n), true
	}
	return 0, false
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// applySubscriptionEvent reconciles the local subscription row with a
// lifecycle event from the payment provider.
func applySubscriptionEvent(db *datastore.Datastore, event *processor.WebhookEvent) error {
	// The provider's SUBSCRIPTION id, which for an invoice delivery is not the
	// object's own id — see [subscriptionRef]. Reading "id" alone meant every
	// invoice.* event looked a subscription up by an INVOICE id, found none, and
	// silently left the local row stale.
	id := subscriptionRef(event.Type, event.Data)
	if id == "" {
		return nil
	}

	sub := subscription.New(db)
	found, err := sub.Query().Filter("ProviderId=", id).Get()
	if err != nil {
		return fmt.Errorf("subscription %s: %w", id, err)
	}
	if !found {
		// Unknown subscription — likely created outside commerce.
		return nil
	}

	if status, ok := event.Data["status"].(string); ok && status != "" {
		sub.Status = subscription.Status(status)
	}
	if event.Type == "subscription.canceled" {
		sub.Canceled = true
		sub.CanceledAt = time.Now().UTC()
	}
	if err := sub.Update(); err != nil {
		return fmt.Errorf("subscription %s: %w", sub.Id(), err)
	}
	return nil
}

// tryValidateWebhook asks the processor the path names, and only it, to verify a
// delivery. A name no processor is registered under, and a processor that holds
// no webhook secret, are refused.
//
// Inbound validation ignores the disabled-processor deny policy (which governs
// OUTBOUND charge selection only): a processor disabled for new charges — e.g.
// Stripe — must still validate its existing customers' webhook deliveries. Hence
// Registered, not Get.
func tryValidateWebhook(ctx context.Context, providerHint string, payload []byte, signature string) (*processor.WebhookEvent, error) {
	p, err := processor.Global().Registered(processor.ProcessorType(providerHint))
	if err != nil {
		return nil, fmt.Errorf("%w: no processor named %q", processor.ErrWebhookValidationFailed, providerHint)
	}
	// Only a processor that holds the secret its deliveries are signed with may
	// verify one. Every provider package is registered, configured or not, and
	// some verifiers need no secret at all (a public-chain lookup, a certificate
	// fetched from a URL the payload names); asking one of those would let a
	// caller author an event.
	if rx, ok := p.(processor.WebhookReceiver); !ok || !rx.ReceivesWebhooks() {
		return nil, fmt.Errorf("%w: %q holds no webhook secret", processor.ErrWebhookValidationFailed, providerHint)
	}
	evt, err := p.ValidateWebhook(ctx, payload, signature)
	if err != nil {
		return nil, err
	}
	if evt != nil && evt.ID == "" {
		// The event id is the delivery guard's key; an event without one cannot
		// be recorded once, so it is not applied at all.
		return nil, fmt.Errorf("%w: %s delivery carries no event id", processor.ErrWebhookValidationFailed, providerHint)
	}
	if evt != nil && evt.Processor == processor.PayPal {
		normalizePayPalWebhookEvent(evt)
	}
	if evt != nil && evt.Processor == processor.Stripe {
		normalizeStripeWebhookEvent(evt)
	}
	return evt, nil
}

// encodePayPalWebhookHeaders packs PayPal's 5 transmission signature headers
// into the JSON object paypal.Provider.ValidateWebhook forwards to
// POST /v1/notifications/verify-webhook-signature.
func encodePayPalWebhookHeaders(h http.Header) string {
	sig := strings.TrimSpace(h.Get("Paypal-Transmission-Sig"))
	if sig == "" {
		return ""
	}
	b, err := json.Marshal(map[string]string{
		"transmission_id":   strings.TrimSpace(h.Get("Paypal-Transmission-Id")),
		"transmission_time": strings.TrimSpace(h.Get("Paypal-Transmission-Time")),
		"cert_url":          strings.TrimSpace(h.Get("Paypal-Cert-Url")),
		"auth_algo":         strings.TrimSpace(h.Get("Paypal-Auth-Algo")),
		"transmission_sig":  sig,
	})
	if err != nil {
		return ""
	}
	return string(b)
}

// normalizePayPalWebhookEvent maps PayPal REST API v2 event types and resource
// payloads into the canonical settlement, refund, dispute, and subscription
// event shapes HandleProviderWebhook applies.
func normalizePayPalWebhookEvent(evt *processor.WebhookEvent) {
	if evt == nil {
		return
	}
	if evt.Data == nil {
		evt.Data = map[string]interface{}{}
	}
	rawType := strings.ToUpper(strings.TrimSpace(evt.Type))
	evt.Data["paypal_event_type"] = evt.Type
	res, _ := evt.Data["resource"].(map[string]interface{})

	switch rawType {
	case "PAYMENT.CAPTURE.COMPLETED":
		evt.Type = "payment.completed"
		populatePayPalPaymentData(evt.Data, res, "COMPLETED")
	case "PAYMENT.CAPTURE.PENDING":
		evt.Type = "payment.updated"
		populatePayPalPaymentData(evt.Data, res, "PENDING")
	case "PAYMENT.CAPTURE.DENIED", "PAYMENT.CAPTURE.DECLINED":
		evt.Type = "payment.failed"
		populatePayPalPaymentData(evt.Data, res, strings.TrimPrefix(rawType, "PAYMENT.CAPTURE."))
	case "PAYMENT.CAPTURE.REFUNDED":
		evt.Type = "refund.updated"
		populatePayPalRefundData(evt.Data, res, false)
	case "PAYMENT.CAPTURE.REVERSED":
		evt.Type = "refund.updated"
		populatePayPalRefundData(evt.Data, res, true)
	case "CUSTOMER.DISPUTE.CREATED", "CUSTOMER.DISPUTE.UPDATED", "CUSTOMER.DISPUTE.RESOLVED":
		evt.Type = "dispute.state.updated"
		populatePayPalDisputeData(evt.Data, res)
	case "BILLING.SUBSCRIPTION.CANCELLED", "BILLING.SUBSCRIPTION.SUSPENDED", "BILLING.SUBSCRIPTION.EXPIRED":
		evt.Type = "subscription.canceled"
		if id := stringField(res, "id"); id != "" {
			evt.Data["id"] = id
		}
		evt.Data["status"] = "canceled"
	case "BILLING.SUBSCRIPTION.ACTIVATED", "BILLING.SUBSCRIPTION.UPDATED", "BILLING.SUBSCRIPTION.RE-ACTIVATED":
		evt.Type = "subscription.updated"
		if id := stringField(res, "id"); id != "" {
			evt.Data["id"] = id
		}
		if st := strings.ToLower(stringField(res, "status")); st != "" {
			evt.Data["status"] = st
		}
	}
}

func parsePayPalMoneyMap(raw interface{}) map[string]interface{} {
	m, ok := raw.(map[string]interface{})
	if !ok {
		return nil
	}
	valStr := stringField(m, "value")
	curCode := stringField(m, "currency_code")
	if curCode == "" {
		curCode = stringField(m, "currency")
	}
	if valStr == "" || curCode == "" {
		return nil
	}
	cur := currency.Type(strings.ToLower(curCode))
	cents, err := cur.Parse(valStr)
	if err != nil {
		return nil
	}
	return map[string]interface{}{
		"amount":   int64(cents),
		"currency": strings.ToUpper(curCode),
	}
}

func populatePayPalPaymentData(dst map[string]interface{}, res map[string]interface{}, defaultStatus string) {
	if res == nil {
		return
	}
	pay := map[string]interface{}{}
	if id := stringField(res, "id"); id != "" {
		pay["id"] = id
	}
	st := stringField(res, "status")
	if st == "" {
		st = defaultStatus
	}
	if st != "" {
		pay["status"] = st
	}
	if am := parsePayPalMoneyMap(res["amount"]); am != nil {
		pay["amount_money"] = am
	}
	dst["payment"] = pay
}

func populatePayPalRefundData(dst map[string]interface{}, res map[string]interface{}, forceCompleted bool) {
	if res == nil {
		return
	}
	rf := map[string]interface{}{}
	id := stringField(res, "id")
	if id != "" {
		rf["id"] = id
	}
	captureID := firstNonEmpty(
		stringField(res, "capture_id"),
		stringField(res, "payment_id"),
		extractPayPalCaptureIDFromLinks(res["links"]),
	)
	if captureID == "" && forceCompleted {
		captureID = id
	}
	if captureID != "" {
		rf["payment_id"] = captureID
	}
	st := stringField(res, "status")
	if forceCompleted || st == "" {
		st = "COMPLETED"
	}
	rf["status"] = st
	if am := parsePayPalMoneyMap(res["amount"]); am != nil {
		rf["amount_money"] = am
	}
	dst["refund"] = rf
}

func extractPayPalCaptureIDFromLinks(raw interface{}) string {
	links, ok := raw.([]interface{})
	if !ok {
		return ""
	}
	const marker = "/v2/payments/captures/"
	for _, item := range links {
		lm, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		rel := strings.ToLower(stringField(lm, "rel"))
		href := stringField(lm, "href")
		if rel != "up" && !strings.Contains(href, marker) {
			continue
		}
		if idx := strings.Index(href, marker); idx >= 0 {
			rest := href[idx+len(marker):]
			if slash := strings.IndexAny(rest, "/?#"); slash >= 0 {
				rest = rest[:slash]
			}
			if rest = strings.TrimSpace(rest); rest != "" {
				return rest
			}
		}
	}
	return ""
}

func populatePayPalDisputeData(dst map[string]interface{}, res map[string]interface{}) {
	if res == nil {
		return
	}
	dp := map[string]interface{}{}
	id := firstNonEmpty(stringField(res, "dispute_id"), stringField(res, "id"))
	if id != "" {
		dp["id"] = id
	}
	paymentID := firstNonEmpty(stringField(res, "payment_id"), extractPayPalDisputedCaptureID(res["disputed_transactions"]))
	if paymentID != "" {
		dp["payment_id"] = paymentID
	}
	dp["state"] = mapPayPalDisputeState(res)
	if ut := firstNonEmpty(stringField(res, "update_time"), stringField(res, "create_time")); ut != "" {
		dp["updated_at"] = ut
	}
	am := parsePayPalMoneyMap(res["dispute_amount"])
	if am == nil {
		am = parsePayPalMoneyMap(res["amount"])
	}
	if am != nil {
		dp["amount_money"] = am
	}
	dst["dispute"] = dp
}

func extractPayPalDisputedCaptureID(raw interface{}) string {
	txs, ok := raw.([]interface{})
	if !ok {
		return ""
	}
	for _, item := range txs {
		tm, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		if id := stringField(tm, "seller_transaction_id"); id != "" {
			return id
		}
	}
	return ""
}

func mapPayPalDisputeState(res map[string]interface{}) string {
	stage := strings.ToUpper(stringField(res, "dispute_life_cycle_stage"))
	status := strings.ToUpper(stringField(res, "status"))
	outcome := ""
	if om, ok := res["dispute_outcome"].(map[string]interface{}); ok {
		outcome = strings.ToUpper(stringField(om, "outcome_code"))
	}
	if stage == "INQUIRY" {
		switch status {
		case "WAITING_FOR_SELLER_RESPONSE":
			return "INQUIRY_EVIDENCE_REQUIRED"
		case "RESOLVED":
			return "INQUIRY_CLOSED"
		default:
			return "INQUIRY_PROCESSING"
		}
	}
	if status == "RESOLVED" {
		switch outcome {
		case "RESOLVED_SELLER_FAVOUR", "CANCELED_BY_BUYER":
			return dispute.StateWon
		case "ACCEPTED":
			return "ACCEPTED"
		default:
			return "LOST"
		}
	}
	if status == "WAITING_FOR_SELLER_RESPONSE" {
		return "EVIDENCE_REQUIRED"
	}
	return "PROCESSING"
}
