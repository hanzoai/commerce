package store

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"hanzo.ai/money"

	"hanzo.ai/commerce/models/cart"
	orderm "hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/payment/processor"
)

// holdPay is a provider whose one intent was authorized in the browser and is
// captured or cancelled by the server.
type holdPay struct {
	*fakePay
	amount    int64
	cur       currency.Type
	status    string
	captured  int
	cancelled []string
	silent    bool // the capture happens and nothing more is answered
	unread    bool
}

func (p *holdPay) Charge(_ context.Context, req processor.PaymentRequest) (*processor.PaymentResult, error) {
	switch {
	case p.silent && p.status == "succeeded":
		return nil, errors.New("stripe does not answer")
	case int64(req.Amount) != p.amount:
		return &processor.PaymentResult{Status: p.status}, processor.ErrPaymentDeclined
	case p.status == "requires_capture":
		return nil, &processor.AwaitingCapture{ID: req.Token}
	case p.status == "succeeded":
		return &processor.PaymentResult{Success: true, TransactionID: req.Token}, nil
	}
	return nil, processor.ErrPaymentDeclined
}

func (p *holdPay) Capture(_ context.Context, id string, _ money.Amount) (*processor.PaymentResult, error) {
	p.status, p.captured = "succeeded", p.captured+1
	if p.silent {
		return nil, errors.New("stripe does not answer")
	}
	return &processor.PaymentResult{Success: true, TransactionID: id}, nil
}

func (p *holdPay) CancelIntent(_ context.Context, id string) error {
	p.cancelled = append(p.cancelled, id)
	if id == "pi_held" {
		p.status = "canceled"
	}
	return nil
}

// paidInBrowser is a cart whose card the browser has just authorized.
func paidInBrowser(t *testing.T) (*fx, *holdPay, string) {
	t.Helper()
	f := checkoutEnv(t, 2)
	id := f.shopper(1)
	hp := &holdPay{fakePay: f.pay, status: "requires_capture"}
	PaymentsFor = func(context.Context, *organization.Organization) (Payments, error) { return hp, nil }
	car, _, ok := findOrgCart(f.env.ctx, f.env.carbon, id)
	if !ok {
		t.Fatal("cart not found")
	}
	q, qerr := quoteCart(f.db, car)
	if qerr != nil {
		t.Fatal(qerr)
	}
	hp.amount, hp.cur = int64(q.total), q.cur
	writeStoredPaymentCollection(car, &storedPaymentCollection{ID: "pay_col_x", CartID: id, Sessions: []storedPaymentSession{{
		ID: "payses_x", ProviderID: paymentProviderStripe, Status: "pending", Data: map[string]any{"id": "pi_held"},
	}}})
	if err := car.Update(); err != nil {
		t.Fatal(err)
	}
	return f, hp, id
}

func (f *fx) edit(id string, change func(car *cart.Cart)) {
	f.t.Helper()
	car, _, ok := findOrgCart(f.env.ctx, f.env.carbon, id)
	if !ok {
		f.t.Fatal("cart not found")
	}
	change(car)
	if err := car.Update(); err != nil {
		f.t.Fatal(err)
	}
}

func noCharge(t *testing.T, hp *holdPay, w *httpResp) {
	t.Helper()
	if w.code < 400 || w.code >= 500 {
		t.Fatalf("want a refusal, got %d %s", w.code, w.body)
	}
	if hp.captured != 0 || hp.status != "canceled" {
		t.Fatalf("captured %d times, intent %s: want no charge and a cancelled intent", hp.captured, hp.status)
	}
}

const held = `{"payment_method_id":"pi_held"}`

func TestAuthorizedPaymentIsCapturedForAValidOrder(t *testing.T) {
	f, hp, id := paidInBrowser(t)
	if w := f.complete(id, held); w.code != 200 || hp.captured != 1 {
		t.Fatalf("complete: %d %s, captured %d", w.code, w.body, hp.captured)
	}
}

func TestDiscountCodeLeavesNoCharge(t *testing.T) {
	f, hp, id := paidInBrowser(t)
	f.edit(id, func(car *cart.Cart) { car.CouponCodes = []string{"WELCOME5"} })
	noCharge(t, hp, f.complete(id, held))
}

func TestChangedBasketLeavesNoCharge(t *testing.T) {
	f, hp, id := paidInBrowser(t)
	f.edit(id, func(car *cart.Cart) { car.Items[0].Quantity = 2 })
	noCharge(t, hp, f.complete(id, held))
}

func TestSellOutLeavesNoCharge(t *testing.T) {
	f, hp, id := paidInBrowser(t)
	v := variant.New(f.db)
	if err := v.GetById(f.vari.Id()); err != nil {
		t.Fatal(err)
	}
	v.Inventory, v.StockPolicy = 0, "finite"
	if err := v.Update(); err != nil {
		t.Fatal(err)
	}
	noCharge(t, hp, f.complete(id, held))
}

