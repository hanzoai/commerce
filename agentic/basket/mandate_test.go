// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package basket

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hanzoai/commerce/agentic/internal/shoptest"
	"github.com/hanzoai/commerce/checkout/retail"
	"github.com/hanzoai/commerce/models/guestcustomer"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/retailsession"
	"github.com/hanzoai/commerce/models/user"
	"github.com/hanzoai/commerce/payment/processor"
	"github.com/hanzoai/commerce/types/website"
)

var noon = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// mandateRig is a one-line basket of the mirror cap (EUR 25.00 + 12.00 shipping =
// 3700) and a desk and an order core whose clock is noon. The core's clock is the time an
// attempt is recorded at; the desk's moves in tests to be "later".
func mandateRig(t *testing.T) (*shoptest.Shop, *Desk, *Checkout) {
	t.Helper()
	s := shoptest.Seed(t, shoptest.Context(t), t.Name())
	d := desk(s)
	d.Now = func() time.Time { return noon }
	s.Svc.Now = func() time.Time { return noon }
	return s, d, open(t, s, d, 1)
}

func cartMandate(s *shoptest.Shop) *Mandate {
	return &Mandate{
		Merchant: s.Host, Currency: "eur", Amount: 3700, ExpiresAt: noon.Add(time.Hour),
		Lines: []MandateLine{{ID: s.VarB, Quantity: 1}},
	}
}

// A payment is held to its mandate before anything is charged: the merchant is the
// canonical host the seller was verified at, the items are the basket's exactly, the
// amount and currency are the total about to be charged, and it has not expired. Each
// refusal charges nothing and leaves the basket open for the right payment.
func TestMandateIsCheckedBeforeCharging(t *testing.T) {
	s, d, co := mandateRig(t)
	// An organization can write any website it likes: that is no merchant.
	s.Org.Websites = append(s.Org.Websites, website.Website{Url: "https://shop-a.example.com"})
	for _, tc := range []struct {
		name string
		edit func(*Mandate)
		code string
	}{
		{"another merchant", func(m *Mandate) { m.Merchant = "someone-else.example" }, MandateWrongMerchant},
		{"the organization's name", func(m *Mandate) { m.Merchant = s.Org.Name }, MandateWrongMerchant},
		{"a host the organization claims for itself", func(m *Mandate) { m.Merchant = "shop-a.example.com" }, MandateWrongMerchant},
		{"no merchant", func(m *Mandate) { m.Merchant = "" }, MandateWrongMerchant},
		{"an extra item", func(m *Mandate) { m.Lines = append(m.Lines, MandateLine{ID: s.VarA, Quantity: 1}) }, MandateItems},
		{"a missing item", func(m *Mandate) { m.Lines = []MandateLine{} }, MandateItems},
		{"no items at all", func(m *Mandate) { m.Lines = nil }, MandateItems},
		{"another item", func(m *Mandate) { m.Lines = []MandateLine{{ID: s.VarA, Quantity: 1}} }, MandateItems},
		{"another quantity", func(m *Mandate) { m.Lines[0].Quantity = 2 }, MandateItems},
		{"one cent more", func(m *Mandate) { m.Amount = 3701 }, MandateAmount},
		{"one cent less", func(m *Mandate) { m.Amount = 3699 }, MandateAmount},
		{"another currency", func(m *Mandate) { m.Currency = "gbp" }, MandateCurrency},
		{"expired", func(m *Mandate) { m.ExpiresAt = noon.Add(-time.Second) }, MandateExpired},
		{"expiring this instant", func(m *Mandate) { m.ExpiresAt = noon }, MandateExpired},
	} {
		m := cartMandate(s)
		tc.edit(m)
		got, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k-"+tc.name, Payment{Token: "tok_ok", Host: s.Host, Mandate: m})
		var me *MandateError
		if !errors.As(err, &me) || me.Code != tc.code || got == nil || got.Status != retailsession.Open {
			t.Errorf("%s: %+v %v; want %s and an open basket", tc.name, got, err, tc.code)
		}
		if s.Card.Charges() != 0 || len(s.Card.Taken) != 0 {
			t.Fatalf("%s: charged", tc.name)
		}
	}
	// The host is compared canonically, as the protocol layer states it.
	m := cartMandate(s)
	m.Merchant = strings.ToUpper(s.Host)
	paid, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k-valid", Payment{Token: "tok_ok", Host: s.Host, Mandate: m})
	if err != nil || paid.Status != retailsession.Complete || len(s.Card.Taken) != 1 || s.Card.Taken[0] != 3700 || s.Card.Authorized() != 1 {
		t.Fatalf("valid: %+v %v captured=%v", paid, err, s.Card.Taken)
	}
}

