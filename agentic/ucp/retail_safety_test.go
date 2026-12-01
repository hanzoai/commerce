// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package ucp

import (
	"testing"

	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/price"
	"github.com/hanzoai/commerce/models/types/currency"
)

// A price that moves between what the platform was shown and its completion is
// refused with the new totals and charges nothing: the server's own state check before
// a completion must not turn the new price into the price that was shown.
func TestRetailMovedPriceBeforeCompleteIsRefused(t *testing.T) {
	h := newRetailHarness(t)
	s := h.a
	r := h.req("POST", "/checkout-sessions", map[string]any{"line_items": line(s.VarB, 1), "buyer": buyerJSON, "fulfillment": frDest(s.OptEU)}, key1)
	c := r.checkout()
	if tot, _ := totalOf(c.Totals, "total"); r.code != 201 || tot != 3700 {
		t.Fatalf("create: %d %s", r.code, r.raw)
	}
	row := price.New(s.DB)
	if ok, err := row.Query().Filter("PriceSetId=", s.VarB).Filter("CurrencyCode=", "eur").Get(); err != nil || !ok {
		t.Fatalf("price row %v %v", ok, err)
	}
	row.Amount = currency.Cents(3000)
	if err := row.Update(); err != nil {
		t.Fatal(err)
	}

	r = h.req("POST", "/checkout-sessions/"+c.ID+"/complete", payment(sptHandler, "spt_1"), key2)
	moved := r.checkout()
	if r.code != 200 || moved.Status != Incomplete || s.Card.Charges() != 0 || len(s.Card.Taken) != 0 {
		t.Fatalf("complete after the move: %d %s (%d charges)", r.code, r.raw, s.Card.Charges())
	}
	if m := moved.Messages; len(m) != 1 || m[0].Code != "totals_changed" {
		t.Fatalf("messages = %+v", m)
	}
	if tot, _ := totalOf(moved.Totals, "total"); tot != 4200 {
		t.Fatalf("the refusal shows %+v", moved.Totals)
	}
	// What the refusal showed is what may now be paid.
	r = h.req("POST", "/checkout-sessions/"+c.ID+"/complete", payment(sptHandler, "spt_1"), key3)
	done := r.checkout()
	if done.Status != Completed || len(s.Card.Taken) != 1 || s.Card.Taken[0] != 4200 {
		t.Fatalf("pay at the shown price: %d %s captured=%v", r.code, r.raw, s.Card.Taken)
	}
	// A completed checkout names an option among its options.
	f := fulfilmentOf(t, done)
	g := f["methods"].([]any)[0].(map[string]any)["groups"].([]any)[0].(map[string]any)
	found := false
	for _, o := range g["options"].([]any) {
		found = found || o.(map[string]any)["id"] == g["selected_option_id"]
	}
	if !found {
		t.Fatalf("selected_option_id %v is none of %v", g["selected_option_id"], g["options"])
	}
}

// The same subject of another seller is another holder.
func TestRetailHolderIncludesTheSeller(t *testing.T) {
	a, b := &organization.Organization{Name: "a"}, &organization.Organization{Name: "b"}
	who := Caller{Subject: "s"}
	if holder(a, who) == holder(b, who) {
		t.Fatal("two sellers share a holder")
	}
	if holder(a, Caller{Subject: "s", Customer: "c"}) == holder(a, who) || holder(a, Caller{Customer: "c"}) != holder(a, Caller{Customer: "c", Subject: "other agent"}) {
		t.Fatal("a customer is the holder, whichever agent acts for them")
	}
	if holder(a, Caller{Platform: "https://p.example", Subject: "x"}) != holder(a, Caller{Platform: "https://p.example", Subject: "y"}) {
		t.Fatal("a guest is bound to the verified platform")
	}
}
