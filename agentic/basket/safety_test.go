// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package basket

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/hanzoai/commerce/agentic/internal/shoptest"
	"github.com/hanzoai/commerce/checkout/retail"
	"github.com/hanzoai/commerce/models/price"
	"github.com/hanzoai/commerce/models/retailsession"
	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/payment/processor"
)

// open opens a one-line basket of the mirror cap, option chosen, ready to pay.
func open(t *testing.T, s *shoptest.Shop, d *Desk, qty int) *Checkout {
	t.Helper()
	opt := s.OptEU
	co, err := d.Open(s.Ctx, s.Org, "agent-1", Draft{
		Lines: []retail.Line{{VariantID: s.VarB, Quantity: qty}}, Buyer: buyer(), Destination: fr(), OptionID: &opt,
	})
	if err != nil {
		t.Fatal(err)
	}
	return co
}

func movePrice(t *testing.T, s *shoptest.Shop, cents int64) {
	t.Helper()
	row := price.New(s.DB)
	if ok, err := row.Query().Filter("PriceSetId=", s.VarB).Filter("CurrencyCode=", "eur").Get(); err != nil || !ok {
		t.Fatalf("price row %v %v", ok, err)
	}
	row.Amount = currency.Cents(cents)
	if err := row.Update(); err != nil {
		t.Fatal(err)
	}
}

// Only a response that reaches the agent records the total it was shown: a read the
// server makes for itself prices the basket and writes nothing, so a price that moved
// is refused on completion, never charged unseen.
func TestPeekRecordsNothingAndAMovedPriceIsNotCharged(t *testing.T) {
	s := shoptest.Seed(t, shoptest.Context(t), t.Name())
	d := desk(s)
	co := open(t, s, d, 1)
	if co.Totals.Total != 3700 {
		t.Fatalf("total = %d", co.Totals.Total)
	}
	movePrice(t, s, 3000)
	peeked, err := d.Peek(s.Ctx, s.Org, "agent-1", co.ID)
	if err != nil || peeked.Totals.Total != 4200 {
		t.Fatalf("peek = %+v %v", peeked, err)
	}
	got, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", Payment{Token: "t"})
	if !errors.Is(err, retail.ErrPriceChanged) || got.Totals.Total != 4200 || len(s.Card.Taken) != 0 || s.Card.Charges() != 0 {
		t.Fatalf("complete after a peek: %+v %v charges=%d", got, err, s.Card.Charges())
	}
	// The refusal showed the agent 4200, so that is now what it may pay.
	paid, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k2", Payment{Token: "t"})
	if err != nil || paid.Order.CapturedCents != 4200 {
		t.Fatalf("pay what was shown: %+v %v", paid, err)
	}
}

// A Read is a response the agent sees: what it shows is what may be paid.
func TestReadRecordsWhatTheAgentSaw(t *testing.T) {
	s := shoptest.Seed(t, shoptest.Context(t), t.Name())
	d := desk(s)
	co := open(t, s, d, 1)
	movePrice(t, s, 3000)
	if r, err := d.Read(s.Ctx, s.Org, "agent-1", co.ID); err != nil || r.Totals.Total != 4200 {
		t.Fatalf("read = %+v %v", r, err)
	}
	paid, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", Payment{Token: "t"})
	if err != nil || paid.Order.CapturedCents != 4200 {
		t.Fatalf("pay: %+v %v", paid, err)
	}
}

// Only the retail core's explicit refusals end a completion Failed; nothing else is
// known to have charged nothing.
func TestOnlyExplicitRefusalsAreTerminal(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"declined", fmt.Errorf("%w: card", retail.ErrPaymentDeclined), true},
		{"action required", retail.ErrPaymentActionRequired, true},
		{"capture refused", retail.ErrCaptureRefused, true},
		{"out of stock", retail.ErrOutOfStock, true},
		{"price changed", retail.ErrPriceChanged, true},
		{"no market", retail.ErrNoMarket, true},
		{"no price", retail.ErrNoPrice, true},
		{"payment unknown", retail.ErrPaymentUnknown, false},
		{"in progress", retail.ErrInProgress, false},
		{"key reused", retail.ErrKeyReused, false},
		{"conflict", retail.ErrConflict, false},
		{"not found", retail.ErrNotFound, false},
		{"a store error", errors.New("database is locked"), false},
		{"nothing", nil, false},
	} {
		if got := Terminal(tc.err); got != tc.want {
			t.Errorf("%s: Terminal = %v; want %v", tc.name, got, tc.want)
		}
	}
}

