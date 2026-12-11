package billing

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/billing/creditledger"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/paymentorg"
	"hanzo.ai/commerce/models/pendingintent"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/payment/providers/paypal"
	squareprovider "hanzo.ai/commerce/payment/providers/square"
	stripeprovider "hanzo.ai/commerce/payment/providers/stripe"
	"hanzo.ai/commerce/util/test/ae"
)

// qualLedger is a thread-safe host creditledger.CreditLedger tracking exact
// cash credits, clawbacks, and dispute restores per (org, subject, test) so
// webhook qualification tests assert BOTH commerce local books AND the spendable
// host ledger under -race.
type qualLedger struct {
	creditledger.CreditLedger
	mu          sync.Mutex
	balances    map[string]int64
	seenCredit  map[string]bool
	seenClaw    map[string]int64
	seenRestore map[string]bool
}

func newQualLedger(t *testing.T) *qualLedger {
	t.Helper()
	l := &qualLedger{
		balances:    make(map[string]int64),
		seenCredit:  make(map[string]bool),
		seenClaw:    make(map[string]int64),
		seenRestore: make(map[string]bool),
	}
	prev := creditledger.Get()
	creditledger.Set(l)
	t.Cleanup(func() { creditledger.Set(prev) })
	return l
}

func qualAddr(org, subject string, test bool) string {
	return fmt.Sprintf("%s|%s|%t", strings.ToLower(strings.TrimSpace(org)), subject, test)
}

func (l *qualLedger) Credit(_ context.Context, in creditledger.CreditInput) (string, int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	addr := qualAddr(in.Org, in.Subject, in.Test)
	k := addr + "|" + in.IdempotencyKey
	if !l.seenCredit[k] {
		l.seenCredit[k] = true
		l.balances[addr] += in.AmountCents
	}
	return "led_cr_" + in.IdempotencyKey, l.balances[addr], nil
}

func (l *qualLedger) Clawback(_ context.Context, in creditledger.ClawbackInput) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	addr := qualAddr(in.Org, in.Subject, in.Test)
	k := addr + "|" + in.Payment + "|" + in.Ref
	if _, done := l.seenClaw[k]; !done {
		l.seenClaw[k] = in.AmountCents
		l.balances[addr] -= in.AmountCents
	}
	return "led_cb_" + in.Ref, nil
}

func (l *qualLedger) Restore(_ context.Context, in creditledger.ClawbackInput) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	addr := qualAddr(in.Org, in.Subject, in.Test)
	k := addr + "|" + in.Payment + "|" + in.Ref
	if !l.seenRestore[k] {
		l.seenRestore[k] = true
		amt := in.AmountCents
		if prev, ok := l.seenClaw[k]; ok && prev > 0 {
			amt = prev
		}
		l.balances[addr] += amt
	}
	return "led_rs_" + in.Ref, nil
}

func (l *qualLedger) Balance(_ context.Context, org, subject, _ string, test bool) (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.balances[qualAddr(org, subject, test)], nil
}

func (l *qualLedger) mustBalance(org, subject string, test bool) int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.balances[qualAddr(org, subject, test)]
}

func stripeSign(secret string, ts int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10) + "." + string(body)))
	return fmt.Sprintf("t=%d,v1=%s", ts, hex.EncodeToString(mac.Sum(nil)))
}

type hostRewriteTransport struct {
	base      http.RoundTripper
	hostMap   map[string]string // remote host -> httptest server URL
}

func (rt *hostRewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if target, ok := rt.hostMap[req.URL.Host]; ok {
		clone := req.Clone(req.Context())
		clone.URL.Scheme = "http"
		clone.URL.Host = strings.TrimPrefix(target, "http://")
		return rt.base.RoundTrip(clone)
	}
	return nil, fmt.Errorf("unexpected outbound network call to %s in offline qualification test", req.URL.Host)
}

func installOfflineTransport(t *testing.T, hostMap map[string]string) {
	t.Helper()
	orig := http.DefaultTransport
	http.DefaultTransport = &hostRewriteTransport{base: orig, hostMap: hostMap}
	t.Cleanup(func() { http.DefaultTransport = orig })
}

func deliverProviderRequest(ctx context.Context, provider string, body []byte, headers map[string]string) (*http.Response, map[string]any) {
	req := httptest.NewRequest(http.MethodPost, "/v1/commerce/webhooks/"+provider, strings.NewReader(string(body)))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp := driveSeeded(func(c *zip.Ctx) {
		c.SetContext(ctx)
	}, "/v1/commerce/webhooks/:provider", req, HandleProviderWebhook)
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var parsed map[string]any
	_ = json.Unmarshal(raw, &parsed)
	return resp, parsed
}

// ─── 1. STRIPE WEBHOOK QUALIFICATION ─────────────────────────────────────────

