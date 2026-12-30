// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package retail

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/db"
	"hanzo.ai/commerce/models/applicationmethod"
	"hanzo.ai/commerce/models/fulfillmentmodel"
	"hanzo.ai/commerce/models/inventory"
	"hanzo.ai/commerce/models/inventorylevel"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/promotion"
	"hanzo.ai/commerce/models/refund"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/models/variantinventorylink"
)

// A decline arrives from a real processor as (result, *processor.Answer), not as
// (Success:false, nil). It must cancel the order and free the stock, not wedge
// the order as an unknown outcome with the stock held.
func TestAnsweredDeclineCancelsTheOrder(t *testing.T) {
	s := newShop(t)
	s.card.setMode("decline")
	o, err := s.place("k-ans", s.cart()...)
	if !errors.Is(err, ErrPaymentDeclined) {
		t.Fatalf("an answered decline: %v, want ErrPaymentDeclined", err)
	}
	if o == nil || o.Status != StatusCancelled {
		t.Fatalf("order = %+v", o)
	}
	if _, reserved := s.stock(s.itemA); reserved != 0 {
		t.Fatalf("reserved = %d after a decline", reserved)
	}
}

// An SCA challenge arrives as (result, *processor.ActionRequired).
func TestActionRequiredErrorCancelsTheOrder(t *testing.T) {
	s := newShop(t)
	s.card.setMode("action")
	o, err := s.place("k-3ds", s.cart()...)
	if !errors.Is(err, ErrPaymentActionRequired) {
		t.Fatalf("a 3-D Secure challenge: %v, want ErrPaymentActionRequired", err)
	}
	if o == nil || o.Status != StatusCancelled {
		t.Fatalf("order = %+v", o)
	}
	if _, reserved := s.stock(s.itemA); reserved != 0 {
		t.Fatalf("reserved = %d", reserved)
	}
}

// A capture that was taken but whose answer was lost is never captured twice. If
// the processor can say what became of the authorization, the order settles at
// once; if it cannot, the order is left capturing and the retry asks again before
// it does anything. A second capture would be refused forever.
func TestCaptureTakenButNotRecordedSettlesWithoutASecondCapture(t *testing.T) {
	s := newShop(t)

	// The answer is lost but the state is readable: settled on the spot.
	s.card.setCap("lost")
	o, err := s.place("k-lost-a", s.cart()...)
	if err != nil || o.PaymentStatus != PayPaid || o.CapturedCents != 23700 {
		t.Fatalf("a lost answer with readable state: %+v %v", o, err)
	}
	if n := s.card.capCount(); n != 1 {
		t.Fatalf("%d captures reached the processor, want 1", n)
	}

	// The answer is lost and so is the lookup: the crash case.
	s.card.mu.Lock()
	s.card.txDown = 3
	s.card.mu.Unlock()
	if _, err := s.place("k-lost-b", Line{VariantID: s.varB, Quantity: 1}); !errors.Is(err, ErrPaymentUnknown) {
		t.Fatalf("a capture whose answer and state are both lost: %v, want ErrPaymentUnknown", err)
	}
	if _, reserved := s.stock(s.itemB); reserved != 2 { // one cap from each of the two orders
		t.Fatalf("reserved = %d: stock stays held while the money's fate is unknown", reserved)
	}

	s.card.mu.Lock()
	s.card.txDown = 0
	s.card.mu.Unlock()
	s.card.setCap("")
	before := s.card.capCount()
	o, err = s.place("k-lost-b", Line{VariantID: s.varB, Quantity: 1})
	if err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if o.PaymentStatus != PayPaid || o.CapturedCents != 2500+1200 {
		t.Fatalf("order = %+v", o)
	}
	if n := s.card.capCount(); n != before {
		t.Fatalf("the retry captured again (%d calls, was %d)", n, before)
	}
	if s.card.voidCount() != 0 {
		t.Fatal("a captured authorization was voided")
	}
}

