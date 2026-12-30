// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"hanzo.ai/money"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/cart"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/payment/providers/stripe"
	"hanzo.ai/commerce/secrets"
	"hanzo.ai/commerce/util/test/zipclient"
)

const testHook = "whsec_unit_test_secret"

// fakePay is a Stripe that dedupes by idempotency key as the real one does. Its
// webhook verification is the real provider's.
type fakePay struct {
	*stripe.Provider
	mu       sync.Mutex
	byKey    map[string]*processor.PaymentResult
	moved    int // distinct payments that took money
	attempts int
	decide   func(req processor.PaymentRequest) (*processor.PaymentResult, error)
	cancels  []string
	refunds  []string
	gaveBack []int64                              // the amount of each refund asked for
	refunded map[string]bool                      // distinct refunds the provider made: one per idempotency key
	took     map[string]*processor.PaymentRequest // what each payment moved
}

func newFakePay() *fakePay {
	return &fakePay{
		Provider: stripe.NewProvider(stripe.Config{SecretKey: "sk_test_x", WebhookSecret: testHook}),
		byKey:    map[string]*processor.PaymentResult{},
	}
}

func (f *fakePay) Charge(_ context.Context, req processor.PaymentRequest) (*processor.PaymentResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attempts++
	if r, ok := f.byKey[req.IdempotencyKey]; ok {
		return r, nil
	}
	if f.decide != nil {
		r, err := f.decide(req)
		if err != nil || r == nil {
			return r, err
		}
		f.byKey[req.IdempotencyKey] = r
		f.moved++
		f.record(r.TransactionID, req)
		return r, nil
	}
	r := &processor.PaymentResult{Success: true, TransactionID: "pi_" + req.IdempotencyKey, Status: "succeeded"}
	f.byKey[req.IdempotencyKey] = r
	f.moved++
	f.record(r.TransactionID, req)
	return r, nil
}

// ValidateWebhook is the real provider's. What Stripe reports of an intent is
// also what a read of it answers.
func (f *fakePay) ValidateWebhook(ctx context.Context, payload []byte, signature string) (*processor.WebhookEvent, error) {
	evt, err := f.Provider.ValidateWebhook(ctx, payload, signature)
	if err != nil || evt.Type != "payment.completed" {
		return evt, err
	}
	id, _ := evt.Data["id"].(string)
	amount, _ := evt.Data["amount"].(float64)
	cur, _ := evt.Data["currency"].(string)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.took[id] == nil {
		f.record(id, processor.PaymentRequest{Amount: currency.Cents(amount), Currency: currency.Type(cur)})
	}
	return evt, nil
}

// record notes what a payment moved; the caller holds f.mu.
func (f *fakePay) record(id string, req processor.PaymentRequest) {
	if f.took == nil {
		f.took = map[string]*processor.PaymentRequest{}
	}
	f.took[id] = &req
}

func (f *fakePay) Captured(_ context.Context, id string) (currency.Cents, currency.Type, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r := f.took[id]; r != nil {
		return r.Amount, r.Currency, nil
	}
	return 0, "", nil
}

func (f *fakePay) CancelIntent(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancels = append(f.cancels, id)
	return nil
}

func (f *fakePay) Capture(_ context.Context, id string, _ money.Amount) (*processor.PaymentResult, error) {
	return &processor.PaymentResult{Success: true, TransactionID: id, Status: "succeeded"}, nil
}

func (f *fakePay) Authorization(_ context.Context, id string) (processor.AuthState, error) {
	return processor.AuthOver, nil
}

func (f *fakePay) Refund(_ context.Context, req processor.RefundRequest) (*processor.RefundResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refunds = append(f.refunds, req.IdempotencyKey)
	f.gaveBack = append(f.gaveBack, req.Amount.Minor().Int64())
	if f.refunded == nil {
		f.refunded = map[string]bool{}
	}
	f.refunded[req.IdempotencyKey] = true
	return &processor.RefundResult{Success: true, RefundID: "re_1"}, nil
}

type fx struct {
	t      *testing.T
	env    *cartTestEnv
	cl     *zipclient.Client
	pay    *fakePay
	mu     sync.Mutex
	events []map[string]any
	mails  []string
	failFx int // emit fails this many times first
	db     *datastore.Datastore
	vari   *variant.Variant
	prod   *product.Product
}

// checkoutEnv is the cart fixtures with native checkout on and live, a fake
// payment provider, recorded outbound effects and a variant with `stock` units.
func checkoutEnv(t *testing.T, stock int) *fx {
	t.Helper()
	env := setupCartTestEnv(t)
	return checkoutOn(t, env, newCartClient(env.ctx, false), stock)
}