// The tab is closed after the card is authorized: the signed webhook makes the order.
func TestClosedTabIsFinishedByTheWebhook(t *testing.T) {
	f, hp, id := paidInBrowser(t)
	event := fmt.Sprintf(`{"id":"evt_1","type":"payment_intent.amount_capturable_updated","created":%d,"livemode":true,"data":{"object":{"id":"pi_held","amount":%d,"currency":"eur","status":"requires_capture","metadata":{"cart_id":"%s"}}}}`,
		time.Now().Unix(), hp.amount, id)
	if w := f.webhook(event, time.Now(), testHook); w.code != 200 {
		t.Fatalf("webhook: %d %s", w.code, w.body)
	}
	car, _, _ := findOrgCart(f.env.ctx, f.env.carbon, id)
	if hp.captured != 1 || car.Status != cart.Ordered || car.OrderId == "" {
		t.Fatalf("captured %d, cart %s order %q", hp.captured, car.Status, car.OrderId)
	}
	if o := f.order(car.OrderId); o.PaymentStatus != "paid" {
		t.Fatalf("order is %s", o.PaymentStatus)
	}
	// Delivered again: nothing more is taken.
	if w := f.webhook(event, time.Now(), testHook); w.code != 200 || hp.captured != 1 {
		t.Fatalf("replay: %d, captured %d", w.code, hp.captured)
	}
}

// Captured is what the intent was authorized for, once captured.
func (p *holdPay) Captured(context.Context, string) (currency.Cents, currency.Type, error) {
	if p.unread {
		return 0, "", errors.New("stripe does not answer")
	}
	if p.status != "succeeded" {
		return 0, "", nil
	}
	return currency.Cents(p.amount), p.cur, nil
}

func (p *holdPay) Authorization(_ context.Context, id string) (processor.AuthState, error) {
	switch {
	case p.unread:
		return processor.AuthPending, errors.New("stripe does not answer")
	case p.status == "succeeded":
		return processor.AuthCaptured, nil
	case p.status == "requires_capture":
		return processor.AuthHeld, nil
	}
	return processor.AuthOver, nil
}

// The capture goes through and its answer never arrives; then the hold expires.
func paidAndUnanswered(t *testing.T) (*fx, *holdPay, string, string) {
	t.Helper()
	f, hp, id := paidInBrowser(t)
	hp.silent = true
	if w := f.complete(id, held); w.code != http.StatusBadGateway || hp.status != "succeeded" {
		t.Fatalf("complete: %d %s, intent %s", w.code, w.body, hp.status)
	}
	hp.silent = false
	car, _, ok := findOrgCart(f.env.ctx, f.env.carbon, id)
	if !ok {
		t.Fatal("cart not found")
	}
	return f, hp, id, orderIDOf(car)
}

func (f *fx) sweep() {
	f.t.Helper()
	if _, err := ReleaseExpiredOrders(f.env.ctx, f.env.carbon, time.Now().Add(48*time.Hour)); err != nil {
		f.t.Fatal(err)
	}
}

func TestExpiryCompletesAnOrderThatWasPaid(t *testing.T) {
	f, _, _, order := paidAndUnanswered(t)
	f.sweep()
	if o := f.order(order); o.PaymentStatus != "paid" {
		t.Fatalf("paid and %s/%s", o.Status, o.PaymentStatus)
	}
}

