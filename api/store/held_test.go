package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"hanzo.ai/money"

	"hanzo.ai/commerce/models/cart"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/payment/processor"
)

// holdPay is a provider whose one intent was authorized in the browser and is
// captured or cancelled by the server.
type holdPay struct {
	*fakePay
	amount   int64
	status   string
	captured int
}

func (p *holdPay) Charge(_ context.Context, req processor.PaymentRequest) (*processor.PaymentResult, error) {
	switch {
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
	return &processor.PaymentResult{Success: true, TransactionID: id}, nil
}

func (p *holdPay) CancelIntent(_ context.Context, id string) error {
	p.status = "canceled"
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
	hp.amount = int64(q.total)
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
	event := fmt.Sprintf(`{"id":"evt_1","type":"payment_intent.amount_capturable_updated","created":%d,"livemode":false,"data":{"object":{"id":"pi_held","amount":%d,"currency":"eur","status":"requires_capture","metadata":{"cart_id":"%s"}}}}`,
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