// checkoutOn is checkoutEnv behind the client given.
func checkoutOn(t *testing.T, env *cartTestEnv, cl *zipclient.Client, stock int) *fx {
	t.Helper()
	f := &fx{t: t, env: env, cl: cl, pay: newFakePay()}
	env.carbon.NativeCheckout = "live"
	if err := env.carbon.Update(); err != nil {
		t.Fatal(err)
	}
	f.db = datastore.NewNamespaced(env.carbon.Namespaced(env.ctx))

	prevPay, prevEmit, prevMail, prevOK := PaymentsFor, EmitOrderEvent, SendOrderMail, Approvals
	t.Cleanup(func() {
		PaymentsFor, EmitOrderEvent, SendOrderMail, Approvals = prevPay, prevEmit, prevMail, prevOK
	})
	// Most tests are about payment and stock: a human has approved every message.
	// The gate's own tests withhold it.
	Approvals = fnApprover(func(context.Context, *organization.Organization, string, string, string) (bool, error) {
		return true, nil
	})
	PaymentsFor = func(context.Context, *organization.Organization) (Payments, error) { return f.pay, nil }
	EmitOrderEvent = func(_ context.Context, org, ev string, data map[string]any) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.failFx > 0 {
			f.failFx--
			return errors.New("flow unreachable")
		}
		f.events = append(f.events, data)
		return nil
	}
	SendOrderMail = func(_ context.Context, to, subject, body string) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.mails = append(f.mails, to+"|"+subject)
		return nil
	}

	f.prod = product.New(f.db)
	f.prod.Name, f.prod.Slug, f.prod.SKU = "M4 Carbon Roof", "m4-carbon-roof", "CD-M4-ROOF"
	f.prod.Currency, f.prod.Price, f.prod.Available = currency.EUR, 120000, true
	if err := f.prod.Create(); err != nil {
		t.Fatal(err)
	}
	f.vari = variant.New(f.db)
	f.vari.ProductId, f.vari.Name, f.vari.SKU = f.prod.Id(), "Gloss", "CD-M4-ROOF-G"
	f.vari.Currency, f.vari.Price, f.vari.Inventory = currency.EUR, 120000, stock
	if err := f.vari.Create(); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fx) hdr(extra ...string) map[string]string {
	h := map[string]string{"x-publishable-api-key": f.env.activePubTok}
	for i := 0; i+1 < len(extra); i += 2 {
		h[extra[i]] = extra[i+1]
	}
	return h
}

