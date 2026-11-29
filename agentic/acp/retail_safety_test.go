// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package acp

import (
	"context"
	"fmt"
	"testing"

	"github.com/hanzoai/commerce/agentic/basket"
	"github.com/hanzoai/commerce/checkout/retail"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/price"
	"github.com/hanzoai/commerce/models/types/currency"
)

// A price that moves between what the agent was shown and its completion is
// refused as a conflict, with the new totals, and charges nothing; the Service's own
// state check before a change does not make the new price the shown one.
func TestRetailMovedPriceBeforeCompleteIsRefused(t *testing.T) {
	r := newRetailRig(t)
	s := r.a
	opt := fmt.Sprintf(`{"selected_fulfillment_options":[{"type":"shipping","option_id":%q,"item_ids":["l1"]}]}`, s.OptEU)
	id := r.post("/checkout_sessions", r.createBody(`[{"id":"`+s.VarB+`"}]`, frAddress), map[string]string{"Idempotency-Key": "c1"}).get("id").(string)
	if w := r.post("/checkout_sessions/"+id, opt, map[string]string{"Idempotency-Key": "u1"}); w.get("status") != "ready_for_payment" {
		t.Fatalf("update: %s", w.Body)
	}
	row := price.New(s.DB)
	if ok, err := row.Query().Filter("PriceSetId=", s.VarB).Filter("CurrencyCode=", "eur").Get(); err != nil || !ok {
		t.Fatalf("price row %v %v", ok, err)
	}
	row.Amount = currency.Cents(3000)
	if err := row.Update(); err != nil {
		t.Fatal(err)
	}
	w := r.post("/checkout_sessions/"+id+"/complete", completeBody, map[string]string{"Idempotency-Key": "p1"})
	msgs, _ := w.get("messages").([]any)
	if w.Code != 200 || s.Card.Charges() != 0 || len(msgs) == 0 || msgs[len(msgs)-1].(map[string]any)["code"] != "conflict" {
		t.Fatalf("complete after the move: %d %s (%d charges)", w.Code, w.Body, s.Card.Charges())
	}
	if tot, _ := amount(t, w.json(), "total"); tot != 4200 {
		t.Fatalf("the refusal shows %s", w.Body)
	}
	// What the refusal showed is what may now be paid.
	w = r.post("/checkout_sessions/"+id+"/complete", completeBody, map[string]string{"Idempotency-Key": "p2"})
	if w.get("status") != "completed" || len(s.Card.Taken) != 1 || s.Card.Taken[0] != 4200 {
		t.Fatalf("pay at the shown price: %d %s", w.Code, w.Body)
	}
}

// The billing backend refuses a quantity member in any form, as the schema does any
// undefined field, with the one error it always gave.
func TestBillingRefusesAnyQuantityMember(t *testing.T) {
	r := newRig(t, func(c *Config) { c.Backend = Commerce{} })
	for i, q := range []string{`null`, `"2"`, `2`, `1`, `0`, `2.5`, `true`} {
		w := r.post("/checkout_sessions", `{"currency":"usd","line_items":[{"id":"credit-500","quantity":`+q+`}],"capabilities":{}}`,
			map[string]string{"Idempotency-Key": fmt.Sprint("q", i)})
		e := wantErr(t, w, 400, "invalid_request", "invalid", "")
		if e.Message != `The field "quantity" is not defined.` {
			t.Errorf("quantity %s: %q", q, e.Message)
		}
	}
}

// A Cart takes a whole number of at least one, and refuses the rest at the member.
func TestRetailQuantityMustBeAWholeNumber(t *testing.T) {
	r := newRetailRig(t)
	for i, q := range []string{`null`, `"2"`, `0`, `-1`, `2.5`} {
		body := r.createBody(`[{"id":"`+r.a.VarB+`","quantity":`+q+`}]`, frAddress)
		wantErr(t, r.post("/checkout_sessions", body, map[string]string{"Idempotency-Key": fmt.Sprint("q", i)}), 400, "invalid_request", "invalid", "$.line_items[0].quantity")
	}
}