// The mandate is held to the clock on the resume of a completion too: a completion
// whose outcome was lost resumes only while the mandate it was claimed under is still
// good, presents the same mandate, and charges nothing otherwise: one that was never
// asked of the processor and finds its mandate expired is ended, not left pending.
func TestMandateIsCheckedAgainOnResume(t *testing.T) {
	s, d, co := mandateRig(t)
	pay := Payment{Token: "tok_ok", Host: s.Host, Mandate: cartMandate(s)}
	// Claimed under k1; the processor was never asked.
	claimOnly(t, d, s, co.ID, "k1", pay)

	// Another mandate under the same key is another payment.
	other := pay
	other.Mandate = cartMandate(s)
	other.Mandate.ExpiresAt = noon.Add(2 * time.Hour)
	if _, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", other); !errors.Is(err, ErrConflict) {
		t.Fatalf("another mandate: %v", err)
	}
	// Time passes beyond the mandate's expiry between the attempt and the resume.
	d.Now = func() time.Time { return noon.Add(2 * time.Hour) }
	got, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", pay)
	var me *MandateError
	if !errors.As(err, &me) || me.Code != MandateExpired || got == nil {
		t.Fatalf("resume after expiry: %+v %v", got, err)
	}
	if len(s.Card.Taken) != 0 {
		t.Fatal("charged on an expired mandate")
	}
	// The refusal ended that completion: the processor was never asked, so nothing is
	// owed and nothing is left pending. The same key answers the same refusal; another
	// key, with the mandate good, pays once.
	d.Now = func() time.Time { return noon }
	if again, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", pay); !errors.As(err, &me) || me.Code != MandateExpired || again == nil || again.Status != retailsession.Failed {
		t.Fatalf("the same key after the refusal: %+v %v", again, err)
	}
	paid, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k2", pay)
	if err != nil || paid.Status != retailsession.Complete || len(s.Card.Taken) != 1 {
		t.Fatalf("another key: %+v %v", paid, err)
	}
}

// A shared payment token is read from the seller's own processor, the one the order
// is charged through: another seller's token is not found, and the allowance, its
// currency and its expiry are held with the billing path's rule.
func TestSharedPaymentTokenIsHeldToItsGrant(t *testing.T) {
	s, d, co := mandateRig(t)
	live := func() *processor.Grant {
		return &processor.Grant{ID: "spt_1", Active: true, Currency: "eur", MaxAmount: 5000, ExpiresAt: noon.Add(time.Hour).Unix()}
	}
	use := func(g *processor.Grant, gerr error) error {
		s.Card.SetGrant(g, gerr)
		m, err := d.TokenMandate(s.Ctx, s.Org, s.Host, "spt_1")
		if err != nil {
			return err
		}
		return d.CheckMandate(s.Host, co, m)
	}
	if err := use(live(), nil); err != nil {
		t.Fatalf("a live grant: %v", err)
	}
	for name, tc := range map[string]struct {
		g    *processor.Grant
		err  error
		code string
	}{
		"another seller's token": {nil, &processor.Answer{Err: errors.New("not found")}, MandateWrongMerchant},
		"revoked":                {func() *processor.Grant { g := live(); g.Active, g.Why = false, "revoked"; return g }(), nil, MandateRevoked},
		"expired":                {func() *processor.Grant { g := live(); g.ExpiresAt = noon.Add(-time.Minute).Unix(); return g }(), nil, MandateExpired},
		"another currency":       {func() *processor.Grant { g := live(); g.Currency = "usd"; return g }(), nil, MandateCurrency},
		"over what is left":      {func() *processor.Grant { g := live(); g.Captured = 1400; return g }(), nil, MandateAmount},
	} {
		var me *MandateError
		if err := use(tc.g, tc.err); !errors.As(err, &me) || me.Code != tc.code {
			t.Errorf("%s: %v; want %s", name, err, tc.code)
		}
	}
	// A grant already used by this very charge does not block it: only the merchant is held.
	g := live()
	g.Active, g.Captured = false, 4000
	s.Card.SetGrant(g, nil)
	m, _ := d.TokenMandate(s.Ctx, s.Org, s.Host, "spt_1")
	if err := d.CheckAttempted(s.Host, m, noon); err != nil {
		t.Fatalf("an attempt that already authorized: %v", err)
	}
	m.Merchant = "someone-else.example"
	if err := d.CheckAttempted(s.Host, m, noon); err == nil {
		t.Fatal("another merchant passed on an attempt that already authorized")
	}
}

// A seller whose processor cannot read grants cannot take a shared payment token: it is
// refused, never charged unchecked. The grant is read from the very processor the order
// is charged through, so the two cannot be different accounts.
func TestTokenWithNoGrantReaderIsRefused(t *testing.T) {
	s := shoptest.Seed(t, shoptest.Context(t), t.Name())
	plain := &retail.Service{Processor: struct{ processor.PaymentProcessor }{s.Card}}
	d := &Desk{Retail: func(context.Context, *organization.Organization) (*retail.Service, error) { return plain, nil }}
	var me *MandateError
	if m, err := d.TokenMandate(s.Ctx, s.Org, s.Host, "spt_1"); m != nil || !errors.As(err, &me) || me.Code != MandateUnavailable {
		t.Fatalf("a processor that reads no grants: %+v %v", m, err)
	}
	// The same seller with a processor that does read them.
	s.Card.SetGrant(&processor.Grant{ID: "spt_1", Active: true}, nil)
	d2 := desk(s)
	if m, err := d2.TokenMandate(s.Ctx, s.Org, s.Host, "spt_1"); err != nil || m == nil || m.Merchant != s.Host {
		t.Fatalf("a processor that does: %+v %v", m, err)
	}
}

