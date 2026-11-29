// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package basket

import (
	"context"
	"errors"
	"testing"

	"github.com/hanzoai/commerce/agentic/internal/shoptest"
	"github.com/hanzoai/commerce/checkout/retail"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/price"
)

func desk(shops ...*shoptest.Shop) *Desk {
	return &Desk{Retail: func(_ context.Context, o *organization.Organization) (*retail.Service, error) {
		for _, s := range shops {
			if s.Org.Name == o.Name {
				return s.Svc, nil
			}
		}
		return nil, errors.New("no such seller")
	}}
}

func fr() *retail.Address {
	return &retail.Address{Name: "A Buyer", Line1: "1 Rue de Rivoli", City: "Paris", PostalCode: "75001", Country: "FR"}
}

func buyer() *Buyer { return &Buyer{Email: "buyer@example.com", Name: "A Buyer"} }

// A basket of several lines in the market's currency: priced by the retail core,
// shipping listed until chosen, tax inside the French prices, and paid once.
func TestMultiItemEURBasketToOrder(t *testing.T) {
	s := shoptest.Seed(t, shoptest.Context(t), t.Name())
	d := desk(s)

	co, err := d.Open(s.Ctx, s.Org, "agent-1", Draft{
		Lines:       []retail.Line{{VariantID: s.VarA, Quantity: 2}, {VariantID: s.VarB, Quantity: 1}},
		Buyer:       buyer(),
		Destination: fr(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if co.Currency != "EUR" || co.Status != "open" || len(co.Lines) != 2 || len(co.Options) != 1 || co.Options[0].OptionID != s.OptEU {
		t.Fatalf("open = %+v", co)
	}
	// Goods only, tax (20% included) kept: 20000 + 2500.
	if co.Totals.Total != 22500 || co.Totals.Shipping != 0 || co.Totals.Tax != 3750 || !co.Totals.TaxInclusive {
		t.Fatalf("totals before a shipping choice = %+v", co.Totals)
	}
	if len(co.Problems) != 1 || co.Problems[0].Code != ProblemOption {
		t.Fatalf("problems = %+v", co.Problems)
	}
	if _, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", Payment{Token: "tok"}); err == nil {
		t.Fatal("completed with no shipping option")
	} else {
		var inc *Incomplete
		if !errors.As(err, &inc) {
			t.Fatalf("err = %v", err)
		}
	}

	// Quantity 3 of the splitter, option chosen.
	opt := s.OptEU
	co, err = d.Change(s.Ctx, s.Org, "agent-1", co.ID, Draft{
		Lines:    []retail.Line{{VariantID: s.VarA, Quantity: 3}, {VariantID: s.VarB, Quantity: 1}},
		OptionID: &opt,
	})
	if err != nil {
		t.Fatal(err)
	}
	// 30000 + 2500 + 1200 shipping, tax included.
	if co.Totals.Total != 33700 || co.Totals.Shipping != 1200 || co.Shipping.OptionID != s.OptEU || len(co.Problems) != 0 {
		t.Fatalf("changed = %+v %+v", co.Totals, co.Problems)
	}

	paid, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k2", Payment{Token: "tok_ok"})
	if err != nil {
		t.Fatal(err)
	}
	if paid.Status != "complete" || paid.OrderID == "" || paid.Order == nil || paid.Order.CapturedCents != 33700 || paid.Currency != "EUR" {
		t.Fatalf("paid = %+v", paid)
	}
	if s.Card.Charges() != 1 || len(s.Card.Taken) != 1 || s.Card.Taken[0] != 33700 {
		t.Fatalf("charges = %d %v", s.Card.Charges(), s.Card.Taken)
	}
	if _, reserved := s.Stock(s.ItemA); reserved != 3 {
		t.Fatalf("reserved = %d", reserved)
	}

	// The same key again is the same completion; another key is a conflict.
	again, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k2", Payment{Token: "tok_ok"})
	if err != nil || again.OrderID != paid.OrderID || s.Card.Charges() != 1 {
		t.Fatalf("replay = %+v %v charges=%d", again, err, s.Card.Charges())
	}
	if _, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k3", Payment{Token: "tok_ok"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("second key: %v", err)
	}
	if _, err := d.Change(s.Ctx, s.Org, "agent-1", co.ID, Draft{Lines: []retail.Line{{VariantID: s.VarB, Quantity: 1}}}); !errors.Is(err, ErrConflict) {
		t.Fatalf("change after paid: %v", err)
	}

	placed, err := d.Order(s.Ctx, s.Org, "agent-1", paid.OrderID)
	if err != nil || placed.CheckoutID != co.ID || placed.Order.TotalCents != 33700 {
		t.Fatalf("order = %+v %v", placed, err)
	}
}

// A checkout under seller A can be neither read, changed, completed, canceled nor its
// order read under seller B, and not by another holder of seller A.
func TestSellerAndHolderIsolation(t *testing.T) {
	ctx := shoptest.Context(t)
	a := shoptest.Seed(t, ctx, t.Name()+"-a")
	b := shoptest.Seed(t, ctx, t.Name()+"-b")
	d := desk(a, b)

	opt := a.OptEU
	co, err := d.Open(ctx, a.Org, "agent-1", Draft{Lines: []retail.Line{{VariantID: a.VarB, Quantity: 1}}, Buyer: buyer(), Destination: fr(), OptionID: &opt})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Read(ctx, b.Org, "agent-1", co.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("read under B: %v", err)
	}
	if _, err := d.Complete(ctx, b.Org, "agent-1", co.ID, "k1", Payment{Token: "t"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("complete under B: %v", err)
	}
	if _, err := d.Cancel(ctx, b.Org, "agent-1", co.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancel under B: %v", err)
	}
	if _, err := d.Read(ctx, a.Org, "agent-2", co.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("read by another holder: %v", err)
	}
	if b.Card.Charges() != 0 || a.Card.Charges() != 0 {
		t.Fatal("a charge was made")
	}
	paid, err := d.Complete(ctx, a.Org, "agent-1", co.ID, "k1", Payment{Token: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Order(ctx, b.Org, "agent-1", paid.OrderID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("order under B: %v", err)
	}
	if _, err := d.Order(ctx, a.Org, "agent-2", paid.OrderID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("order by another holder: %v", err)
	}
}

// A declined payment leaves the basket usable; the same key repeats the refusal
// and a new key is a new attempt that can pay.
func TestDeclineThenPayWithAnotherKey(t *testing.T) {
	s := shoptest.Seed(t, shoptest.Context(t), t.Name())
	d := desk(s)
	opt := s.OptEU
	co, err := d.Open(s.Ctx, s.Org, "agent-1", Draft{Lines: []retail.Line{{VariantID: s.VarB, Quantity: 2}}, Buyer: buyer(), Destination: fr(), OptionID: &opt})
	if err != nil {
		t.Fatal(err)
	}
	s.Card.SetMode("decline")
	got, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", Payment{Token: "bad"})
	if !errors.Is(err, retail.ErrPaymentDeclined) || got.Status != "failed" {
		t.Fatalf("decline: %+v %v", got, err)
	}
	if _, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", Payment{Token: "bad"}); !errors.Is(err, retail.ErrPaymentDeclined) || s.Card.Charges() != 1 {
		t.Fatalf("same key: %v charges=%d", err, s.Card.Charges())
	}
	s.Card.SetMode("")
	paid, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k2", Payment{Token: "good"})
	if err != nil || paid.Status != "complete" {
		t.Fatalf("pay: %+v %v", paid, err)
	}
}

// What the buyer was shown is what is charged: a price that moved is refused with
// the new total shown, and nothing is taken.
func TestPriceMovedIsRefusedBeforeCharging(t *testing.T) {
	s := shoptest.Seed(t, shoptest.Context(t), t.Name())
	d := desk(s)
	opt := s.OptEU
	co, err := d.Open(s.Ctx, s.Org, "agent-1", Draft{Lines: []retail.Line{{VariantID: s.VarB, Quantity: 1}}, Buyer: buyer(), Destination: fr(), OptionID: &opt})
	if err != nil {
		t.Fatal(err)
	}
	// 2500 + 1200.
	if co.Totals.Total != 3700 {
		t.Fatalf("total = %d", co.Totals.Total)
	}
	row := price.New(s.DB)
	if ok, err := row.Query().Filter("PriceSetId=", s.VarB).Filter("CurrencyCode=", "eur").Get(); err != nil || !ok {
		t.Fatalf("price row %v %v", ok, err)
	}
	row.Amount = 3000
	if err := row.Update(); err != nil {
		t.Fatal(err)
	}
	got, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", Payment{Token: "t"})
	if !errors.Is(err, retail.ErrPriceChanged) || got == nil || got.Totals.Total != 4200 || s.Card.Charges() != 0 {
		t.Fatalf("moved: %+v %v charges=%d", got, err, s.Card.Charges())
	}
	paid, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k2", Payment{Token: "t"})
	if err != nil || paid.Order.CapturedCents != 4200 {
		t.Fatalf("pay at the new price: %+v %v", paid, err)
	}
}

// The country picks the market and its currency; a country no region lists is
// refused, and a basket cannot be opened without one.
func TestMarketCurrencyAndRefusals(t *testing.T) {
	s := shoptest.Seed(t, shoptest.Context(t), t.Name())
	d := desk(s)
	gb := &retail.Address{Name: "A Buyer", Line1: "1 High Street", City: "London", PostalCode: "N1 1AA", Country: "GB"}
	co, err := d.Open(s.Ctx, s.Org, "agent-1", Draft{Lines: []retail.Line{{VariantID: s.VarA, Quantity: 1}}, Destination: gb})
	if err != nil || co.Currency != "GBP" || co.Totals.Total != 8500 || co.Totals.Tax != 0 {
		t.Fatalf("gb: %+v %v", co, err)
	}
	if _, err := d.Open(s.Ctx, s.Org, "agent-1", Draft{Lines: []retail.Line{{VariantID: s.VarA, Quantity: 1}}}); !errors.Is(err, ErrNeedsDestination) {
		t.Fatalf("no destination: %v", err)
	}
	jp := &retail.Address{Country: "JP"}
	if _, err := d.Open(s.Ctx, s.Org, "agent-1", Draft{Lines: []retail.Line{{VariantID: s.VarA, Quantity: 1}}, Destination: jp}); !errors.Is(err, retail.ErrNoMarket) {
		t.Fatalf("no market: %v", err)
	}
	if _, err := d.Open(s.Ctx, s.Org, "agent-1", Draft{Lines: []retail.Line{{VariantID: s.VarB, Quantity: 6}}, Destination: fr()}); !errors.Is(err, retail.ErrOutOfStock) {
		t.Fatalf("stock: %v", err)
	}
	// A refused change leaves the basket as it was.
	co, err = d.Open(s.Ctx, s.Org, "agent-1", Draft{Lines: []retail.Line{{VariantID: s.VarB, Quantity: 1}}, Destination: fr()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Change(s.Ctx, s.Org, "agent-1", co.ID, Draft{Lines: []retail.Line{{VariantID: s.VarB, Quantity: 9}}}); !errors.Is(err, retail.ErrOutOfStock) {
		t.Fatalf("change: %v", err)
	}
	back, err := d.Read(s.Ctx, s.Org, "agent-1", co.ID)
	if err != nil || back.Lines[0].Quantity != 1 {
		t.Fatalf("after a refused change: %+v %v", back, err)
	}
}