// A capture the processor refuses for good ends the order and voids the
// authorization, so the buyer's funds are not held.
func TestRefusedCaptureVoidsTheAuthorization(t *testing.T) {
	s := newShop(t)
	s.card.setCap("refused")
	o, err := s.place("k-void", s.cart()...)
	if !errors.Is(err, ErrCaptureRefused) {
		t.Fatalf("a refused capture: %v, want ErrCaptureRefused", err)
	}
	if o == nil || o.Status != StatusCancelled {
		t.Fatalf("order = %+v", o)
	}
	if n := s.card.voidCount(); n != 1 {
		t.Fatalf("%d voids, want 1", n)
	}
	if _, reserved := s.stock(s.itemA); reserved != 0 {
		t.Fatalf("reserved = %d", reserved)
	}
}

// After an unknown outcome the same request resumes at once, not after the guard
// goes stale, and finishes without a second hold.
func TestUnknownOutcomeResumesAtOnce(t *testing.T) {
	s := newShop(t)
	s.card.setMode("down")
	if _, err := s.place("k-resume", s.cart()...); !errors.Is(err, ErrPaymentUnknown) {
		t.Fatalf("a processor that is down: %v, want ErrPaymentUnknown", err)
	}
	s.card.setMode("")
	o, err := s.place("k-resume", s.cart()...)
	if err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if o.PaymentStatus != PayPaid {
		t.Fatalf("order = %+v", o)
	}
	if _, reserved := s.stock(s.itemA); reserved != 2 {
		t.Fatalf("reserved = %d, want 2", reserved)
	}
	var rows []*order.Order
	if _, err := order.Query(s.db).GetAll(&rows); err != nil || len(rows) != 1 {
		t.Fatalf("%d orders, %v; want 1", len(rows), err)
	}
}

// A crash between writing the order and noting its id must not leave the retry
// writing a second order: creation finds the order the key already made.
func TestOrderCreationIsIdempotentAcrossACrash(t *testing.T) {
	s := newShop(t)
	in := s.placeIn("k-crash", s.cart()...)
	holdID := holdIDOf("k-crash")
	first, err := s.svc.create(s.db, in, "k-crash", holdID)
	if err != nil {
		t.Fatal(err)
	}
	placed, err := s.svc.PlaceOrder(s.ctx, s.org, in)
	if err != nil {
		t.Fatal(err)
	}
	if placed.ID != first.Id() {
		t.Fatalf("placed %s, want the order the crashed attempt made, %s", placed.ID, first.Id())
	}
	var rows []*order.Order
	if _, err := order.Query(s.db).GetAll(&rows); err != nil || len(rows) != 1 {
		t.Fatalf("%d orders, %v; want 1", len(rows), err)
	}
}

// Eight requests with one refund key reach the processor once and write one row.
func TestConcurrentSameKeyRefundsRefundOnce(t *testing.T) {
	s := newShop(t)
	o := s.mustPlace("k-r8", s.cart()...)
	s.card.mu.Lock()
	s.card.delay = 30 * time.Millisecond // widen the window
	s.card.mu.Unlock()

	var wg sync.WaitGroup
	var ok atomic.Int32
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.svc.Refund(s.ctx, s.org, RefundIn{OrderID: o.ID, Key: "same", AmountCents: 5000})
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, ErrInProgress):
			default:
				t.Errorf("refund: %v", err)
			}
		}()
	}
	wg.Wait()
	if ok.Load() < 1 {
		t.Fatal("no request completed the refund")
	}
	if n := s.card.refundCalls(); n != 1 {
		t.Fatalf("%d refunds reached the processor, want 1", n)
	}
	var rows []*refund.Refund
	if _, err := refund.Query(s.db).GetAll(&rows); err != nil || len(rows) != 1 {
		t.Fatalf("%d refund rows, %v; want 1", len(rows), err)
	}
	got, err := s.svc.Get(s.ctx, s.org, o.ID)
	if err != nil || got.RefundedCents != 5000 {
		t.Fatalf("refunded = %v %v", got, err)
	}
}