// The session totals add as the spec adds them whatever discounts the order holds:
// the lines' discounts only in items_discount, shipping net of its own discount, and
// the line subtotal the list amount.
func TestRetailTotalsAddUp(t *testing.T) {
	lines := []retail.QuoteLine{
		{LineID: "l1", Quantity: 2, UnitCents: 1000, ListCents: 2000, DiscountCents: 200, TotalCents: 1800},
		{LineID: "l2", Quantity: 1, UnitCents: 500, ListCents: 500, TotalCents: 500},
	}
	// Subtotal 2500; 200 off the lines and 300 off 1200 of shipping; tax 230 added.
	ts := basket.Totals{Subtotal: 2500, Discount: 500, Shipping: 1200, Tax: 230}
	ts.Total = ts.Subtotal - ts.Discount + ts.Shipping + ts.Tax
	got := sessionTotals(ts, lines, true)
	want := map[string]int64{"items_base_amount": 2500, "items_discount": 200, "subtotal": 2300, "fulfillment": 900, "tax": 230, "total": 3430}
	if len(got) != len(want) {
		t.Fatalf("totals = %+v", got)
	}
	var sum int64
	for _, x := range got {
		if want[x.Type] != x.Amount {
			t.Errorf("%s = %d; want %d", x.Type, x.Amount, want[x.Type])
		}
		switch x.Type {
		case "subtotal", "fulfillment", "tax":
			sum += x.Amount
		}
	}
	if sum != ts.Total {
		t.Errorf("subtotal + fulfillment + tax = %d, total %d", sum, ts.Total)
	}
	if lt := lineTotals(lines[0], false); lt[0].Type != "subtotal" || lt[0].Amount != 2000 {
		t.Errorf("a line's subtotal is its list amount: %+v", lt)
	}
}

// A failed session states the refusal it ended in, each with its own code.
func TestRetailFailedSessionKeepsItsOwnCode(t *testing.T) {
	r, err := NewRetail(Retail{Desk: &basket.Desk{}, Sellers: func(context.Context, string) (*organization.Organization, error) { return nil, nil }, Markets: []string{"eur"}})
	if err != nil {
		t.Fatal(err)
	}
	for code, want := range map[string]string{
		"payment_declined": "payment_declined", "capture_refused": "payment_declined", "out_of_stock": "out_of_stock",
		"payment_action_required": "intervention_required", "price_changed": "conflict", "no_market": "region_restricted",
	} {
		c := r.checkout(&basket.Checkout{ID: "x", Status: "failed", Failure: code, Currency: "EUR"})
		if c.Refusal == nil || c.Refusal.Code != want {
			t.Errorf("%s: refusal %+v; want code %s", code, c.Refusal, want)
		}
	}
}

// A moved price refuses the completion and charges nothing, and the basket is still Open
// (the new price is shown, nothing was claimed): the backend reports it as Open with the
// refusal beside it, never as Failed, which is a completion that was attempted.
func TestRetailMovedPriceLeavesTheStateOpen(t *testing.T) {
	var be *Retail
	r := newRetailRig(t, func(c *Config) { be = c.Backend.(*Retail) })
	s := r.a
	id := r.ready(t, "1")
	row := price.New(s.DB)
	if ok, err := row.Query().Filter("PriceSetId=", s.VarB).Filter("CurrencyCode=", "eur").Get(); err != nil || !ok {
		t.Fatalf("price row %v %v", ok, err)
	}
	row.Amount = currency.Cents(3000)
	if err := row.Update(); err != nil {
		t.Fatal(err)
	}
	c, err := be.Pay(WithHost(s.Ctx, s.Host), Caller{Subject: "buyer_1"}, id, "p1", Charge{
		Handler: PaymentHandler{PSP: "stripe"}, Instrument: "card", Credential: "spt", Token: "spt_123",
	})
	if err != nil || c == nil || c.Refusal == nil || c.Refusal.Code != "conflict" {
		t.Fatalf("pay after the move: %+v %v", c, err)
	}
	if c.State != Open {
		t.Fatalf("state = %s, want %s: nothing was attempted", c.State, Open)
	}
	if s.Card.Charges() != 0 {
		t.Fatal("charged")
	}
}
