package store

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/models/stockledger"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/util/permission"
)

// The scheduled release is what recovers abandoned checkouts: many workers at once
// release the order, free the stock and cancel the intent exactly once.
func TestSweepCheckouts_ManyWorkersReleaseOnce(t *testing.T) {
	f := checkoutEnv(t, 2)
	cart := f.shopper(2)
	f.pay.decide = func(processor.PaymentRequest) (*processor.PaymentResult, error) {
		return nil, &processor.ActionRequired{ID: "pi_abandoned", ClientSecret: "s"}
	}
	f.complete(cart, `{"payment_method_id":"pm_x"}`)
	id := orderIDOf(mustCart(t, f, cart))

	if n, err := SweepCheckouts(f.env.ctx, time.Now()); err != nil || n != 0 {
		t.Fatalf("released a live hold: %d %v", n, err)
	}
	late := time.Now().Add(holdTTL + time.Minute)
	var wg sync.WaitGroup
	total := 0
	var mu sync.Mutex
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := SweepCheckouts(f.env.ctx, late)
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			total += n
			mu.Unlock()
		}()
	}
	wg.Wait()
	f.pay.mu.Lock()
	cancels := len(f.pay.cancels)
	f.pay.mu.Unlock()
	if stateOf(f.order(id)) != stReleased || f.inventory() != 2 || f.holds() != 0 || cancels != 1 {
		t.Fatalf("recovery: %s inventory=%d holds=%d cancels=%d (counted %d)", stateOf(f.order(id)), f.inventory(), f.holds(), cancels, total)
	}
}

func (f *fx) setPolicy(policy string, inventory int) {
	f.t.Helper()
	v := variant.New(f.db)
	if err := v.GetById(f.vari.Id()); err != nil {
		f.t.Fatal(err)
	}
	v.StockPolicy, v.Inventory, v.StockLedger = policy, inventory, ""
	if err := v.Update(); err != nil {
		f.t.Fatal(err)
	}
	InvalidateStoreCatalogCache("")
}