// Eight requests with one shipment key write one fulfilment record.
func TestConcurrentSameKeyShipmentsWriteOneRecord(t *testing.T) {
	s := newShop(t)
	o := s.mustPlace("k-s8", s.cart()...)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.svc.Fulfil(s.ctx, s.org, FulfilIn{OrderID: o.ID, Key: "same", Items: []FulfilItem{{LineID: "l1", Quantity: 1}}})
			if err != nil && !errors.Is(err, ErrInProgress) {
				t.Errorf("fulfil: %v", err)
			}
		}()
	}
	wg.Wait()
	var rows []*fulfillmentmodel.Fulfillment
	if _, err := fulfillmentmodel.Query(s.db).Filter("OrderId=", o.ID).GetAll(&rows); err != nil || len(rows) != 1 {
		t.Fatalf("%d fulfilment records, %v; want 1", len(rows), err)
	}
	if stocked, reserved := s.stock(s.itemA); stocked != 9 || reserved != 1 {
		t.Fatalf("stock = %d/%d, want 9/1", stocked, reserved)
	}
}

// A refund the processor refuses (an answer) frees its amount; one that could not
// be reached, or that was not answered at all, stays pending and holds it.
func TestRefundOutcomes(t *testing.T) {
	s := newShop(t)
	o := s.mustPlace("k-ro", s.cart()...)

	s.card.setRef("decline")
	if _, err := s.svc.Refund(s.ctx, s.org, RefundIn{OrderID: o.ID, Key: "a", AmountCents: 1000}); !errors.Is(err, ErrRefundDeclined) {
		t.Fatalf("an answered refusal: %v, want ErrRefundDeclined", err)
	}
	got, _ := s.svc.Get(s.ctx, s.org, o.ID)
	if got.RefundedCents != 0 {
		t.Fatalf("a refused refund holds %d", got.RefundedCents)
	}

	for _, mode := range []string{"down", "empty"} {
		s.card.setRef(mode)
		key := "u-" + mode
		if _, err := s.svc.Refund(s.ctx, s.org, RefundIn{OrderID: o.ID, Key: key, AmountCents: 1000}); !errors.Is(err, ErrPaymentUnknown) {
			t.Fatalf("%s: %v, want ErrPaymentUnknown", mode, err)
		}
		got, _ = s.svc.Get(s.ctx, s.org, o.ID)
		pending := false
		for _, r := range got.Refunds {
			if r.Key == key && r.Status == "pending" {
				pending = true
			}
		}
		if !pending {
			t.Fatalf("%s: the refund is not left pending: %+v", mode, got.Refunds)
		}
		s.card.setRef("")
		done, err := s.svc.Refund(s.ctx, s.org, RefundIn{OrderID: o.ID, Key: key, AmountCents: 1000})
		if err != nil {
			t.Fatalf("%s: the retry: %v", mode, err)
		}
		for _, r := range done.Refunds {
			if r.Key == key && r.Status != "succeeded" {
				t.Fatalf("%s: the retry left %+v", mode, r)
			}
		}
	}
}

// A percentage is in basis points: 1000 is 10.00%, and more than 10000 is refused.
func TestPromotionPercentageIsBasisPoints(t *testing.T) {
	s := newShop(t)
	p := promotion.New(s.db)
	p.Code, p.Status = "TOOMUCH", "active"
	s.create(p)
	am := applicationmethod.New(s.db)
	am.PromotionId, am.Type, am.Value, am.TargetType = p.Id(), "percentage", 10001, "items"
	s.create(am)
	in := s.quoteIn(Line{VariantID: s.varA, Quantity: 1})
	in.PromoCodes = []string{"TOOMUCH"}
	if _, err := s.svc.Quote(s.ctx, s.org, in); !errors.Is(err, ErrPromotion) {
		t.Fatalf("101%%: %v, want ErrPromotion", err)
	}

	p2 := promotion.New(s.db)
	p2.Code, p2.Status = "FIFTEEN", "active"
	s.create(p2)
	am2 := applicationmethod.New(s.db)
	am2.PromotionId, am2.Type, am2.Value, am2.TargetType = p2.Id(), "percentage", 1500, "items"
	s.create(am2)
	in.PromoCodes = []string{"FIFTEEN"}
	q, err := s.svc.Quote(s.ctx, s.org, in)
	if err != nil {
		t.Fatal(err)
	}
	if q.DiscountCents != 1500 { // 15.00% of 10000
		t.Fatalf("discount = %d, want 1500", q.DiscountCents)
	}
}

