package store

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/models/stockledger"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/payment/processor"
)

// The scheduled release is what recovers abandoned checkouts: many workers at once
// release the order, free the stock and cancel the intent exactly once.
func TestReleaseAllExpired_ManyWorkersReleaseOnce(t *testing.T) {
	f := checkoutEnv(t, 2)
	cart := f.shopper(2)
	f.pay.decide = func(processor.PaymentRequest) (*processor.PaymentResult, error) {
		return nil, &processor.ActionRequired{ID: "pi_abandoned", ClientSecret: "s"}
	}
	f.complete(cart, `{"payment_method_id":"pm_x"}`)
	id := orderIDOf(mustCart(t, f, cart))

	if n, err := ReleaseAllExpired(f.env.ctx, time.Now()); err != nil || n != 0 {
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
			n, err := ReleaseAllExpired(f.env.ctx, late)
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
