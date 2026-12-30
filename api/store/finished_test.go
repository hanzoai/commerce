package store

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"hanzo.ai/commerce/models/cart"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/payment/processor"
	stripeprovider "hanzo.ai/commerce/payment/providers/stripe"
	"hanzo.ai/commerce/util/permission"
)

// A paid basket is finished, even where the record of that was lost.
func TestAPaidBasketIsNeverReopenedOrPaidAgain(t *testing.T) {
	f, hp, id, order := paidAndUnanswered(t)
	f.sweep()
	f.edit(id, func(car *cart.Cart) { car.Status, car.OrderId = cart.Active, "" })

	w := doJSONReq(f.cl, http.MethodPost, "/store/carts/"+id+"/line-items", "carbon.hanzo.app",
		`{"variant_id":"`+f.vari.Id()+`","quantity":1}`, f.hdr())
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), order) {
		t.Fatalf("change: %d %s", w.Code, w.Body.String())
	}
	hp.status = "requires_capture" // a second card authorization
	r := f.complete(id, `{"payment_method_id":"pi_second"}`)
	if r.code != http.StatusOK || !strings.Contains(r.body, order) || hp.captured != 1 {
		t.Fatalf("complete: %d %s, captured %d", r.code, r.body, hp.captured)
	}
	car, _, _ := findOrgCart(f.env.ctx, f.env.carbon, id)
	if car.Status != cart.Ordered || car.OrderId != order {
		t.Fatalf("basket %s %q", car.Status, car.OrderId)
	}
}

// One item, two, one again: the cancelled intent does not come back.
func TestACancelledIntentIsNeverReused(t *testing.T) {
	f := checkoutEnv(t, 5)
	f.env.carbon.Stripe.Live.AccessToken, f.env.carbon.Stripe.Live.PublishableKey = "sk_live_fake_1", "pk_live_fake_1"
	if err := f.env.carbon.Update(); err != nil {
		t.Fatal(err)
	}
	// As Stripe does: one key, one intent.
	byKey := map[string]string{}
	t.Cleanup(setStripeCreateHook(func(_ context.Context, _ *organization.Organization, _ stripeprovider.Credentials, in processor.LocalIntent) (*processor.LocalIntentOut, error) {
		if byKey[in.Key] == "" {
			byKey[in.Key] = fmt.Sprintf("pi_%d", len(byKey)+1)
		}
		return &processor.LocalIntentOut{ID: byKey[in.Key], ClientSecret: byKey[in.Key] + "_secret"}, nil
	}))
	w := doJSONReq(f.cl, http.MethodPost, "/store/carts", "carbon.hanzo.app",
		`{"email":"buyer@example.ie","shipping_address":{"first_name":"Ann","last_name":"Shopper","address_1":"1 Quay St","city":"Cork","country_code":"ie"}}`, f.hdr())
	expectStatus(t, "create", "POST carts", w, http.StatusOK)
	_, rest, _ := strings.Cut(w.Body.String(), `"id":"cart_`)
	suffix, _, _ := strings.Cut(rest, `"`)
	id, mine := "cart_"+suffix, f.hdr("X-Cart-Token", w.Header().Get("X-Cart-Token"))
	post := func(path, body string) string {
		w := doJSONReq(f.cl, http.MethodPost, path, "carbon.hanzo.app", body, mine)
		expectStatus(t, "buyer", path, w, http.StatusOK)
		return w.Body.String()
	}
	post("/store/carts/"+id+"/line-items", `{"variant_id":"`+f.vari.Id()+`","quantity":1}`)
	post("/store/carts/"+id+"/shipping-methods", `{"option_id":"`+f.env.freeShip.Id()+`"}`)
	col := post("/store/payment-collections", `{"cart_id":"`+id+`"}`)
	_, after, _ := strings.Cut(col, `"id":"`)
	payCol, _, _ := strings.Cut(after, `"`)
	session := func() string {
		post("/store/payment-collections/"+payCol+"/payment-sessions", `{"provider_id":"pp_stripe_stripe"}`)
		car, _, _ := findOrgCart(f.env.ctx, f.env.carbon, id)
		return activeStripeIntentID(car)
	}
	quantity := func(n int) {
		car, _, _ := findOrgCart(f.env.ctx, f.env.carbon, id)
		car.Items[0].Quantity = n
		if err := car.Update(); err != nil {
			t.Fatal(err)
		}
	}
	first := session()
	if again := session(); again != first {
		t.Fatalf("the same basket made a second intent: %s %s", first, again)
	}
	quantity(2)
	second := session()
	quantity(1)
	third := session()
	if slices.Contains(f.pay.cancels, third) || third == first || second == first {
		t.Fatalf("intents %s %s %s, cancelled %v", first, second, third, f.pay.cancels)
	}
}

// pendingCheck is a card whose bank check nobody finishes.
type pendingCheck struct {
	*fakePay
	over bool
}

func (p *pendingCheck) Authorization(context.Context, string) (processor.AuthState, error) {
	return processor.AuthPending, nil
}

func (p *pendingCheck) CancelIntent(ctx context.Context, id string) error {
	p.over = true
	return p.fakePay.CancelIntent(ctx, id)
}

func TestAnAbandonedBankCheckExpires(t *testing.T) {
	f := checkoutEnv(t, 1)
	p := &pendingCheck{fakePay: f.pay}
	PaymentsFor = func(context.Context, *organization.Organization) (Payments, error) { return p, nil }
	f.pay.decide = func(processor.PaymentRequest) (*processor.PaymentResult, error) {
		return nil, &processor.ActionRequired{ID: "pi_3ds", ClientSecret: "s"}
	}
	id := f.shopper(1)
	f.complete(id, `{"payment_method_id":"pm_x"}`)
	car, _, _ := findOrgCart(f.env.ctx, f.env.carbon, id)
	order := orderIDOf(car)
	if _, err := ReleaseExpiredOrders(f.env.ctx, f.env.carbon, time.Now().Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if st := stateOf(f.order(order)); st != stReleased || !p.over {
		t.Fatalf("state %s, cancelled %v", st, p.over)
	}
}

// A test order is not sent to suppliers and is not shipped.
func TestATestOrderCausesNoWork(t *testing.T) {
	f, _, id := paidInBrowser(t)
	f.env.carbon.NativeCheckout = "test"
	if err := f.env.carbon.Update(); err != nil {
		t.Fatal(err)
	}
	if w := f.complete(id, held); w.code != http.StatusOK {
		t.Fatalf("complete: %d %s", w.code, w.body)
	}
	if len(f.events) != 0 {
		t.Fatalf("supplier events for a test order: %d", len(f.events))
	}
	car, _, _ := findOrgCart(f.env.ctx, f.env.carbon, id)
	admin := f.env.carbon.AddToken("merchant", permission.Admin)
	_ = f.env.carbon.Update()
	w := doJSONReq(f.cl, http.MethodPost, "/store/orders/"+car.OrderId+"/tracking", "carbon.hanzo.app",
		`{"tracking_number":"T1"}`, map[string]string{"Authorization": "Bearer " + admin})
	if w.Code != http.StatusConflict {
		t.Fatalf("tracking: %d %s", w.Code, w.Body.String())
	}
}