// An explicit policy, not a zero count, says what is for sale: a finite item that
// sells out stays sold out; a made-to-order item stays orderable at zero stock.
func TestStock_FiniteSellsOutMadeToOrderDoesNot(t *testing.T) {
	f := checkoutEnv(t, 1)
	f.setPolicy(stockledger.Finite, 1)
	r := f.complete(f.shopper(1), `{"payment_method_id":"pm_card_visa"}`)
	if r.code != 200 {
		t.Fatalf("last unit: %d %s", r.code, r.body)
	}
	for i := 0; i < 2; i++ { // repeatedly: the sale is not undone by looking again
		w := doJSONReq(f.cl, http.MethodPost, "/store/carts", "carbon.hanzo.app", `{}`, f.hdr())
		var c struct {
			Cart StoreCartDTO `json:"cart"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &c)
		w = doJSONReq(f.cl, http.MethodPost, "/store/carts/"+c.Cart.ID+"/line-items", "carbon.hanzo.app",
			fmt.Sprintf(`{"variant_id":"%s","quantity":1}`, f.vari.Id()), f.hdr())
		if w.Code != http.StatusConflict {
			t.Fatalf("sold-out finite item added: %d %s", w.Code, w.Body.String())
		}
	}
	if f.inventory() != 0 {
		t.Fatalf("inventory %d", f.inventory())
	}

	f.setPolicy(stockledger.MadeToOrder, 0)
	for i := 0; i < 2; i++ {
		r := f.complete(f.shopper(3), `{"payment_method_id":"pm_card_visa"}`)
		if r.code != 200 {
			t.Fatalf("made to order %d: %d %s", i, r.code, r.body)
		}
	}
	if f.inventory() != 0 || f.holds() != 0 {
		t.Fatalf("made to order moved stock: inventory=%d holds=%d", f.inventory(), f.holds())
	}
}

func (f *fx) racers(n int, fn func(i int)) {
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); fn(i) }()
	}
	wg.Wait()
}

// A payment that lands after its stock went elsewhere is refunded once, however
// many times, and however concurrently, the provider says it succeeded.
func TestRefund_DuplicateAttemptsMakeOneRefund(t *testing.T) {
	f := checkoutEnv(t, 1)
	cart := f.shopper(1)
	f.pay.decide = func(processor.PaymentRequest) (*processor.PaymentResult, error) {
		return nil, &processor.ActionRequired{ID: "pi_late", ClientSecret: "s"}
	}
	f.complete(cart, `{"payment_method_id":"pm_x"}`)
	id := orderIDOf(mustCart(t, f, cart))
	f.webhook(piEvent("evt_fail", "payment_intent.payment_failed", id, 120000), time.Now(), testHook)
	f.pay.decide = nil
	if r := f.complete(f.shopper(1), `{"payment_method_id":"pm_card_visa"}`); r.code != 200 {
		t.Fatalf("second shopper: %d %s", r.code, r.body)
	}
	events := len(f.events)

	f.racers(8, func(i int) { // distinct events, and the same event redelivered
		f.webhook(piEvent(fmt.Sprintf("evt_late_%d", i%3), "payment_intent.succeeded", id, 120000), time.Now(), testHook)
	})
	f.webhook(piEvent("evt_late_0", "payment_intent.succeeded", id, 120000), time.Now(), testHook)

	f.pay.mu.Lock()
	made := len(f.pay.refunded)
	f.pay.mu.Unlock()
	o := f.order(id)
	if made != 1 || stateOf(o) != stRefunded || o.PaymentStatus != payment.Refunded || f.inventory() != 0 || len(f.events) != events {
		t.Fatalf("refunds=%d state=%s payment=%s inventory=%d paid-events=%d (was %d)",
			made, stateOf(o), o.PaymentStatus, f.inventory(), len(f.events), events)
	}
	var pays []*payment.Payment
	if _, err := payment.Query(f.db).Ancestor(o.Key()).GetAll(&pays); err != nil || len(pays) != 1 ||
		pays[0].Status != payment.Refunded || pays[0].AmountRefunded != o.Total {
		t.Fatalf("payment row: %d %v", len(pays), err)
	}
}

// The synchronous answer, the provider's webhook and its redeliveries all race to
// confirm one order: it is paid once, stock sold once, one order.paid, one mail.
func TestOrderPaid_OnceUnderWebhookSyncAndRedeliveryRaces(t *testing.T) {
	f := checkoutEnv(t, 5)
	cart := f.shopper(2)
	f.pay.decide = func(processor.PaymentRequest) (*processor.PaymentResult, error) {
		return nil, &processor.ActionRequired{ID: "pi_race", ClientSecret: "s"}
	}
	f.complete(cart, `{"payment_method_id":"pm_x"}`)
	id := orderIDOf(mustCart(t, f, cart))
	f.pay.decide = nil
	f.racers(12, func(i int) {
		switch i % 3 {
		case 0:
			f.complete(cart, `{"payment_method_id":"pm_card_visa"}`)
		default:
			f.webhook(piEvent(fmt.Sprintf("evt_%d", i%4), "payment_intent.succeeded", id, 240000), time.Now(), testHook)
		}
	})
	f.webhook(piEvent("evt_0", "payment_intent.succeeded", id, 240000), time.Now(), testHook)
	f.mu.Lock()
	events, mails := len(f.events), len(f.mails)
	f.mu.Unlock()
	if stateOf(f.order(id)) != stConfirmed || events != 1 || mails != 1 || f.inventory() != 3 || f.holds() != 0 {
		t.Fatalf("state=%s order.paid=%d mails=%d inventory=%d holds=%d", stateOf(f.order(id)), events, mails, f.inventory(), f.holds())
	}
}

// Customer mail is withheld until a human approves that exact message, then sent
// once, however often the sweep or the approval check runs.
func TestCustomerMail_WithheldUntilApproved(t *testing.T) {
	f := checkoutEnv(t, 5)
	type ask struct{ action, digest, key string }
	var mu sync.Mutex
	var asked []ask
	approved := map[string]bool{} // digest -> approved by a person
	ApproveMessage = func(_ context.Context, org *organization.Organization, action, digest, key string) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, ask{action, digest, key})
		return org.Name == "carbon" && action == "customer.message" && approved[digest], nil
	}
	tok := f.env.carbon.AddToken("ops", permission.Admin)
	if err := f.env.carbon.Update(); err != nil {
		t.Fatal(err)
	}

	r := f.complete(f.shopper(1), `{"payment_method_id":"pm_card_visa"}`)
	id := r.orderID()
	if r.code != 200 || len(f.mails) != 0 || len(f.events) != 1 {
		t.Fatalf("paid order: code=%d mails=%d events=%d (money and fulfilment do not wait for mail)", r.code, len(f.mails), len(f.events))
	}
	if _, err := SweepCheckouts(f.env.ctx, time.Now()); err != nil || len(f.mails) != 0 {
		t.Fatalf("a sweep sent unapproved mail: %v %v", err, f.mails)
	}

	// The tracking email waits too, and the response says so.
	w := doJSONReq(f.cl, http.MethodPost, "/store/orders/"+id+"/tracking", "carbon.hanzo.app",
		`{"tracking_number":"EZ1","carrier":"An Post"}`, map[string]string{"Authorization": "Bearer " + tok})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"email_awaiting_approval":true`) || len(f.mails) != 0 {
		t.Fatalf("tracking: %d %s mails=%v", w.Code, w.Body.String(), f.mails)
	}

	// A person approves the confirmation only.
	o := f.order(id)
	conf := outboxOf(o)["confirmation"]
	mu.Lock()
	approved[conf.digest()] = true
	mu.Unlock()
	for i := 0; i < 3; i++ {
		if _, err := SweepCheckouts(f.env.ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.mails) != 1 || !strings.HasPrefix(f.mails[0], "buyer@example.ie|Your Carbon District order") || strings.Contains(f.mails[0], "shipped") {
		t.Fatalf("after approving the confirmation: %v", f.mails)
	}

	// Then the tracking email, once.
	trk := outboxOf(f.order(id))["tracking:EZ1"]
	mu.Lock()
	approved[trk.digest()] = true
	mu.Unlock()
	f.racers(6, func(int) { _, _ = SweepCheckouts(f.env.ctx, time.Now()) })
	if len(f.mails) != 2 || !strings.Contains(f.mails[1], "shipped") {
		t.Fatalf("after approving tracking: %v", f.mails)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, a := range asked {
		if a.action != "customer.message" || a.digest == "" || !strings.HasPrefix(a.key, id+":") {
			t.Fatalf("approval asked for the wrong thing: %+v", a)
		}
	}
}

// With no approvals wired, which is the default, nothing reaches a customer.
func TestCustomerMail_DefaultSendsNothing(t *testing.T) {
	f := checkoutEnv(t, 5)
	ApproveMessage = func(context.Context, *organization.Organization, string, string, string) (bool, error) {
		return false, nil
	}
	if r := f.complete(f.shopper(1), `{"payment_method_id":"pm_card_visa"}`); r.code != 200 || len(f.mails) != 0 {
		t.Fatalf("mails=%v", f.mails)
	}
}

func (f *fx) shopperAs(email string, qty int) string {
	f.t.Helper()
	w := doJSONReq(f.cl, http.MethodPost, "/store/carts", "carbon.hanzo.app",
		fmt.Sprintf(`{"email":%q,"shipping_address":{"first_name":"Private","last_name":"Person","address_1":"7 Secret Quay","city":"Cork","country_code":"ie","postal_code":"T12"}}`, email), f.hdr())
	expectStatus(f.t, "create", "POST carts", w, http.StatusOK)
	var r struct {
		Cart StoreCartDTO `json:"cart"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &r)
	id := r.Cart.ID
	expectStatus(f.t, "add", "line-items", doJSONReq(f.cl, http.MethodPost, "/store/carts/"+id+"/line-items", "carbon.hanzo.app",
		fmt.Sprintf(`{"variant_id":"%s","quantity":%d}`, f.vari.Id(), qty), f.hdr()), http.StatusOK)
	expectStatus(f.t, "ship", "shipping-methods", doJSONReq(f.cl, http.MethodPost, "/store/carts/"+id+"/shipping-methods", "carbon.hanzo.app",
		`{"option_id":"`+f.env.freeShip.Id()+`"}`, f.hdr()), http.StatusOK)
	return id
}

// Through the real router: a shopper's cart, order and address belong to the
// holder of the cart's secret, in that tenant, and to no one else, before and
// after the order is paid.
func TestCheckout_CustomerDataIsolationThroughTheRouter(t *testing.T) {
	f := checkoutEnv(t, 5)
	ann, bob := "ann.private@example.ie", "bob.private@example.ie"
	cartA, cartB := f.shopperAs(ann, 1), f.shopperAs(bob, 1)
	tokA, _ := cartTokens.Load(cartA)
	tokB, _ := cartTokens.Load(cartB)

	ra := f.complete(cartA, `{"payment_method_id":"pm_card_visa"}`)
	rb := f.complete(cartB, `{"payment_method_id":"pm_card_visa"}`)
	if ra.code != 200 || rb.code != 200 || ra.orderID() == rb.orderID() {
		t.Fatalf("both shoppers pay: %d %d", ra.code, rb.code)
	}
	for who, r := range map[string]*httpResp{"ann's order": ra, "bob's order": rb} {
		other := bob
		if who == "bob's order" {
			other = ann
		}
		if strings.Contains(r.body, other) {
			t.Fatalf("%s carries the other shopper's data: %s", who, r.body)
		}
	}

	leaks := []string{ann, "Secret Quay", ra.orderID()}
	probe := func(who, method, path, host, body string, h map[string]string) {
		t.Helper()
		w := doJSONReq(f.cl, method, path, host, body, h)
		if w.Code == http.StatusOK || w.Code >= 500 {
			t.Fatalf("%s %s %s: %d %s", who, method, path, w.Code, w.Body.String())
		}
		for _, s := range leaks {
			if strings.Contains(w.Body.String(), s) {
				t.Fatalf("%s %s %s leaked %q: %s", who, method, path, s, w.Body.String())
			}
		}
	}
	bobH := f.hdr(cartTokenHeader, tokB.(string))
	for _, route := range []struct{ method, suffix, body string }{
		{http.MethodGet, "", ""},
		{http.MethodPost, "/complete", `{"payment_method_id":"pm_card_visa"}`},
		{http.MethodPost, "/line-items", `{"variant_id":"` + f.vari.Id() + `","quantity":1}`},
	} {
		probe("bob on ann's cart", route.method, "/store/carts/"+cartA+route.suffix, "carbon.hanzo.app", route.body, bobH)
		probe("nobody on ann's cart", route.method, "/store/carts/"+cartA+route.suffix, "carbon.hanzo.app", route.body, f.hdr(cartTokenHeader, ""))
		// Ann's own secret in another tenant's storefront.
		probe("ann in acme", route.method, "/store/carts/"+cartA+route.suffix, "acme.hanzo.app", route.body,
			map[string]string{cartTokenHeader: tokA.(string)})
	}
	// Nobody but the merchant records tracking for an order, whatever cart they hold.
	probe("bob on ann's order", http.MethodPost, "/store/orders/"+ra.orderID()+"/tracking", "carbon.hanzo.app", `{"tracking_number":"X"}`, bobH)
	// A webhook is accepted only signed by the org's secret, in the org it names.
	evt := piEvent("evt_cross", "payment_intent.payment_failed", ra.orderID(), 120000)
	if w := f.webhook(evt, time.Now(), "whsec_not_this_orgs"); w.code == 200 {
		t.Fatalf("a webhook signed with a foreign secret was accepted: %d", w.code)
	}
	sig := fmt.Sprintf("t=%d,v1=%s", time.Now().Unix(), "00")
	// Another tenant has native checkout off: the event is ignored, not applied.
	if w := doJSONReq(f.cl, http.MethodPost, "/store/webhooks/stripe", "acme.hanzo.app", evt, map[string]string{"Stripe-Signature": sig}); w.Code == 200 && !strings.Contains(w.Body.String(), "ignored") {
		t.Fatalf("acme applied an event: %s", w.Body.String())
	}
	if o := f.order(ra.orderID()); stateOf(o) != stConfirmed || o.Email != ann {
		t.Fatalf("ann's order changed: %s", stateOf(o))
	}
	// Each customer's mail went to that customer alone.
	if len(f.mails) != 2 || !strings.HasPrefix(f.mails[0], ann) && !strings.HasPrefix(f.mails[1], ann) {
		t.Fatalf("mails: %v", f.mails)
	}
}
