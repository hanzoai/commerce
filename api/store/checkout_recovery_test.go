package store

import (
	"sync"
	"testing"
	"time"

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