// The order is recorded for a customer of the seller: a guest by email, made on the
// first purchase and found on the next, in a record of its own; an authenticated buyer by
// principal. A registered user with the same email is left untouched, and the order
// never goes to it.
func TestTheOrderIsRecordedForTheBuyerAsACustomer(t *testing.T) {
	s := shoptest.Seed(t, shoptest.Context(t), t.Name())
	d := desk(s)
	reg := user.New(s.DB)
	reg.Email, reg.FirstName, reg.LastName = "buyer@example.com", "Registered", "Account"
	if err := reg.Create(); err != nil {
		t.Fatal(err)
	}
	regID := reg.Id()

	one, two := open(t, s, d, 1), open(t, s, d, 1)
	a, err := d.Complete(s.Ctx, s.Org, "agent-1", one.ID, "k1", Payment{Token: "tok_ok"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := d.Complete(s.Ctx, s.Org, "agent-1", two.ID, "k2", Payment{Token: "tok_ok"})
	if err != nil {
		t.Fatal(err)
	}
	if a.Order.UserID != guestcustomer.ID(s.Org.Name, "Buyer@Example.com") || a.Order.UserID != b.Order.UserID || a.Order.UserID == regID {
		t.Fatalf("orders for %q and %q (the account is %q)", a.Order.UserID, b.Order.UserID, regID)
	}
	u := user.New(s.DB)
	if err := u.GetByEmail("buyer@example.com"); err != nil || u.Id() != regID || u.FirstName != "Registered" {
		t.Fatalf("the registered user was touched: %+v %v", u, err)
	}
	var guests []*guestcustomer.Guest
	if _, err := guestcustomer.Query(s.DB).GetAll(&guests); err != nil || len(guests) != 1 {
		t.Fatalf("guest records: %d %v", len(guests), err)
	}
	three := open(t, s, d, 1)
	c, err := d.Complete(s.Ctx, s.Org, "agent-1", three.ID, "k3", Payment{Token: "tok_ok", UserID: "principal-7"})
	if err != nil || c.Order.UserID != "principal-7" {
		t.Fatalf("authenticated: %+v %v", c, err)
	}
	// A guest with no email cannot buy.
	opt := s.OptEU
	bare, err := d.Open(s.Ctx, s.Org, "agent-1", Draft{Lines: []retail.Line{{VariantID: s.VarB, Quantity: 1}}, Destination: fr(), OptionID: &opt})
	if err != nil {
		t.Fatal(err)
	}
	var inc *Incomplete
	if _, err := d.Complete(s.Ctx, s.Org, "agent-1", bare.ID, "k4", Payment{Token: "tok_ok"}); !errors.As(err, &inc) {
		t.Fatalf("a guest without an email: %v", err)
	}
	if _, err := d.Complete(s.Ctx, s.Org, "agent-1", bare.ID, "k5", Payment{}); err == nil {
		t.Fatal("completed with no payment token")
	}
}

// Guests buying at once with one email make one record.
func TestConcurrentGuestsMakeOneRecord(t *testing.T) {
	s := shoptest.Seed(t, shoptest.Context(t), t.Name())
	var wg sync.WaitGroup
	ids := make([]string, 12)
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ids[i], _ = customerOf(s.DB, s.Org.Name, Buyer{Email: " Same@Example.com ", Name: "A Guest"})
		}()
	}
	wg.Wait()
	for _, id := range ids {
		if id == "" || id != ids[0] {
			t.Fatalf("ids = %v", ids)
		}
	}
	var guests []*guestcustomer.Guest
	if _, err := guestcustomer.Query(s.DB).GetAll(&guests); err != nil || len(guests) != 1 {
		t.Fatalf("guest records: %d %v", len(guests), err)
	}
}

// The same email is a different guest at every seller, and the same one at one seller.
func TestGuestIDIsSaltedBySeller(t *testing.T) {
	a, b := guestcustomer.ID("seller-a", "Same@Example.com"), guestcustomer.ID("seller-b", " same@example.com ")
	if a == b {
		t.Fatal("one id at two sellers")
	}
	if a != guestcustomer.ID("SELLER-A", "same@example.com") {
		t.Fatal("one seller, one email, two ids")
	}
	if strings.Contains(a, "same@example.com") {
		t.Fatalf("the id carries the address: %s", a)
	}
}