// One variant behind two inventory items: a shipment takes each item's own units
// out of its own stock, not one item's allocations after another's.
func TestShipmentConsumesEachInventoryItemSeparately(t *testing.T) {
	s := newShop(t)
	v := variant.New(s.db)
	v.ProductId, v.SKU, v.Name, v.Available = "prod-kit", "ST-KIT-1", "Tee and cap kit", true
	s.create(v)
	s.priceRow(v.Id(), "eur", 3000, "")
	var items []string
	for _, sku := range []string{"ST-KIT-TEE", "ST-KIT-CAP"} {
		it := inventory.New(s.db)
		it.SKU, it.Title, it.RequiresShipping = sku, sku, true
		s.create(it)
		link := variantinventorylink.New(s.db)
		link.VariantId, link.InventoryItemId = v.Id(), it.Id()
		s.create(link)
		lv := inventorylevel.New(s.db)
		lv.InventoryItemId, lv.LocationId, lv.StockedQuantity = it.Id(), loc, 10
		s.create(lv)
		items = append(items, it.Id())
	}

	o := s.mustPlace("k-kit", Line{VariantID: v.Id(), Quantity: 2})
	for _, it := range items {
		if stocked, reserved := s.stock(it); stocked != 10 || reserved != 2 {
			t.Fatalf("item %s = %d/%d after the order, want 10/2", it, stocked, reserved)
		}
	}
	if _, err := s.svc.Fulfil(s.ctx, s.org, FulfilIn{OrderID: o.ID, Key: "kit-1", Items: []FulfilItem{{LineID: "l1", Quantity: 1}}}); err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if stocked, reserved := s.stock(it); stocked != 9 || reserved != 1 {
			t.Fatalf("item %s = %d/%d after one kit shipped, want 9/1", it, stocked, reserved)
		}
	}
}

func TestTaxIsExact(t *testing.T) {
	for _, c := range []struct {
		base      int64
		rate      float64
		inclusive bool
		want      int64
	}{
		{200, 0.0725, false, 15}, // 14.5 rounds away from zero; a float gives 14
		{20000, 0.2, true, 3333},
		{2500, 0.2, true, 417},
		{1200, 0.2, true, 200},
		{10000, 0.19, false, 1900},
		{1200, 0.19, false, 228},
		{1, 0.5, false, 1},       // 0.5 rounds up
		{3, 0.5, true, 1},        // 3 x 0.5/1.5 = 1 exactly
		{1075, 0.0725, true, 73}, // 1075 x 0.0725/1.0725 = 72.67
		{0, 0.2, false, 0},
		{1000, 0, true, 0},
	} {
		if got := taxOf(c.base, c.rate, c.inclusive); got != c.want {
			t.Errorf("taxOf(%d, %v, %v) = %d, want %d", c.base, c.rate, c.inclusive, got, c.want)
		}
	}
}

// A level driven negative by an outside edit must not make a hold give its units
// back.
func TestHoldKeepsItsUnitsOnAnOversoldLevel(t *testing.T) {
	s := newShop(t)
	if got, err := hold(s.db, s.itemB, loc, "k-keep", 2); err != nil || got != 2 {
		t.Fatalf("hold = %d %v", got, err)
	}
	// Someone edits the level so that more is reserved than is stocked.
	lv, ok, err := level(s.db, s.itemB, loc)
	if err != nil || !ok {
		t.Fatal(err)
	}
	lv.Metadata = lv.Meta()
	lv.StockedQuantity = 1
	if swapped, err := lv.Swap(); err != nil || !swapped {
		t.Fatalf("edit: %v %v", swapped, err)
	}
	if got, err := hold(s.db, s.itemB, loc, "k-keep", 2); err != nil || got != 2 {
		t.Fatalf("hold on an oversold level = %d %v, want to keep its 2", got, err)
	}
}