// A processor that cannot answer leaves the basket pending under its key: another
// key is refused, another payment under the same key is refused, and the same key
// with the same payment finishes it, charged once.
func TestUnknownOutcomeStaysPendingAndRetriesOnItsKey(t *testing.T) {
	s := shoptest.Seed(t, shoptest.Context(t), t.Name())
	d := desk(s)
	co := open(t, s, d, 2)
	s.Card.SetMode("down")
	got, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", Payment{Token: "tok_a"})
	if !errors.Is(err, retail.ErrPaymentUnknown) || got == nil || got.Status != retailsession.Pending {
		t.Fatalf("down: %+v %v", got, err)
	}
	if _, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k2", Payment{Token: "tok_a"}); !errors.Is(err, ErrCompleting) || !errors.Is(err, ErrConflict) {
		t.Fatalf("another key while pending: %v", err)
	}
	if _, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", Payment{Token: "tok_other"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("another payment under the same key: %v", err)
	}
	if _, err := d.Change(s.Ctx, s.Org, "agent-1", co.ID, Draft{Lines: []retail.Line{{VariantID: s.VarB, Quantity: 1}}}); !errors.Is(err, ErrConflict) {
		t.Fatalf("change while pending: %v", err)
	}
	s.Card.SetMode("")
	paid, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", Payment{Token: "tok_a"})
	if err != nil || paid.Status != retailsession.Complete || len(s.Card.Taken) != 1 || s.Card.Taken[0] != 6200 || s.Card.Authorized() != 1 {
		t.Fatalf("retry: %+v %v captured=%v authorized=%d", paid, err, s.Card.Taken, s.Card.Authorized())
	}
	again, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", Payment{Token: "tok_a"})
	if err != nil || again.OrderID != paid.OrderID || len(s.Card.Taken) != 1 {
		t.Fatalf("again: %+v %v", again, err)
	}
	if _, err := d.Complete(s.Ctx, s.Org, "agent-2", co.ID, "k1", Payment{Token: "tok_a"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("by another holder: %v", err)
	}
}

// The stored session never holds the payment: not the token, not the billing address.
func TestTheSessionRowHoldsNoPayment(t *testing.T) {
	s := shoptest.Seed(t, shoptest.Context(t), t.Name())
	d := desk(s)
	co := open(t, s, d, 1)
	s.Card.SetMode("down")
	bill := &retail.Address{Name: "Bill Payer", Line1: "9 Unique Billing Road", City: "Lyon", PostalCode: "69001", Country: "FR"}
	if _, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", Payment{Token: "spt_SECRET_TOKEN_123", Billing: bill}); !errors.Is(err, retail.ErrPaymentUnknown) {
		t.Fatalf("down: %v", err)
	}
	_, db, _ := d.service(s.Ctx, s.Org)
	row, _, err := retailsession.Get(db, co.ID)
	if err != nil || row.Status != retailsession.Pending || row.Pay == "" {
		t.Fatalf("row = %+v %v", row, err)
	}
	b, _ := json.Marshal(row)
	props, _ := row.Save()
	all := string(b) + fmt.Sprint(props)
	for _, secret := range []string{"SECRET_TOKEN", "Unique Billing", "Bill Payer"} {
		if strings.Contains(all, secret) {
			t.Errorf("the stored session holds %q: %s", secret, all)
		}
	}
	s.Card.SetMode("")
	if _, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", Payment{Token: "spt_SECRET_TOKEN_123", Billing: bill}); err != nil {
		t.Fatal(err)
	}
	row, _, _ = retailsession.Get(db, co.ID)
	if row.Pay != "" {
		t.Fatalf("a paid session keeps a payment digest: %q", row.Pay)
	}
}

// The seller's processor does not take the market's currency: the retail core refuses
// before holding stock, which is a terminal refusal, not a pending basket.
func TestAProcessorThatDoesNotTakeTheCurrencyIsTerminal(t *testing.T) {
	if !Terminal(fmt.Errorf("%w: USD", processor.ErrCurrencyNotSupported)) {
		t.Fatal("a currency the processor does not support is not terminal")
	}
	s := shoptest.Seed(t, shoptest.Context(t), t.Name())
	d := desk(s)
	opt := s.AddUSMarket()
	us := &retail.Address{Name: "A Buyer", Line1: "1 Main St", City: "Austin", State: "TX", PostalCode: "78701", Country: "US"}
	co, err := d.Open(s.Ctx, s.Org, "agent-1", Draft{Lines: []retail.Line{{VariantID: s.VarB, Quantity: 1}}, Buyer: buyer(), Destination: us, OptionID: &opt})
	if err != nil || co.Currency != "USD" {
		t.Fatalf("open: %+v %v", co, err)
	}
	got, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", Payment{Token: "t"})
	if !errors.Is(err, retail.ErrNoCurrency) && !errors.Is(err, processor.ErrCurrencyNotSupported) {
		t.Fatalf("complete: %+v %v", got, err)
	}
	if got == nil || got.Status != retailsession.Failed || got.Failure != "no_currency" || s.Card.Charges() != 0 {
		t.Fatalf("complete: %+v charges=%d", got, s.Card.Charges())
	}
	if !errors.Is(FailureError("no_currency"), retail.ErrNoCurrency) {
		t.Fatal("the stored code does not state a refusal")
	}
}