// shopper makes a ready cart: one line of qty, email, address and the free shipping method.
func (f *fx) shopper(qty int) string {
	f.t.Helper()
	w := doJSONReq(f.cl, http.MethodPost, "/store/carts", "carbon.hanzo.app",
		`{"email":"buyer@example.ie","shipping_address":{"first_name":"Ann","last_name":"Shopper","address_1":"1 Quay St","city":"Cork","country_code":"ie","postal_code":"T12"}}`, f.hdr())
	expectStatus(f.t, "create", "POST carts", w, http.StatusOK)
	var r struct {
		Cart StoreCartDTO `json:"cart"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &r)
	id := r.Cart.ID
	w = doJSONReq(f.cl, http.MethodPost, "/store/carts/"+id+"/line-items", "carbon.hanzo.app",
		fmt.Sprintf(`{"variant_id":"%s","quantity":%d}`, f.vari.Id(), qty), f.hdr())
	expectStatus(f.t, "add", "line-items", w, http.StatusOK)
	w = doJSONReq(f.cl, http.MethodPost, "/store/carts/"+id+"/shipping-methods", "carbon.hanzo.app",
		`{"option_id":"`+f.env.freeShip.Id()+`"}`, f.hdr())
	expectStatus(f.t, "ship", "shipping-methods", w, http.StatusOK)
	return id
}

func (f *fx) complete(cart string, body string) *httpResp {
	w := doJSONReq(f.cl, http.MethodPost, "/store/carts/"+cart+"/complete", "carbon.hanzo.app", body, f.hdr())
	return &httpResp{w.Code, w.Body.String()}
}

type httpResp struct {
	code int
	body string
}

func (r *httpResp) errType() string {
	var e struct {
		Error struct {
			Type string `json:"type"`
		} `json:"error"`
	}
	_ = json.Unmarshal([]byte(r.body), &e)
	return e.Error.Type
}

func (r *httpResp) orderID() string {
	var o struct {
		Order struct {
			ID string `json:"id"`
		} `json:"order"`
	}
	_ = json.Unmarshal([]byte(r.body), &o)
	return o.Order.ID
}

func (f *fx) inventory() int {
	v := variant.New(f.db)
	if err := v.GetById(f.vari.Id()); err != nil {
		f.t.Fatal(err)
	}
	return v.Inventory
}

func (f *fx) holds() int {
	v := variant.New(f.db)
	_ = v.GetById(f.vari.Id())
	return strings.Count(v.StockLedger, `"q"`)
}

func (f *fx) order(id string) *order.Order {
	o, ok := loadOrder(f.db, id)
	if !ok {
		f.t.Fatalf("order %s missing", id)
	}
	return o
}

func (f *fx) webhook(event string, ts time.Time, secret string) *httpResp {
	sig := strconv.FormatInt(ts.Unix(), 10)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(sig + "." + event))
	h := map[string]string{"Stripe-Signature": "t=" + sig + ",v1=" + hex.EncodeToString(m.Sum(nil))}
	w := doJSONReq(f.cl, http.MethodPost, "/store/webhooks/stripe", "carbon.hanzo.app", event, h)
	return &httpResp{w.Code, w.Body.String()}
}

func piEvent(id, typ, order string, cents int64) string {
	return fmt.Sprintf(`{"id":"%s","type":"%s","created":%d,"livemode":true,"data":{"object":{"id":"pi_ev_%s","amount":%d,"currency":"eur","metadata":{"order_id":"%s"}}}}`,
		id, typ, time.Now().Unix(), order, cents, order)
}

func TestCheckout_OffUnlessTheOrgSwitchesItOn(t *testing.T) {
	for _, mode := range []string{"", "yes", "true", "TEST"} {
		f := checkoutEnv(t, 5)
		f.env.carbon.NativeCheckout = mode
		_ = f.env.carbon.Update()
		cart := f.shopper(1)
		r := f.complete(cart, `{"payment_method_id":"pm_card_visa"}`)
		if r.code != 403 || r.errType() != "native_checkout_disabled" {
			t.Fatalf("mode %q: %d %s", mode, r.code, r.body)
		}
		if f.pay.attempts != 0 || f.inventory() != 5 || len(f.events) != 0 {
			t.Fatalf("mode %q: a disabled checkout moved something", mode)
		}
	}
}

func TestCheckout_PaysOnceStockEventAndMailOnce(t *testing.T) {
	f := checkoutEnv(t, 5)
	cart := f.shopper(2)
	r := f.complete(cart, `{"payment_method_id":"pm_card_visa","expected_total_cents":240000}`)
	if r.code != 200 || r.orderID() == "" {
		t.Fatalf("complete: %d %s", r.code, r.body)
	}
	id := r.orderID()
	o := f.order(id)
	if stateOf(o) != stConfirmed || o.Total != 240000 || o.Paid != o.Total || o.Balance != 0 {
		t.Fatalf("order: state=%s total=%d paid=%d balance=%d", stateOf(o), o.Total, o.Paid, o.Balance)
	}
	if f.inventory() != 3 || f.holds() != 0 {
		t.Fatalf("stock: inventory=%d holds=%d, want 3 and 0", f.inventory(), f.holds())
	}
	// Repeats change nothing: same order, one payment, one event, one mail, same stock.
	for i := 0; i < 3; i++ {
		again := f.complete(cart, `{"payment_method_id":"pm_card_visa"}`)
		if again.code != 200 || again.orderID() != id {
			t.Fatalf("repeat %d: %d %s", i, again.code, again.body)
		}
	}
	if f.pay.moved != 1 || len(f.events) != 1 || len(f.mails) != 1 || f.inventory() != 3 {
		t.Fatalf("moved=%d events=%d mails=%d inventory=%d", f.pay.moved, len(f.events), len(f.mails), f.inventory())
	}
	if f.events[0]["event_id"] != id || f.events[0]["total_cents"] != int64(240000) {
		t.Fatalf("flow event: %+v", f.events[0])
	}
	// The cart is closed and cannot be edited or paid for again.
	w := doJSONReq(f.cl, http.MethodPost, "/store/carts/"+cart+"/line-items", "carbon.hanzo.app",
		fmt.Sprintf(`{"variant_id":"%s","quantity":1}`, f.vari.Id()), f.hdr())
	expectStatus(t, "closed cart", "line-items", w, http.StatusConflict)
}

func TestCheckout_ServerPricesTheCartNotTheClient(t *testing.T) {
	f := checkoutEnv(t, 5)
	cart := f.shopper(1)
	// The price rises after the shopper filled the cart.
	v := variant.New(f.db)
	_ = v.GetById(f.vari.Id())
	v.Price = 130000
	if _, err := v.Swap(); err != nil {
		t.Fatal(err)
	}
	r := f.complete(cart, `{"payment_method_id":"pm_x","expected_total_cents":120000}`)
	if r.code != 409 || r.errType() != "price_changed" || f.pay.attempts != 0 {
		t.Fatalf("stale total accepted: %d %s", r.code, r.body)
	}
	r = f.complete(cart, `{"payment_method_id":"pm_x"}`)
	if r.code != 200 || f.order(r.orderID()).Total != 130000 {
		t.Fatalf("charged the cart's old price: %d %s", r.code, r.body)
	}
	// Missing pieces are refused before anything moves.
	empty := f.shopper(1)
	doJSONReq(f.cl, http.MethodPost, "/store/carts/"+empty, "carbon.hanzo.app", `{"email":"nope"}`, f.hdr())
	if r := f.complete(empty, `{"payment_method_id":"pm_x"}`); r.code != 400 || r.errType() != "email_required" {
		t.Fatalf("bad email: %d %s", r.code, r.body)
	}
	if r := f.complete(empty, `{}`); r.code != 400 || r.errType() != "payment_method_required" {
		t.Fatalf("no payment method: %d %s", r.code, r.body)
	}
}

func TestCheckout_ConcurrentShoppersNeverOversellTheLastUnits(t *testing.T) {
	f := checkoutEnv(t, 3)
	const shoppers = 10
	carts := make([]string, shoppers)
	for i := range carts {
		carts[i] = f.shopper(1)
	}
	got := make([]*httpResp, shoppers)
	var wg sync.WaitGroup
	for i := range carts {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			got[i] = f.complete(carts[i], `{"payment_method_id":"pm_card_visa"}`)
		}(i)
	}
	wg.Wait()
	won, sold := 0, 0
	for _, r := range got {
		switch {
		case r.code == 200:
			won++
		case r.code == 409 && r.errType() == "out_of_stock":
			sold++
		default:
			t.Fatalf("unexpected: %d %s", r.code, r.body)
		}
	}
	if won != 3 || sold != shoppers-3 || f.inventory() != 0 || f.holds() != 0 || f.pay.moved != 3 || len(f.events) != 3 {
		t.Fatalf("won=%d soldout=%d inventory=%d holds=%d charged=%d events=%d", won, sold, f.inventory(), f.holds(), f.pay.moved, len(f.events))
	}
	// Sold out is sold out: zero left is not "made to order".
	late := doJSONReq(f.cl, http.MethodPost, "/store/carts", "carbon.hanzo.app", `{}`, f.hdr())
	var lc struct {
		Cart StoreCartDTO `json:"cart"`
	}
	_ = json.Unmarshal(late.Body.Bytes(), &lc)
	w := doJSONReq(f.cl, http.MethodPost, "/store/carts/"+lc.Cart.ID+"/line-items", "carbon.hanzo.app",
		fmt.Sprintf(`{"variant_id":"%s","quantity":1}`, f.vari.Id()), f.hdr())
	expectStatus(t, "sold out", "line-items", w, http.StatusConflict)
}

func TestCheckout_ConcurrentCompletesOfOneCartMakeOneOrder(t *testing.T) {
	f := checkoutEnv(t, 5)
	cart := f.shopper(1)
	got := make([]*httpResp, 8)
	var wg sync.WaitGroup
	for i := range got {
		wg.Add(1)
		go func(i int) { defer wg.Done(); got[i] = f.complete(cart, `{"payment_method_id":"pm_card_visa"}`) }(i)
	}
	wg.Wait()
	ids := map[string]bool{}
	for _, r := range got {
		if r.code == 200 {
			ids[r.orderID()] = true
		} else if r.code != 409 && r.code != 500 && r.code != 503 {
			t.Fatalf("unexpected %d %s", r.code, r.body)
		}
	}
	// Whatever the interleaving, one more complete settles it.
	final := f.complete(cart, `{"payment_method_id":"pm_card_visa"}`)
	ids[final.orderID()] = true
	if len(ids) != 1 || f.pay.moved != 1 || f.inventory() != 4 || f.holds() != 0 || len(f.events) != 1 || len(f.mails) != 1 {
		t.Fatalf("orders=%v moved=%d inventory=%d holds=%d events=%d mails=%d", ids, f.pay.moved, f.inventory(), f.holds(), len(f.events), len(f.mails))
	}
}

func TestCheckout_DeclineReleasesStockAndAllowsANewAttempt(t *testing.T) {
	f := checkoutEnv(t, 2)
	cart := f.shopper(2)
	f.pay.decide = func(processor.PaymentRequest) (*processor.PaymentResult, error) {
		return nil, &processor.Answer{Err: processor.ErrPaymentDeclined}
	}
	r := f.complete(cart, `{"payment_method_id":"pm_card_chargeDeclined"}`)
	if r.code != 402 || r.errType() != "payment_declined" || f.inventory() != 2 || f.holds() != 0 || len(f.events) != 0 {
		t.Fatalf("decline: %d %s inventory=%d holds=%d", r.code, r.body, f.inventory(), f.holds())
	}
	f.pay.decide = nil
	r = f.complete(cart, `{"payment_method_id":"pm_card_visa"}`)
	if r.code != 200 || f.inventory() != 0 || f.pay.moved != 1 {
		t.Fatalf("second attempt: %d %s inventory=%d", r.code, r.body, f.inventory())
	}
}

func TestCheckout_ThreeDSecureWaitsForTheWebhook(t *testing.T) {
	f := checkoutEnv(t, 4)
	cart := f.shopper(1)
	f.pay.decide = func(processor.PaymentRequest) (*processor.PaymentResult, error) {
		return nil, &processor.ActionRequired{ID: "pi_3ds", ClientSecret: "pi_3ds_secret"}
	}
	r := f.complete(cart, `{"payment_method_id":"pm_card_threeDSecure2Required"}`)
	if r.code != 200 || !strings.Contains(r.body, "requires_action") || !strings.Contains(r.body, "pi_3ds_secret") {
		t.Fatalf("3ds: %d %s", r.code, r.body)
	}
	id := orderIDOf(mustCart(t, f, cart))
	if stateOf(f.order(id)) != stPending || f.holds() != 1 || f.inventory() != 3 {
		t.Fatalf("3ds order not pending with its hold: %s holds=%d inventory=%d", stateOf(f.order(id)), f.holds(), f.inventory())
	}
	// The shopper authenticates; Stripe reports the money.
	if w := f.webhook(piEvent("evt_3ds", "payment_intent.succeeded", id, 120000), time.Now(), testHook); w.code != 200 {
		t.Fatalf("webhook: %d %s", w.code, w.body)
	}
	if stateOf(f.order(id)) != stConfirmed || f.inventory() != 3 || f.holds() != 0 || len(f.events) != 1 || len(f.mails) != 1 {
		t.Fatalf("after webhook: state=%s inventory=%d holds=%d events=%d", stateOf(f.order(id)), f.inventory(), f.holds(), len(f.events))
	}
}

func mustCart(t *testing.T, f *fx, id string) *cart.Cart {
	car, _, ok := findOrgCart(f.env.ctx, f.env.carbon, id)
	if !ok {
		t.Fatal("cart not found")
	}
	return car
}

func TestWebhook_SignatureTimestampAndReplayAreChecked(t *testing.T) {
	f := checkoutEnv(t, 4)
	cart := f.shopper(1)
	f.pay.decide = func(processor.PaymentRequest) (*processor.PaymentResult, error) {
		return nil, errors.New("connection reset") // the outcome is unknown
	}
	if r := f.complete(cart, `{"payment_method_id":"pm_x"}`); r.code != 502 || r.errType() != "payment_unknown" {
		t.Fatalf("unknown outcome: %d %s", r.code, r.body)
	}
	id := orderIDOf(mustCart(t, f, cart))
	ev := piEvent("evt_a", "payment_intent.succeeded", id, 120000)

	if w := f.webhook(ev, time.Now(), "whsec_wrong"); w.code != 400 {
		t.Fatalf("bad signature accepted: %d", w.code)
	}
	if w := f.webhook(ev, time.Now().Add(-10*time.Minute), testHook); w.code != 400 {
		t.Fatalf("stale timestamp accepted: %d", w.code)
	}
	if w := doJSONReq(f.cl, http.MethodPost, "/store/webhooks/stripe", "carbon.hanzo.app", ev, nil); w.Code != 400 {
		t.Fatalf("unsigned accepted: %d", w.Code)
	}
	if w := doJSONReq(f.cl, http.MethodPost, "/store/webhooks/stripe", "evil.example.com", ev, nil); w.Code != 404 {
		t.Fatalf("unknown host accepted: %d", w.Code)
	}
	if stateOf(f.order(id)) != stPending || len(f.events) != 0 {
		t.Fatal("a refused webhook changed the order")
	}
	// A body altered after signing fails, even with a fresh timestamp.
	forged := strings.Replace(ev, "120000", "1", 1)
	sig := strconv.FormatInt(time.Now().Unix(), 10)
	m := hmac.New(sha256.New, []byte(testHook))
	m.Write([]byte(sig + "." + ev))
	h := map[string]string{"Stripe-Signature": "t=" + sig + ",v1=" + hex.EncodeToString(m.Sum(nil))}
	if w := doJSONReq(f.cl, http.MethodPost, "/store/webhooks/stripe", "carbon.hanzo.app", forged, h); w.Code != 400 {
		t.Fatalf("tampered body accepted: %d", w.Code)
	}

	// The real one confirms; its replay, and a second event for the same payment, change nothing.
	if w := f.webhook(ev, time.Now(), testHook); w.code != 200 {
		t.Fatalf("webhook: %d %s", w.code, w.body)
	}
	replay := f.webhook(ev, time.Now(), testHook)
	if replay.code != 200 || !strings.Contains(replay.body, "duplicate") {
		t.Fatalf("replay: %d %s", replay.code, replay.body)
	}
	other := f.webhook(piEvent("evt_b", "payment_intent.succeeded", id, 120000), time.Now(), testHook)
	if other.code != 200 {
		t.Fatalf("second event: %d %s", other.code, other.body)
	}
	if f.inventory() != 3 || f.holds() != 0 || len(f.events) != 1 || len(f.mails) != 1 {
		t.Fatalf("inventory=%d holds=%d events=%d mails=%d", f.inventory(), f.holds(), len(f.events), len(f.mails))
	}
	// An amount that is not the order's never confirms it.
	f2 := checkoutEnv(t, 4)
	c2 := f2.shopper(1)
	f2.pay.decide = f.pay.decide
	f2.complete(c2, `{"payment_method_id":"pm_x"}`)
	id2 := orderIDOf(mustCart(t, f2, c2))
	f2.webhook(piEvent("evt_c", "payment_intent.succeeded", id2, 100), time.Now(), testHook)
	if stateOf(f2.order(id2)) != stPending || len(f2.events) != 0 {
		t.Fatal("a payment of the wrong amount confirmed the order")
	}
}

func TestWebhook_OutOfOrderEvents(t *testing.T) {
	// failed arrives AFTER succeeded: the paid order stands.
	f := checkoutEnv(t, 4)
	cart := f.shopper(1)
	f.pay.decide = func(processor.PaymentRequest) (*processor.PaymentResult, error) { return nil, errors.New("timeout") }
	f.complete(cart, `{"payment_method_id":"pm_x"}`)
	id := orderIDOf(mustCart(t, f, cart))
	f.webhook(piEvent("evt_1", "payment_intent.succeeded", id, 120000), time.Now(), testHook)
	f.webhook(piEvent("evt_0", "payment_intent.payment_failed", id, 120000), time.Now(), testHook)
	if stateOf(f.order(id)) != stConfirmed || f.inventory() != 3 || len(f.events) != 1 {
		t.Fatalf("a late failure undid a paid order: %s inventory=%d", stateOf(f.order(id)), f.inventory())
	}

	// succeeded arrives AFTER failed: the order is paid again, the stock retaken once.
	g := checkoutEnv(t, 4)
	cartG := g.shopper(1)
	g.pay.decide = f.pay.decide
	g.complete(cartG, `{"payment_method_id":"pm_x"}`)
	idG := orderIDOf(mustCart(t, g, cartG))
	g.webhook(piEvent("evt_f", "payment_intent.payment_failed", idG, 120000), time.Now(), testHook)
	if stateOf(g.order(idG)) != stReleased || g.inventory() != 4 || g.holds() != 0 {
		t.Fatalf("failed event did not release: %s inventory=%d", stateOf(g.order(idG)), g.inventory())
	}
	g.webhook(piEvent("evt_s", "payment_intent.succeeded", idG, 120000), time.Now(), testHook)
	if stateOf(g.order(idG)) != stConfirmed || g.inventory() != 3 || g.holds() != 0 || len(g.events) != 1 {
		t.Fatalf("late success: %s inventory=%d holds=%d events=%d", stateOf(g.order(idG)), g.inventory(), g.holds(), len(g.events))
	}

	// succeeded arrives after failed AND the stock went to someone else: refunded.
	h := checkoutEnv(t, 1)
	cartH := h.shopper(1)
	h.pay.decide = f.pay.decide
	h.complete(cartH, `{"payment_method_id":"pm_x"}`)
	idH := orderIDOf(mustCart(t, h, cartH))
	h.webhook(piEvent("evt_f2", "payment_intent.payment_failed", idH, 120000), time.Now(), testHook)
	h.pay.decide = nil
	other := h.shopper(1)
	if r := h.complete(other, `{"payment_method_id":"pm_card_visa"}`); r.code != 200 {
		t.Fatalf("second shopper: %d %s", r.code, r.body)
	}
	h.webhook(piEvent("evt_s2", "payment_intent.succeeded", idH, 120000), time.Now(), testHook)
	if stateOf(h.order(idH)) != stRefunded || len(h.pay.refunds) != 1 || h.inventory() != 0 {
		t.Fatalf("late success with no stock: %s refunds=%v inventory=%d", stateOf(h.order(idH)), h.pay.refunds, h.inventory())
	}
}

func TestCheckout_CrashRetryFinishesWithoutDoubleEffects(t *testing.T) {
	f := checkoutEnv(t, 5)
	cart := f.shopper(2)
	f.failFx = 1 // Flow is unreachable once, after the payment and the stock
	r := f.complete(cart, `{"payment_method_id":"pm_card_visa"}`)
	if r.code != 500 {
		t.Fatalf("a failed effect must not look finished: %d %s", r.code, r.body)
	}
	id := orderIDOf(mustCart(t, f, cart))
	if stateOf(f.order(id)) != stConfirmed || f.inventory() != 3 || len(f.events) != 0 {
		t.Fatalf("mid-crash state: %s inventory=%d events=%d", stateOf(f.order(id)), f.inventory(), len(f.events))
	}
	// The retry (or the provider's webhook) finishes it; stock and money are not repeated.
	r = f.complete(cart, `{"payment_method_id":"pm_card_visa"}`)
	if r.code != 200 {
		t.Fatalf("retry: %d %s", r.code, r.body)
	}
	f.webhook(piEvent("evt_r", "payment_intent.succeeded", id, 240000), time.Now(), testHook)
	if f.pay.moved != 1 || f.inventory() != 3 || f.holds() != 0 || len(f.events) != 1 || len(f.mails) != 1 {
		t.Fatalf("moved=%d inventory=%d holds=%d events=%d mails=%d", f.pay.moved, f.inventory(), f.holds(), len(f.events), len(f.mails))
	}
}

func TestCheckout_AbandonedOrderExpiresAndReleases(t *testing.T) {
	f := checkoutEnv(t, 2)
	cart := f.shopper(2)
	f.pay.decide = func(processor.PaymentRequest) (*processor.PaymentResult, error) {
		return nil, &processor.ActionRequired{ID: "pi_abandoned", ClientSecret: "s"}
	}
	f.complete(cart, `{"payment_method_id":"pm_x"}`)
	id := orderIDOf(mustCart(t, f, cart))
	if f.inventory() != 0 || f.holds() != 1 {
		t.Fatalf("not held: inventory=%d holds=%d", f.inventory(), f.holds())
	}
	if n, err := ReleaseExpiredOrders(f.env.ctx, f.env.carbon, time.Now().Add(5*time.Minute)); err != nil || n != 0 {
		t.Fatalf("released early: %d %v", n, err)
	}
	for i := 0; i < 2; i++ { // twice: the sweep is repeatable
		if _, err := ReleaseExpiredOrders(f.env.ctx, f.env.carbon, time.Now().Add(holdTTL+time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if stateOf(f.order(id)) != stReleased || f.inventory() != 2 || f.holds() != 0 || len(f.pay.cancels) != 1 || f.pay.cancels[0] != "pi_abandoned" {
		t.Fatalf("expiry: %s inventory=%d holds=%d cancels=%v", stateOf(f.order(id)), f.inventory(), f.holds(), f.pay.cancels)
	}
}

func TestCheckout_OnlyTheCartOwnerCanComplete(t *testing.T) {
	f := checkoutEnv(t, 5)
	cart := f.shopper(1)
	w := doJSONReq(f.cl, http.MethodPost, "/store/carts/"+cart+"/complete", "carbon.hanzo.app",
		`{"payment_method_id":"pm_x"}`, f.hdr(cartTokenHeader, "not-the-owner"))
	if w.Code != 404 || f.pay.attempts != 0 || f.inventory() != 5 {
		t.Fatalf("a stranger completed the cart: %d %s", w.Code, w.Body.String())
	}
}

func TestCheckout_ShoppersCannotTouchTrackingOrWebhooksWithoutCredentials(t *testing.T) {
	f := checkoutEnv(t, 5)
	cart := f.shopper(1)
	r := f.complete(cart, `{"payment_method_id":"pm_card_visa"}`)
	id := r.orderID()
	for _, h := range []map[string]string{nil, f.hdr(), {"X-Org-Id": "carbon", "X-User-Id": "shopper-9"}} {
		w := doJSONReq(f.cl, http.MethodPost, "/store/orders/"+id+"/tracking", "carbon.hanzo.app", `{"tracking_number":"EZ1"}`, h)
		if w.Code != 401 && w.Code != 403 {
			t.Fatalf("shopper recorded tracking: %d %s", w.Code, w.Body.String())
		}
	}
	if len(f.mails) != 1 {
		t.Fatalf("mails=%v", f.mails)
	}
}

type kmsFake map[string]string

func (k kmsFake) GetSecret(_ context.Context, ref string) ([]byte, error) {
	if v, ok := k[ref]; ok {
		return []byte(v), nil
	}
	return nil, errors.New("no such secret")
}

// The default provider reads the org's own Stripe test credentials from the secret
// plane, acting as the org, and refuses keys of the other mode.
func TestPaymentsFor_ReadsTheOrgsKMSPaths(t *testing.T) {
	prev := secrets.Get()
	t.Cleanup(func() { secrets.Set(prev) })
	org := &organization.Organization{Name: "carbon", NativeCheckout: "test"}

	secrets.Set(kmsFake{})
	if _, err := PaymentsFor(context.Background(), org); !errors.Is(err, ErrPaymentsNotConfigured) {
		t.Fatalf("no secrets: %v", err)
	}

	secrets.Set(kmsFake{
		"orgs/carbon/stripe/STRIPE_TEST_ACCESS_TOKEN":    "sk_test_unit",
		"orgs/carbon/stripe/STRIPE_TEST_PUBLISHABLE_KEY": "pk_test_unit",
		"orgs/carbon/stripe/STRIPE_TEST_WEBHOOK_SECRET":  testHook,
	})
	p, err := PaymentsFor(context.Background(), org)
	if err != nil {
		t.Fatalf("test keys: %v", err)
	}
	ev := piEvent("evt_k", "payment_intent.succeeded", "ord_x", 1)
	sig := strconv.FormatInt(time.Now().Unix(), 10)
	m := hmac.New(sha256.New, []byte(testHook))
	m.Write([]byte(sig + "." + ev))
	if _, err := p.ValidateWebhook(context.Background(), []byte(ev), "t="+sig+",v1="+hex.EncodeToString(m.Sum(nil))); err != nil {
		t.Fatalf("the webhook secret was not read from KMS: %v", err)
	}

	// "live" never takes test keys, and "test" never takes live keys.
	live := &organization.Organization{Name: "carbon", NativeCheckout: "live"}
	if _, err := PaymentsFor(context.Background(), live); !errors.Is(err, ErrPaymentsNotConfigured) {
		t.Fatalf("live mode took test keys: %v", err)
	}
	secrets.Set(kmsFake{"orgs/carbon/stripe/STRIPE_TEST_ACCESS_TOKEN": "sk_live_unit"})
	if _, err := PaymentsFor(context.Background(), org); !errors.Is(err, ErrPaymentsNotConfigured) {
		t.Fatalf("test mode took a live key: %v", err)
	}
	// The platform's own Stripe keys are never a store's: an org with none of its own is
	// not configured, in either mode.
	for _, mode := range []string{"test", "live"} {
		restore := processor.SetAccounts(processor.Stripe, []processor.Account{
			{ID: "test", Secrets: map[string]string{"secretKey": "sk_test_platform"}},
			{ID: "live", Secrets: map[string]string{"secretKey": "sk_live_platform"}},
		})
		secrets.Set(kmsFake{})
		unowned := &organization.Organization{Name: "carbon", NativeCheckout: mode}
		_, err := PaymentsFor(context.Background(), unowned)
		sessKeys := resolveStripeKeysForSession(context.Background(), unowned)
		provs, provErr := StorefrontPaymentProviders(context.Background(), unowned)
		restore()
		if !errors.Is(err, ErrPaymentsNotConfigured) {
			t.Fatalf("%s mode charged the platform's account: %v", mode, err)
		}
		if sessKeys.SecretKey != "" {
			t.Fatalf("%s mode payment session fell back to platform Stripe key", mode)
		}
		if provErr != nil {
			t.Fatalf("%s mode StorefrontPaymentProviders error: %v", mode, provErr)
		}
		for _, p := range provs {
			if p.ID == paymentProviderStripe {
				t.Fatalf("%s mode advertised Stripe using platform keys: %+v", mode, provs)
			}
		}
	}
	// Another org's secrets are not read for this org.
	secrets.Set(kmsFake{"orgs/acme/stripe/STRIPE_TEST_ACCESS_TOKEN": "sk_test_acme"})
	if _, err := PaymentsFor(context.Background(), org); !errors.Is(err, ErrPaymentsNotConfigured) {
		t.Fatalf("read another org's key: %v", err)
	}
}