// Two handles on one file, as two replicas: orders racing for the last units
// still cannot oversell.
func TestRacingOrdersCannotOversellOnTwoHandles(t *testing.T) {
	s := newShopOnTwoHandles(t)
	const buyers = 8
	var wg sync.WaitGroup
	var won, oos atomic.Int32
	for i := 0; i < buyers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := s.place(fmt.Sprintf("two-%d", i), Line{VariantID: s.varB, Quantity: 1})
			switch {
			case err == nil:
				won.Add(1)
			case errors.Is(err, ErrOutOfStock):
				oos.Add(1)
			default:
				t.Errorf("place: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if won.Load() != 5 || oos.Load() != buyers-5 {
		t.Fatalf("%d won, %d refused; want 5 and %d", won.Load(), oos.Load(), buyers-5)
	}
	if stocked, reserved := s.stock(s.itemB); stocked != 5 || reserved != 5 {
		t.Fatalf("stock = %d/%d, want 5/5", stocked, reserved)
	}
}

// And refunds racing across two handles cannot exceed the cap.
func TestRacingRefundsCannotExceedTheCapOnTwoHandles(t *testing.T) {
	s := newShopOnTwoHandles(t)
	o := s.mustPlace("k-two-r", s.cart()...) // 23700
	var wg sync.WaitGroup
	var won, capped atomic.Int32
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := s.svc.Refund(s.ctx, s.org, RefundIn{OrderID: o.ID, Key: fmt.Sprintf("tr-%d", i), AmountCents: 8000})
			switch {
			case err == nil:
				won.Add(1)
			case errors.Is(err, ErrRefundCap):
				capped.Add(1)
			default:
				t.Errorf("refund: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if won.Load() != 2 || capped.Load() != 4 {
		t.Fatalf("%d won, %d capped; want 2 and 4", won.Load(), capped.Load())
	}
	if n := s.card.refundCalls(); n != 2 {
		t.Fatalf("%d processor refunds, want 2", n)
	}
}

// newShopOnTwoHandles seeds a shop whose organization store is one SQLite file
// opened through two handles, handed out alternately: two replicas of one store.
func newShopOnTwoHandles(t *testing.T) *shop {
	t.Helper()
	name := "retail-" + strings.ToLower(strings.NewReplacer("/", "-", " ", "-").Replace(t.Name()))
	path := filepath.Join(t.TempDir(), "org.db")
	var handles []db.DB
	for i := 0; i < 2; i++ {
		d, err := db.NewSQLiteDB(&db.SQLiteDBConfig{Path: path, Config: db.DefaultConfig().SQLite, TenantID: name, TenantType: "org"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = d.Close() })
		handles = append(handles, d)
	}
	var n atomic.Uint32
	datastore.SetOrgDBResolver(func(ns string) (db.DB, error) {
		if ns != name {
			return nil, fmt.Errorf("no store for %q", ns)
		}
		return handles[n.Add(1)%2], nil
	})
	t.Cleanup(func() { datastore.SetOrgDBResolver(nil) })
	return newShop(t)
}

// An order is paid only for what the processor says it took.
func TestCaptureOfAnotherAmountDoesNotPayTheOrder(t *testing.T) {
	s := newShop(t)
	s.card.mu.Lock()
	s.card.short = 100
	s.card.mu.Unlock()
	o, err := s.place("k-short", s.cart()...)
	if !errors.Is(err, ErrPaymentUnknown) || (o != nil && o.PaymentStatus == PayPaid) {
		t.Fatalf("a capture of less than the total: %+v %v", o, err)
	}
}