func TestRetryCompletesAnOrderThatWasPaid(t *testing.T) {
	f, hp, id, order := paidAndUnanswered(t)
	// The hold has run out by the time the shopper tries again.
	if _, _, err := mutateOrder(f.db, order, func(o *orderm.Order) bool {
		orderMeta(o)[omExpires] = time.Now().Add(-time.Hour).Unix()
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if w := f.complete(id, held); w.code != http.StatusOK || hp.captured != 1 {
		t.Fatalf("retry: %d %s, captured %d", w.code, w.body, hp.captured)
	}
	if o := f.order(order); o.PaymentStatus != "paid" {
		t.Fatalf("paid and %s", o.PaymentStatus)
	}
}

func TestAnUnreadablePaymentIsNotReleased(t *testing.T) {
	f, hp, _, order := paidAndUnanswered(t)
	hp.unread = true
	f.sweep()
	if o := f.order(order); o.Status != "on-hold" || stateOf(o) != stPending {
		t.Fatalf("released: %s/%s", o.Status, stateOf(o))
	}
	hp.unread = false
	f.sweep()
	if o := f.order(order); o.PaymentStatus != "paid" {
		t.Fatalf("readable again and still %s", o.PaymentStatus)
	}
}

// A test-mode order is flagged and takes no stock.
func TestATestOrderTakesNoStock(t *testing.T) {
	f, _, id := paidInBrowser(t)
	f.env.carbon.NativeCheckout = "test"
	if err := f.env.carbon.Update(); err != nil {
		t.Fatal(err)
	}
	before := f.inventory()
	if w := f.complete(id, held); w.code != http.StatusOK {
		t.Fatalf("complete: %d %s", w.code, w.body)
	}
	car, _, _ := findOrgCart(f.env.ctx, f.env.carbon, id)
	if o := f.order(car.OrderId); !o.Test || f.inventory() != before {
		t.Fatalf("test=%v inventory %d -> %d", o.Test, before, f.inventory())
	}
}

// A second authorization for a cart already paid is given back.
func TestAStrayHoldIsCancelled(t *testing.T) {
	f, hp, id := paidInBrowser(t)
	if w := f.complete(id, held); w.code != http.StatusOK {
		t.Fatalf("complete: %d %s", w.code, w.body)
	}
	event := fmt.Sprintf(`{"id":"evt_stray","type":"payment_intent.amount_capturable_updated","created":%d,"livemode":true,"data":{"object":{"id":"pi_other","amount":%d,"currency":"eur","status":"requires_capture","metadata":{"cart_id":"%s"}}}}`,
		time.Now().Unix(), hp.amount, id)
	if w := f.webhook(event, time.Now(), testHook); w.code != http.StatusOK {
		t.Fatalf("webhook: %d %s", w.code, w.body)
	}
	if len(hp.cancelled) != 1 || hp.cancelled[0] != "pi_other" {
		t.Fatalf("cancelled %v", hp.cancelled)
	}
}

// The provider's captured amount is what a confirmation is checked against: an
// order that says it costs twice what was taken stays unpaid.
func TestConfirmationChecksTheCapturedAmount(t *testing.T) {
	f, hp, _, orderID := paidAndUnanswered(t)
	o, _, err := mutateOrder(f.db, orderID, func(o *orderm.Order) bool { o.Total *= 2; return true })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := confirmOrder(f.env.ctx, f.env.carbon, hp, f.db, o.Id(), "pi_held", time.Now()); err == nil {
		t.Fatal("confirmed an order for twice what was captured")
	}
	if got := f.order(orderID); got.PaymentStatus == payment.Paid {
		t.Fatalf("order is %s", got.PaymentStatus)
	}
}

// An order whose capture does not match is set aside: the sweep records it on the
// order, where the store's staff read it, and goes on with the others.
func TestAMismatchedCaptureDoesNotStopTheSweep(t *testing.T) {
	f, hp, id := paidInBrowser(t)
	// Older than the other, so the sweep meets it second.
	abandoned := orderm.New(f.db)
	abandoned.Status, abandoned.Currency = orderm.OnHold, currency.EUR
	abandoned.Metadata = map[string]any{omState: stPending, omExpires: float64(time.Now().Unix())}
	if err := abandoned.SetKey(f.db.NewKey("order", "ord_abandoned", 0, nil)); err != nil {
		t.Fatal(err)
	}
	if err := abandoned.Create(); err != nil {
		t.Fatal(err)
	}
	hp.silent = true
	f.complete(id, held)
	hp.silent = false
	car, _, ok := findOrgCart(f.env.ctx, f.env.carbon, id)
	if !ok {
		t.Fatal("cart not found")
	}
	bad := orderIDOf(car)
	if _, _, err := mutateOrder(f.db, bad, func(o *orderm.Order) bool { o.Total *= 2; return true }); err != nil {
		t.Fatal(err)
	}

	if _, err := ReleaseExpiredOrders(f.env.ctx, f.env.carbon, time.Now().Add(48*time.Hour)); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if st := stateOf(f.order(abandoned.Id())); st != stReleased {
		t.Errorf("the abandoned order is %q, want released", st)
	}
	o := f.order(bad)
	in, _ := o.Metadata[omIncident].(map[string]any)
	if o.PaymentStatus == payment.Paid || stateOf(o) != stPending || fmt.Sprint(in["captured"]) != fmt.Sprint(hp.amount) || fmt.Sprint(in["expected"]) != fmt.Sprint(2*hp.amount) || in["at"] == nil {
		t.Errorf("order %s %s, incident %v", stateOf(o), o.PaymentStatus, in)
	}
}

// A refund asks for what was captured, whatever the order says it costs.
func TestARefundAsksForWhatWasCaptured(t *testing.T) {
	f, hp, _, orderID := paidAndUnanswered(t)
	o := f.order(orderID)
	o.Total *= 2
	if err := refundOrder(f.env.ctx, hp, f.db, o, "pi_held"); err != nil {
		t.Fatal(err)
	}
	if len(hp.gaveBack) != 1 || hp.gaveBack[0] != hp.amount {
		t.Errorf("refunds asked for %v, captured %d", hp.gaveBack, hp.amount)
	}
}

// A paid basket takes no second payment: one still held on the card is given
// back and the buyer's first order answers.
func TestASecondPaymentOfAPaidBasketIsGivenBack(t *testing.T) {
	f, hp, id := paidInBrowser(t)
	if w := f.complete(id, held); w.code != 200 {
		t.Fatalf("complete: %d %s", w.code, w.body)
	}
	car, db, ok := findOrgCart(f.env.ctx, f.env.carbon, id)
	if !ok {
		t.Fatal("cart not found")
	}
	o, err := finishHeld(f.env.ctx, f.env.carbon, hp, db, car, "pi_second", nil, time.Now())
	if err != nil || o == nil {
		t.Fatalf("finish: %v", err)
	}
	if len(hp.cancelled) != 1 || hp.cancelled[0] != "pi_second" || hp.captured != 1 {
		t.Fatalf("cancelled %v, captured %d", hp.cancelled, hp.captured)
	}
}