// A crash after the charge and before the session was marked: the basket is still
// pending, and driving it again charges nothing more and ends on the same order.
func TestCrashBetweenChargeAndMarkResumesWithoutACharge(t *testing.T) {
	s := shoptest.Seed(t, shoptest.Context(t), t.Name())
	d := desk(s)
	co := open(t, s, d, 2)
	paid, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", Payment{Token: "tok_ok"})
	if err != nil || len(s.Card.Taken) != 1 {
		t.Fatalf("complete: %+v %v", paid, err)
	}
	// Undo the mark, as if the process died before writing it.
	_, db, err := d.service(s.Ctx, s.Org)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := retailsession.Change(db, co.ID, func(x *retailsession.Session) bool {
		x.Status, x.OrderID, x.Pay = retailsession.Pending, "", digestOf(Payment{Token: "tok_ok"})
		return true
	}); err != nil || !ok {
		t.Fatalf("undo: %v %v", ok, err)
	}
	// The retry of the same key, with its payment resent, lands on the same order.
	got, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", Payment{Token: "tok_ok"})
	if err != nil || got.Status != retailsession.Complete || got.OrderID != paid.OrderID || len(s.Card.Taken) != 1 || s.Card.Charges() != 1 {
		t.Fatalf("resumed: %+v %v captured=%d charges=%d", got, err, len(s.Card.Taken), s.Card.Charges())
	}
}

// Completions at once: one key, or many, charge exactly once.
func TestConcurrentCompletionsChargeOnce(t *testing.T) {
	for _, same := range []bool{true, false} {
		t.Run(fmt.Sprint("same key ", same), func(t *testing.T) {
			s := shoptest.Seed(t, shoptest.Context(t), t.Name())
			d := desk(s)
			co := open(t, s, d, 2)
			var wg sync.WaitGroup
			errs := make([]error, 8)
			for i := range errs {
				wg.Add(1)
				go func() {
					defer wg.Done()
					key := "k"
					if !same {
						key = fmt.Sprint("k", i)
					}
					_, errs[i] = d.Complete(s.Ctx, s.Org, "agent-1", co.ID, key, Payment{Token: "tok_ok"})
				}()
			}
			wg.Wait()
			// Whatever lost the race is told so; a repeat of the winner's key lands on the order.
			var final *Checkout
			for i := range errs {
				key := "k"
				if !same {
					key = fmt.Sprint("k", i)
				}
				if c, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, key, Payment{Token: "tok_ok"}); err == nil {
					final = c
					break
				}
			}
			if final == nil || final.Status != retailsession.Complete {
				t.Fatalf("final: %+v (%v)", final, errs)
			}
			if len(s.Card.Taken) != 1 || s.Card.Charges() != 1 {
				t.Fatalf("captured %d, authorized %d; want 1 and 1 (%v)", len(s.Card.Taken), s.Card.Charges(), errs)
			}
			for _, err := range errs {
				if err != nil && !errors.Is(err, ErrConflict) && !errors.Is(err, retail.ErrInProgress) && !errors.Is(err, retail.ErrPaymentUnknown) {
					t.Errorf("a completion failed with %v", err)
				}
			}
		})
	}
}

// A change racing a completion never lets the charge be for another basket: what is
// paid is what the session holds afterwards.
func TestChangeRacingCompleteNeverChargesAnotherBasket(t *testing.T) {
	ctx := shoptest.Context(t)
	for i := range 8 {
		s := shoptest.Seed(t, ctx, fmt.Sprint(t.Name(), "-", i))
		d := desk(s)
		co := open(t, s, d, 1)
		var wg sync.WaitGroup
		var cerr, perr error
		var paid *Checkout
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, cerr = d.Change(s.Ctx, s.Org, "agent-1", co.ID, Draft{Lines: []retail.Line{{VariantID: s.VarB, Quantity: 3}}})
		}()
		go func() {
			defer wg.Done()
			paid, perr = d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", Payment{Token: "tok_ok"})
		}()
		wg.Wait()
		_, db, _ := d.service(s.Ctx, s.Org)
		held, _, err := retailsession.Get(db, co.ID)
		if err != nil {
			t.Fatal(err)
		}
		cart, _ := decodeCart(held)
		if perr == nil {
			if len(paid.Order.Lines) != 1 || paid.Order.Lines[0].Quantity != cart.Lines[0].Quantity {
				t.Fatalf("round %d: paid %d, the session holds %d (change: %v)", i, paid.Order.Lines[0].Quantity, cart.Lines[0].Quantity, cerr)
			}
			if len(s.Card.Taken) != 1 || s.Card.Taken[0] != paid.Order.TotalCents {
				t.Fatalf("round %d: captured %v for an order of %d", i, s.Card.Taken, paid.Order.TotalCents)
			}
		} else if len(s.Card.Taken) != 0 {
			t.Fatalf("round %d: a refused completion (%v) captured %v", i, perr, s.Card.Taken)
		}
	}
}