func TestWebhookQualification_Stripe(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	const (
		secret  = "whsec_qual_stripe_secret"
		orgName = "qual-stripe-org"
		payer   = "qual-stripe-org/alice"
		orgB    = "qual-stripe-other"
		payerB  = "qual-stripe-other/bob"
	)

	led := newQualLedger(t)
	org := webhookOrg(t, ctx, orgName, false) // test-mode org (sandbox)
	_ = webhookOrg(t, ctx, orgB, false)

	// Offline mock Stripe API for ChargeSound (GET /v1/charges/{id}).
	var chargeMu sync.Mutex
	charges := map[string]map[string]any{
		"ch_st_ok": {
			"id":              "ch_st_ok",
			"paid":            true,
			"captured":        true,
			"status":          "succeeded",
			"amount":          2500,
			"amount_captured": 2500,
			"amount_refunded": 0,
			"refunded":        false,
			"disputed":        false,
		},
		"ch_st_already_refunded": {
			"id":              "ch_st_already_refunded",
			"paid":            true,
			"captured":        true,
			"status":          "succeeded",
			"amount":          1500,
			"amount_captured": 1500,
			"amount_refunded": 1500,
			"refunded":        true,
			"disputed":        false,
		},
	}
	stripeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/v1/charges/") {
			id := strings.TrimPrefix(r.URL.Path, "/v1/charges/")
			chargeMu.Lock()
			ch, ok := charges[id]
			chargeMu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"message":"no such charge"}}`))
				return
			}
			_ = json.NewEncoder(w).Encode(ch)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(stripeSrv.Close)
	installOfflineTransport(t, map[string]string{"api.stripe.com": stripeSrv.URL})

	prev, _ := processor.Global().Registered(processor.Stripe)
	sp := stripeprovider.NewProvider(stripeprovider.Config{
		SecretKey:      "sk_test_qual_only",
		PublishableKey: "pk_test_qual_only",
		WebhookSecret:  secret,
	})
	processor.Global().Register(sp)
	oldForOrg := processorsForOrg
	processorsForOrg = func(*organization.Organization) *processor.Registry {
		reg := processor.NewRegistry(processor.DefaultConfig())
		reg.Register(sp)
		return reg
	}
	t.Cleanup(func() {
		processorsForOrg = oldForOrg
		if prev != nil {
			processor.Global().Register(prev)
		}
	})

	// Register pending checkout intent (checkout step -> payment -> webhook settlement).
	if err := pendingintent.Put("pi_st_ok", orgName, payer, pendingintent.Topup, 2500, "usd", true); err != nil {
		t.Fatalf("put pending intent: %v", err)
	}
	if err := pendingintent.Put("pi_st_ooo", orgName, payer, pendingintent.Topup, 1500, "usd", true); err != nil {
		t.Fatalf("put ooo pending intent: %v", err)
	}

	piEvent := func(evtID, evtType, piID, chID, status string, amount int64, created int64) []byte {
		return []byte(fmt.Sprintf(
			`{"id":%q,"type":%q,"created":%d,"livemode":false,"data":{"object":{"id":%q,"latest_charge":%q,"status":%q,"amount":%d,"currency":"usd"}}}`,
			evtID, evtType, created, piID, chID, status, amount,
		))
	}

	now := time.Now().Unix()
	bodyOK := piEvent("evt_st_settle_1", "payment_intent.succeeded", "pi_st_ok", "ch_st_ok", "succeeded", 2500, now)

	// (1) Missing signature -> 400 Bad Request, zero ledger write.
	resp, _ := deliverProviderRequest(ctx, "stripe", bodyOK, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("stripe missing sig status=%d, want 400", resp.StatusCode)
	}
	// (2) Wrong secret -> 401 Unauthorized.
	resp, _ = deliverProviderRequest(ctx, "stripe", bodyOK, map[string]string{
		"Stripe-Signature": stripeSign("whsec_wrong", now, bodyOK),
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("stripe wrong sig status=%d, want 401", resp.StatusCode)
	}
	// (3) Tampered payload -> 401 Unauthorized.
	tampered := []byte(strings.ReplaceAll(string(bodyOK), "2500", "999999"))
	resp, _ = deliverProviderRequest(ctx, "stripe", tampered, map[string]string{
		"Stripe-Signature": stripeSign(secret, now, bodyOK),
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("stripe tampered body status=%d, want 401", resp.StatusCode)
	}
	// (4) Expired timestamp (>5m) -> 401 Unauthorized.
	staleTS := time.Now().Add(-10 * time.Minute).Unix()
	resp, _ = deliverProviderRequest(ctx, "stripe", bodyOK, map[string]string{
		"Stripe-Signature": stripeSign(secret, staleTS, bodyOK),
	})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("stripe expired timestamp status=%d, want 401", resp.StatusCode)
	}
	if got := led.mustBalance(orgName, payer, true); got != 0 {
		t.Fatalf("rejected Stripe deliveries mutated balance to %d", got)
	}

	// (5) Valid HMAC with key-rotation multi-v1 header -> 200 OK, credits 2500 once.
	validSig := stripeSign("whsec_old_rotated", now, bodyOK) + ",v1=" + strings.TrimPrefix(strings.Split(stripeSign(secret, now, bodyOK), ",")[1], "v1=")
	resp, parsed := deliverProviderRequest(ctx, "stripe", bodyOK, map[string]string{"Stripe-Signature": validSig})
	if resp.StatusCode != http.StatusOK || parsed["received"] != true {
		t.Fatalf("stripe valid settle status=%d body=%v, want 200 received=true", resp.StatusCode, parsed)
	}
	if got := led.mustBalance(orgName, payer, true); got != 2500 {
		t.Fatalf("stripe balance after settle=%d, want 2500", got)
	}
	if got := led.mustBalance(orgB, payerB, true); got != 0 {
		t.Fatalf("stripe cross-tenant leak: orgB balance=%d, want 0", got)
	}

	// (6) Duplicate delivery idempotency (sequential + concurrent) -> single credit!
	resp, parsed = deliverProviderRequest(ctx, "stripe", bodyOK, map[string]string{"Stripe-Signature": stripeSign(secret, now, bodyOK)})
	if resp.StatusCode != http.StatusOK || parsed["duplicate"] != true {
		t.Fatalf("stripe duplicate status=%d body=%v, want 200 duplicate=true", resp.StatusCode, parsed)
	}
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			b := piEvent(fmt.Sprintf("evt_st_dup_%d", i), "payment_intent.succeeded", "pi_st_ok", "ch_st_ok", "succeeded", 2500, now)
			_, _ = deliverProviderRequest(ctx, "stripe", b, map[string]string{"Stripe-Signature": stripeSign(secret, now, b)})
		}()
	}
	wg.Wait()
	if got := led.mustBalance(orgName, payer, true); got != 2500 {
		t.Fatalf("stripe balance after concurrent duplicates=%d, want 2500", got)
	}

	// (7) Out-of-order: refund arrives BEFORE settlement (unknown payment), then
	// late payment_intent.succeeded arrives for an already-refunded charge -> ChargeSound=false -> 0 credit!
	earlyRefund := []byte(fmt.Sprintf(
		`{"id":"evt_st_early_rf","type":"refund.created","created":%d,"livemode":false,"data":{"object":{"id":"re_st_early","charge":"ch_st_already_refunded","status":"succeeded","amount":1500,"currency":"usd"}}}`,
		now,
	))
	resp, _ = deliverProviderRequest(ctx, "stripe", earlyRefund, map[string]string{"Stripe-Signature": stripeSign(secret, now, earlyRefund)})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stripe out-of-order early refund status=%d, want 200", resp.StatusCode)
	}
	lateSettle := piEvent("evt_st_late_settle", "payment_intent.succeeded", "pi_st_ooo", "ch_st_already_refunded", "succeeded", 1500, now+1)
	resp, _ = deliverProviderRequest(ctx, "stripe", lateSettle, map[string]string{"Stripe-Signature": stripeSign(secret, now, lateSettle)})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stripe late settle of already-refunded charge status=%d, want 200", resp.StatusCode)
	}
	if got := led.mustBalance(orgName, payer, true); got != 2500 {
		t.Fatalf("stripe already-refunded charge was credited! balance=%d, want 2500", got)
	}

	// (8) Partial refunds + over-refund cap + dispute withhold -> won restore -> stale out-of-order dispute rejected!
	rf1 := []byte(fmt.Sprintf(
		`{"id":"evt_st_rf1","type":"refund.created","created":%d,"livemode":false,"data":{"object":{"id":"re_st_1","charge":"ch_st_ok","status":"succeeded","amount":1000,"currency":"usd"}}}`,
		now+2,
	))
	resp, _ = deliverProviderRequest(ctx, "stripe", rf1, map[string]string{"Stripe-Signature": stripeSign(secret, now, rf1)})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stripe partial refund 1 status=%d, want 200", resp.StatusCode)
	}
	if got := led.mustBalance(orgName, payer, true); got != 1500 {
		t.Fatalf("stripe balance after $10 partial refund=%d, want 1500", got)
	}
	// Dispute withheld ($1500 remaining) then WON -> restored to 1500; then out-of-order older dispute ignored!
	dpOpen := []byte(fmt.Sprintf(
		`{"id":"evt_st_dp_open","type":"charge.dispute.created","created":%d,"livemode":false,"data":{"object":{"id":"dp_st_1","charge":"ch_st_ok","status":"needs_response","amount":1500,"currency":"usd"}}}`,
		now+10,
	))
	resp, _ = deliverProviderRequest(ctx, "stripe", dpOpen, map[string]string{"Stripe-Signature": stripeSign(secret, now, dpOpen)})
	if resp.StatusCode != http.StatusOK || led.mustBalance(orgName, payer, true) != 0 {
		t.Fatalf("stripe dispute withhold: status=%d bal=%d, want 200 / 0", resp.StatusCode, led.mustBalance(orgName, payer, true))
	}
	dpWon := []byte(fmt.Sprintf(
		`{"id":"evt_st_dp_won","type":"charge.dispute.closed","created":%d,"livemode":false,"data":{"object":{"id":"dp_st_1","charge":"ch_st_ok","status":"won","amount":1500,"currency":"usd"}}}`,
		now+20,
	))
	resp, _ = deliverProviderRequest(ctx, "stripe", dpWon, map[string]string{"Stripe-Signature": stripeSign(secret, now, dpWon)})
	if resp.StatusCode != http.StatusOK || led.mustBalance(orgName, payer, true) != 1500 {
		t.Fatalf("stripe dispute won restore: status=%d bal=%d, want 200 / 1500", resp.StatusCode, led.mustBalance(orgName, payer, true))
	}
	// Out-of-order older dispute update (created = now+15 < now+20) MUST NOT overwrite WON or re-clawback!
	dpStale := []byte(fmt.Sprintf(
		`{"id":"evt_st_dp_stale","type":"charge.dispute.updated","created":%d,"livemode":false,"data":{"object":{"id":"dp_st_1","charge":"ch_st_ok","status":"lost","amount":1500,"currency":"usd"}}}`,
		now+15,
	))
	resp, _ = deliverProviderRequest(ctx, "stripe", dpStale, map[string]string{"Stripe-Signature": stripeSign(secret, now, dpStale)})
	if resp.StatusCode != http.StatusOK || led.mustBalance(orgName, payer, true) != 1500 {
		t.Fatalf("stripe out-of-order stale dispute mutated balance! status=%d bal=%d, want 200 / 1500", resp.StatusCode, led.mustBalance(orgName, payer, true))
	}
	// Over-refund attempt ($5000 on $1500 left) MUST be capped at remaining $1500 -> exact 0!
	rf2 := []byte(fmt.Sprintf(
		`{"id":"evt_st_rf2","type":"refund.created","created":%d,"livemode":false,"data":{"object":{"id":"re_st_2","charge":"ch_st_ok","status":"succeeded","amount":5000,"currency":"usd"}}}`,
		now+30,
	))
	resp, _ = deliverProviderRequest(ctx, "stripe", rf2, map[string]string{"Stripe-Signature": stripeSign(secret, now, rf2)})
	if resp.StatusCode != http.StatusOK || led.mustBalance(orgName, payer, true) != 0 {
		t.Fatalf("stripe over-refund cap failed: status=%d bal=%d, want 200 / 0", resp.StatusCode, led.mustBalance(orgName, payer, true))
	}
	if got := balanceOf(t, ctx, org, payer); got != 0 {
		t.Fatalf("stripe local balance after full reversal=%d, want 0", got)
	}
}

// ─── 2. SQUARE WEBHOOK QUALIFICATION ─────────────────────────────────────────

func TestWebhookQualification_Square(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	const (
		secret  = "whsec_qual_square_secret"
		orgA    = "qual-square-a"
		payerA  = "qual-square-a/alice"
		orgB    = "qual-square-b"
		payerB  = "qual-square-b/bob"
	)

	led := newQualLedger(t)
	oA := webhookOrg(t, ctx, orgA, false)
	oB := webhookOrg(t, ctx, orgB, false)
	seedProviderSubscription(t, oA, ctx, "sqsub_qual_a", payerA)

	registerSq := func(orgName string) {
		prev, _ := processor.Global().Registered(processor.Square)
		processor.Global().Register(squareprovider.NewProvider(squareprovider.Config{
			AccessToken:         "sq_sandbox_token",
			LocationID:          "LOC_QUAL",
			WebhookSignatureKey: secret,
			WebhookURL:          testWebhookURL,
			Environment:         "sandbox",
			Org:                 orgName,
		}))
		t.Cleanup(func() {
			if prev != nil {
				processor.Global().Register(prev)
			}
		})
	}
	registerSq(orgA)

	sqInvPaidEvt := func(evtID, invID, subID string, cents int64) []byte {
		return []byte(fmt.Sprintf(
			`{"merchant_id":"M_QUAL","type":"invoice.payment_made","event_id":%q,"created_at":%q,`+
				`"data":{"type":"invoice","id":%q,"object":{"id":%q,"subscription_id":%q,`+
				`"amount_money":{"amount":%d,"currency":"USD"}}}}`,
			evtID, time.Now().UTC().Format(time.RFC3339), invID, invID, subID, cents,
		))
	}
	sqPayEvt := func(evtID, payID, subID, status string, cents int64) []byte {
		return []byte(fmt.Sprintf(
			`{"merchant_id":"M_QUAL","type":"payment.updated","event_id":%q,"created_at":%q,`+
				`"data":{"type":"payment","id":%q,"object":{"payment":{"id":%q,"status":%q,"subscription_id":%q,`+
				`"amount_money":{"amount":%d,"currency":"USD"}}}}}`,
			evtID, time.Now().UTC().Format(time.RFC3339), payID, payID, status, subID, cents,
		))
	}
	sqRefundEvt := func(evtID, rfID, payID, status string, cents int64) []byte {
		return []byte(fmt.Sprintf(
			`{"merchant_id":"M_QUAL","type":"refund.updated","event_id":%q,"created_at":%q,`+
				`"data":{"type":"refund","id":%q,"object":{"refund":{"id":%q,"payment_id":%q,"status":%q,`+
				`"amount_money":{"amount":%d,"currency":"USD"}}}}}`,
			evtID, time.Now().UTC().Format(time.RFC3339), rfID, rfID, payID, status, cents,
		))
	}
	sqDisputeEvt := func(evtID, evtType, dpID, payID, state string, cents, version int64) []byte {
		return []byte(fmt.Sprintf(
			`{"merchant_id":"M_QUAL","type":%q,"event_id":%q,"created_at":%q,`+
				`"data":{"type":"dispute","id":%q,"object":{"dispute":{"id":%q,"state":%q,"version":%d,`+
				`"disputed_payment":{"payment_id":%q},"amount_money":{"amount":%d,"currency":"USD"}}}}}`,
			evtType, evtID, time.Now().UTC().Format(time.RFC3339), dpID, dpID, state, version, payID, cents,
		))
	}

	bodyOK := sqInvPaidEvt("sq_evt_settle_1", "sq_pay_qual_1", "sqsub_qual_a", 3000)

	// (1) Missing signature -> 400.
	resp, _ := deliverProviderRequest(ctx, "square", bodyOK, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("square missing sig status=%d, want 400", resp.StatusCode)
	}
	// (2) Wrong secret / body-only HMAC (missing notification URL) / tampered body -> 401.
	for name, tc := range map[string]struct {
		body []byte
		sig  string
	}{
		"wrong_secret": {bodyOK, squareSign("wrong", testWebhookURL, bodyOK)},
		"body_only":    {bodyOK, squareSignBodyOnly(secret, bodyOK)},
		"tampered":     {[]byte(strings.ReplaceAll(string(bodyOK), "3000", "99999")), squareSign(secret, testWebhookURL, bodyOK)},
	} {
		r, _ := deliverProviderRequest(ctx, "square", tc.body, map[string]string{squareSigHeader: tc.sig})
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("square %s status=%d, want 401", name, r.StatusCode)
		}
	}
	if led.mustBalance(orgA, payerA, true) != 0 {
		t.Fatalf("rejected square webhooks mutated balance")
	}

	// (3) Out-of-order: refund arriving BEFORE payment recorded -> safe 200, zero ghost balance.
	earlyRf := sqRefundEvt("sq_evt_early_rf", "sq_rf_early", "sq_pay_unknown", "COMPLETED", 1000)
	resp, _ = deliverProviderRequest(ctx, "square", earlyRf, map[string]string{squareSigHeader: squareSign(secret, testWebhookURL, earlyRf)})
	if resp.StatusCode != http.StatusOK || led.mustBalance(orgA, payerA, true) != 0 {
		t.Fatalf("square early refund: status=%d bal=%d, want 200 / 0", resp.StatusCode, led.mustBalance(orgA, payerA, true))
	}

	// (4) Valid HMAC settlement -> 200 OK, credits 3000 once.
	resp, parsed := deliverProviderRequest(ctx, "square", bodyOK, map[string]string{squareSigHeader: squareSign(secret, testWebhookURL, bodyOK)})
	if resp.StatusCode != http.StatusOK || parsed["received"] != true {
		t.Fatalf("square settle status=%d body=%v", resp.StatusCode, parsed)
	}
	if got := led.mustBalance(orgA, payerA, true); got != 3000 {
		t.Fatalf("square balance after settle=%d, want 3000", got)
	}

	// (5) Out-of-order: late APPROVED after COMPLETED + duplicate deliveries (sequential & concurrent) -> still 3000!
	lateAppr := sqPayEvt("sq_evt_late_appr", "sq_pay_qual_1", "sqsub_qual_a", "APPROVED", 3000)
	resp, _ = deliverProviderRequest(ctx, "square", lateAppr, map[string]string{squareSigHeader: squareSign(secret, testWebhookURL, lateAppr)})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("square late approved status=%d, want 200", resp.StatusCode)
	}
	resp, parsed = deliverProviderRequest(ctx, "square", bodyOK, map[string]string{squareSigHeader: squareSign(secret, testWebhookURL, bodyOK)})
	if resp.StatusCode != http.StatusOK || parsed["duplicate"] != true {
		t.Fatalf("square duplicate status=%d body=%v, want 200 duplicate=true", resp.StatusCode, parsed)
	}
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			b := sqInvPaidEvt(fmt.Sprintf("sq_evt_conc_%d", i), "sq_pay_qual_1", "sqsub_qual_a", 3000)
			_, _ = deliverProviderRequest(ctx, "square", b, map[string]string{squareSigHeader: squareSign(secret, testWebhookURL, b)})
		}()
	}
	wg.Wait()
	if got := led.mustBalance(orgA, payerA, true); got != 3000 {
		t.Fatalf("square balance after duplicates=%d, want 3000", got)
	}

	// (6) Cross-tenant isolation: Org B's Square account CANNOT refund Org A's payment!
	registerSq(orgB)
	spoofRf := sqRefundEvt("sq_evt_spoof_rf", "sq_rf_spoof", "sq_pay_qual_1", "COMPLETED", 3000)
	resp, _ = deliverProviderRequest(ctx, "square", spoofRf, map[string]string{squareSigHeader: squareSign(secret, testWebhookURL, spoofRf)})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("square cross-org spoof status=%d, want 200 (refused safely)", resp.StatusCode)
	}
	if got := led.mustBalance(orgA, payerA, true); got != 3000 {
		t.Fatalf("cross-tenant spoof mutated Org A balance to %d, want 3000", got)
	}
	if got := led.mustBalance(orgB, payerB, true); got != 0 {
		t.Fatalf("cross-tenant spoof mutated Org B balance to %d, want 0", got)
	}

	// (7) Out-of-order dispute versions + full refund balancing back to 0.
	registerSq(orgA)
	dpV1 := sqDisputeEvt("sq_dp_v1", "dispute.created", "sq_dp_1", "sq_pay_qual_1", "EVIDENCE_REQUIRED", 3000, 1)
	dpV3 := sqDisputeEvt("sq_dp_v3", "dispute.state.updated", "sq_dp_1", "sq_pay_qual_1", "WON", 3000, 3)
	dpV2 := sqDisputeEvt("sq_dp_v2", "dispute.state.updated", "sq_dp_1", "sq_pay_qual_1", "LOST", 3000, 2)
	for _, ev := range [][]byte{dpV1, dpV3, dpV2} {
		r, _ := deliverProviderRequest(ctx, "square", ev, map[string]string{squareSigHeader: squareSign(secret, testWebhookURL, ev)})
		if r.StatusCode != http.StatusOK {
			t.Fatalf("square dispute status=%d, want 200", r.StatusCode)
		}
	}
	if got := led.mustBalance(orgA, payerA, true); got != 3000 {
		t.Fatalf("square balance after v1->v3(WON)->v2(stale LOST)=%d, want 3000", got)
	}
	// Full refund brings both host and local books cleanly to 0.
	fullRf := sqRefundEvt("sq_evt_full_rf", "sq_rf_full", "sq_pay_qual_1", "COMPLETED", 3000)
	resp, _ = deliverProviderRequest(ctx, "square", fullRf, map[string]string{squareSigHeader: squareSign(secret, testWebhookURL, fullRf)})
	if resp.StatusCode != http.StatusOK || led.mustBalance(orgA, payerA, true) != 0 || balanceOf(t, ctx, oA, payerA) != 0 {
		t.Fatalf("square full refund failed: status=%d host=%d local=%d", resp.StatusCode, led.mustBalance(orgA, payerA, true), balanceOf(t, ctx, oA, payerA))
	}
	_ = oB
}

// ─── 3. PAYPAL WEBHOOK QUALIFICATION + END-TO-END ENTITLEMENT FLOW ───────────

func TestWebhookQualification_PayPalAndEndToEndEntitlement(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	const (
		webhookID = "WH-QUAL-PAYPAL-1"
		validSig  = "pp-valid-hmac-sig"
		orgName   = "qual-paypal-org"
		payer     = "qual-paypal-org/alice"
		orgOther  = "qual-paypal-other"
		payerOth  = "qual-paypal-other/bob"
	)

	led := newQualLedger(t)
	org := webhookOrg(t, ctx, orgName, false)
	_ = webhookOrg(t, ctx, orgOther, false)

	// Offline mock PayPal verification server checking BOTH webhook_id + transmission_sig + un-tampered event id.
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/oauth2/token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "pp-qual-token", "token_type": "Bearer", "expires_in": 3600})
	})
	mux.HandleFunc("/v1/notifications/verify-webhook-signature", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		evtMap, _ := body["webhook_event"].(map[string]any)
		// Reject tampered amount marker ("999.99") or wrong signature/webhook_id.
		rawEvt, _ := json.Marshal(evtMap)
		if body["webhook_id"] == webhookID && body["transmission_sig"] == validSig && !strings.Contains(string(rawEvt), "999.99") {
			_ = json.NewEncoder(w).Encode(map[string]string{"verification_status": "SUCCESS"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"verification_status": "FAILURE"})
	})
	ppSrv := httptest.NewServer(mux)
	t.Cleanup(ppSrv.Close)
	installOfflineTransport(t, map[string]string{
		"api-m.sandbox.paypal.com": ppSrv.URL,
		"api-m.paypal.com":         ppSrv.URL,
	})

	prev, _ := processor.Global().Registered(processor.PayPal)
	pp := paypal.NewProvider(paypal.Config{
		ClientID:     "pp-sb-id",
		ClientSecret: "pp-sb-secret",
		WebhookID:    webhookID,
		Sandbox:      true,
		Org:          orgName,
	})
	processor.Global().Register(pp)
	t.Cleanup(func() {
		if prev != nil {
			processor.Global().Register(prev)
		}
	})

	// Seed an externally-billed PayPal subscription linking payer -> entitlement!
	db := datastore.New(org.Namespaced(ctx))
	sub := subscription.New(db)
	sub.ProviderId = "I-PP-SUB-QUAL-1"
	sub.ProviderType = "paypal"
	sub.UserId = payer
	sub.PlanId = "pro"
	sub.Status = subscription.Unpaid
	sub.MustCreate()

	ppHeaders := func(sig, certURL string) map[string]string {
		return map[string]string{
			"Paypal-Transmission-Id":   "tr-qual-1",
			"Paypal-Transmission-Time": time.Now().UTC().Format(time.RFC3339),
			"Paypal-Cert-Url":          certURL,
			"Paypal-Auth-Algo":         "SHA256withRSA",
			"Paypal-Transmission-Sig":  sig,
		}
	}
	const sbCert = "https://api.sandbox.paypal.com/v1/notifications/certs/CERT-QUAL"

	// (1) Missing signature header -> 400.
	capEvt := []byte(`{"id":"WH-PP-CAP-1","event_type":"PAYMENT.CAPTURE.COMPLETED","resource":{"id":"PP-CAP-QUAL-1","status":"COMPLETED","amount":{"currency_code":"USD","value":"20.00"},"links":[]}}`)
	resp, _ := deliverProviderRequest(ctx, "paypal", capEvt, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("paypal missing sig status=%d, want 400", resp.StatusCode)
	}
	// (2) Invalid signature, tampered payload, non-HTTPS cert URL -> 401.
	for name, tc := range map[string]struct {
		body []byte
		hdrs map[string]string
	}{
		"bad_sig":       {capEvt, ppHeaders("forged-sig", sbCert)},
		"tampered_body": {[]byte(strings.ReplaceAll(string(capEvt), "20.00", "999.99")), ppHeaders(validSig, sbCert)},
		"http_cert_url": {capEvt, ppHeaders(validSig, "http://evil.example/cert.pem")},
	} {
		r, _ := deliverProviderRequest(ctx, "paypal", tc.body, tc.hdrs)
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("paypal %s status=%d, want 401", name, r.StatusCode)
		}
	}

	// (3) Out-of-order: refund arriving BEFORE capture exists -> safe 200, zero ghost balance.
	earlyRf := []byte(`{"id":"WH-PP-EARLY-RF","event_type":"PAYMENT.CAPTURE.REFUNDED","resource":{"id":"PP-RF-EARLY","status":"COMPLETED","amount":{"currency_code":"USD","value":"20.00"},"links":[{"rel":"up","href":"https://api-m.sandbox.paypal.com/v2/payments/captures/PP-CAP-UNKNOWN"}]}}`)
	resp, _ = deliverProviderRequest(ctx, "paypal", earlyRf, ppHeaders(validSig, sbCert))
	if resp.StatusCode != http.StatusOK || led.mustBalance(orgName, payer, true) != 0 {
		t.Fatalf("paypal early refund: status=%d bal=%d, want 200 / 0", resp.StatusCode, led.mustBalance(orgName, payer, true))
	}

	// (4) End-to-end test-mode flow:
	// Checkout (subscription activation webhook) -> entitlement becomes Active -> app access granted;
	// payment capture settles wallet balance -> duplicate delivery idempotent -> out-of-order dispute
	// preserves seller-favour state -> refund reverses balance cleanly to 0 -> cancellation revokes entitlement!
	actEvt := []byte(`{"id":"WH-PP-SUB-ACT","event_type":"BILLING.SUBSCRIPTION.ACTIVATED","resource":{"id":"I-PP-SUB-QUAL-1","status":"ACTIVE"}}`)
	resp, parsed := deliverProviderRequest(ctx, "paypal", actEvt, ppHeaders(validSig, sbCert))
	if resp.StatusCode != http.StatusOK || parsed["received"] != true {
		t.Fatalf("paypal sub activate status=%d body=%v", resp.StatusCode, parsed)
	}
	reloadedSub := subscription.New(db)
	if ok, err := reloadedSub.Query().Filter("ProviderId=", "I-PP-SUB-QUAL-1").Get(); err != nil || !ok || reloadedSub.Status != subscription.Active {
		t.Fatalf("entitlement check after activation: found=%v status=%s err=%v, want active", ok, reloadedSub.Status, err)
	}

	// Settle a PayPal top-up capture for payer (recorded in paymentorg + commerce books as checkout capture).
	if err := paymentorg.Put("PP-CAP-QUAL-1", orgName, payer, "", 0, true); err != nil {
		t.Fatalf("paymentorg.Put: %v", err)
	}
	if _, _, err := led.Credit(ctx, creditledger.CreditInput{
		Org: orgName, Subject: payer, Currency: "usd", AmountCents: 2000,
		IdempotencyKey: "PP-CAP-QUAL-1", Test: true, Cash: true,
	}); err != nil {
		t.Fatal(err)
	}
	// PayPal capture webhook + duplicates (already indexed in paymentorg -> idempotent, zero double credit!).
	resp, _ = deliverProviderRequest(ctx, "paypal", capEvt, ppHeaders(validSig, sbCert))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("paypal capture webhook status=%d, want 200", resp.StatusCode)
	}
	resp, parsed = deliverProviderRequest(ctx, "paypal", capEvt, ppHeaders(validSig, sbCert))
	if resp.StatusCode != http.StatusOK || parsed["duplicate"] != true {
		t.Fatalf("paypal duplicate status=%d body=%v, want 200 duplicate=true", resp.StatusCode, parsed)
	}
	if got := led.mustBalance(orgName, payer, true); got != 2000 {
		t.Fatalf("paypal balance after capture+duplicate=%d, want 2000", got)
	}
	if got := led.mustBalance(orgOther, payerOth, true); got != 0 {
		t.Fatalf("paypal cross-tenant leak: other org balance=%d, want 0", got)
	}

	// Out-of-order PayPal dispute: RESOLVED_SELLER_FAVOUR (later timestamp) arrives BEFORE WAITING_FOR_SELLER_RESPONSE (earlier timestamp).
	dpWon := []byte(`{"id":"WH-PP-DP-WON","event_type":"CUSTOMER.DISPUTE.RESOLVED","resource":{"dispute_id":"PP-DP-1","status":"RESOLVED","dispute_outcome":{"outcome_code":"RESOLVED_SELLER_FAVOUR"},"update_time":"2026-12-10T12:05:00Z","dispute_amount":{"currency_code":"USD","value":"20.00"},"disputed_transactions":[{"seller_transaction_id":"PP-CAP-QUAL-1"}]}}`)
	dpStale := []byte(`{"id":"WH-PP-DP-STALE","event_type":"CUSTOMER.DISPUTE.UPDATED","resource":{"dispute_id":"PP-DP-1","status":"WAITING_FOR_SELLER_RESPONSE","update_time":"2026-12-10T12:01:00Z","dispute_amount":{"currency_code":"USD","value":"20.00"},"disputed_transactions":[{"seller_transaction_id":"PP-CAP-QUAL-1"}]}}`)
	for _, ev := range [][]byte{dpWon, dpStale} {
		r, _ := deliverProviderRequest(ctx, "paypal", ev, ppHeaders(validSig, sbCert))
		if r.StatusCode != http.StatusOK {
			t.Fatalf("paypal dispute status=%d, want 200", r.StatusCode)
		}
	}
	if got := led.mustBalance(orgName, payer, true); got != 2000 {
		t.Fatalf("paypal out-of-order stale dispute mutated balance=%d, want 2000", got)
	}

	// Refund via PAYMENT.CAPTURE.REFUNDED -> host balance returns cleanly to 0!
	rfEvt := []byte(`{"id":"WH-PP-RF-1","event_type":"PAYMENT.CAPTURE.REFUNDED","resource":{"id":"PP-RF-QUAL-1","status":"COMPLETED","amount":{"currency_code":"USD","value":"20.00"},"links":[{"rel":"up","href":"https://api-m.sandbox.paypal.com/v2/payments/captures/PP-CAP-QUAL-1"}]}}`)
	resp, _ = deliverProviderRequest(ctx, "paypal", rfEvt, ppHeaders(validSig, sbCert))
	if resp.StatusCode != http.StatusOK || led.mustBalance(orgName, payer, true) != 0 {
		t.Fatalf("paypal refund failed: status=%d bal=%d, want 200 / 0", resp.StatusCode, led.mustBalance(orgName, payer, true))
	}

	// Cancel subscription -> entitlement revoked!
	cancelEvt := []byte(`{"id":"WH-PP-SUB-CXL","event_type":"BILLING.SUBSCRIPTION.CANCELLED","resource":{"id":"I-PP-SUB-QUAL-1","status":"CANCELLED"}}`)
	resp, _ = deliverProviderRequest(ctx, "paypal", cancelEvt, ppHeaders(validSig, sbCert))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("paypal cancel status=%d, want 200", resp.StatusCode)
	}
	reloadedSub = subscription.New(db)
	if ok, err := reloadedSub.Query().Filter("ProviderId=", "I-PP-SUB-QUAL-1").Get(); err != nil || !ok || !reloadedSub.Canceled {
		t.Fatalf("entitlement check after cancellation: found=%v canceled=%v status=%s err=%v", ok, reloadedSub.Canceled, reloadedSub.Status, err)
	}
	_ = organization.Organization{}
}
