// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package basket

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/hanzoai/commerce/agentic/internal/shoptest"
	"github.com/hanzoai/commerce/checkout/retail"
	"github.com/hanzoai/commerce/models/order"
	"github.com/hanzoai/commerce/models/retailsession"
	"github.com/hanzoai/commerce/payment/processor"
)

func spt(t *testing.T, s *shoptest.Shop, d *Desk) Payment {
	t.Helper()
	m, err := d.TokenMandate(s.Ctx, s.Org, s.Host, "spt_1")
	if err != nil {
		t.Fatal(err)
	}
	return Payment{Token: "spt_1", Host: s.Host, Mandate: m}
}

func liveToken() *processor.Grant {
	return &processor.Grant{ID: "spt_1", Active: true, Currency: "eur", MaxAmount: 3700, ExpiresAt: noon.Add(time.Hour).Unix()}
}

// markPending undoes the end of a completion, as if the process died after the charge
// and before it was written: the session is pending again under its key.
func markPending(t *testing.T, d *Desk, s *shoptest.Shop, id string, pay Payment) {
	t.Helper()
	_, db, err := d.service(s.Ctx, s.Org)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := retailsession.Change(db, id, func(x *retailsession.Session) bool {
		x.Status, x.OrderID, x.Pay = retailsession.Pending, "", digestOf(pay)
		return true
	}); err != nil || !ok {
		t.Fatalf("undo: %v %v", ok, err)
	}
}

// claimOnly claims a completion under key as Complete does and goes no further: no order,
// nothing asked of the processor, as if the process died between the claim and the charge.
func claimOnly(t *testing.T, d *Desk, s *shoptest.Shop, id, key string, pay Payment) {
	t.Helper()
	_, db, err := d.service(s.Ctx, s.Org)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := retailsession.Change(db, id, func(x *retailsession.Session) bool {
		x.Status, x.Claim, x.Pay, x.Failure = retailsession.Pending, key, digestOf(pay), ""
		x.Attempt++
		return true
	}); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
}

// A completion whose charge was taken and whose answer was lost resumes to its order
// even though the token it paid with is spent by now: a one-time shared payment token
// is deactivated once used, and tokens expire fast. The resume asks the order core
// whether this attempt already authorized, and if it did, drives it on the same key
// (nothing is charged again) instead of holding a used-up token to its allowance.
func TestResumeAfterTheChargeSkipsTheSpentGrant(t *testing.T) {
	for name, spend := range map[string]func(*shoptest.Shop, *Desk){
		"consumed": func(s *shoptest.Shop, _ *Desk) {
			g := liveToken()
			g.Active, g.Why, g.Captured = false, "consumed", 3700
			s.Card.SetGrant(g, nil)
		},
		"expired": func(s *shoptest.Shop, d *Desk) { d.Now = func() time.Time { return noon.Add(2 * time.Hour) } },
	} {
		t.Run(name, func(t *testing.T) {
			s, d, co := mandateRig(t)
			s.Card.SetGrant(liveToken(), nil)
			paid, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", spt(t, s, d))
			if err != nil || len(s.Card.Taken) != 1 {
				t.Fatalf("complete: %+v %v", paid, err)
			}
			markPending(t, d, s, co.ID, spt(t, s, d))
			spend(s, d)
			// The retry presents the same token; its grant is read again, spent.
			g, _ := s.Card.Grant(s.Ctx, "spt_1")
			retry := Payment{Token: "spt_1", Host: s.Host, Mandate: &Mandate{Merchant: s.Host, Grant: g}}
			got, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", retry)
			if err != nil || got.Status != retailsession.Complete || got.OrderID != paid.OrderID {
				t.Fatalf("resume: %+v %v", got, err)
			}
			if len(s.Card.Taken) != 1 || s.Card.Authorized() != 1 {
				t.Fatalf("captured %v, authorized %d: charged again", s.Card.Taken, s.Card.Authorized())
			}
		})
	}
}

// An authorization whose answer was lost has used the token at the processor, though the
// retail core recorded nothing. The resume (same key, same payment) must not be refused
// because the grant it consumed is spent or has no room left: only the merchant is held,
// the order is driven on under the same processor idempotency key, and the processor
// replays its own authorization. Refused here, it would be refused for ever (every answer
// under 500 is a final one in the protocol's idempotency store) with the stock reserved.
func TestResumeAfterALostAuthorizeAnswerCompletesOnce(t *testing.T) {
	for name, spend := range map[string]func(*shoptest.Shop, *Desk){
		"consumed": func(s *shoptest.Shop, _ *Desk) {
			g := liveToken()
			g.Active, g.Why, g.Captured = false, "consumed", 3700
			s.Card.SetGrant(g, nil)
		},
		"no room left": func(s *shoptest.Shop, _ *Desk) {
			g := liveToken()
			g.Captured = 100
			s.Card.SetGrant(g, nil)
		},
		"expired": func(s *shoptest.Shop, d *Desk) { d.Now = func() time.Time { return noon.Add(2 * time.Hour) } },
	} {
		t.Run(name, func(t *testing.T) {
			s, d, co := mandateRig(t)
			s.Card.SetGrant(liveToken(), nil)
			s.Card.SetMode("lost")
			if _, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", spt(t, s, d)); !errors.Is(err, retail.ErrPaymentUnknown) {
				t.Fatalf("lost: %v", err)
			}
			if s.Card.Authorized() != 1 {
				t.Fatalf("the processor holds %d authorizations", s.Card.Authorized())
			}
			s.Card.SetMode("")
			spend(s, d)
			g, _ := s.Card.Grant(s.Ctx, "spt_1")
			retry := Payment{Token: "spt_1", Host: s.Host, Mandate: &Mandate{Merchant: s.Host, Grant: g}}
			got, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", retry)
			if err != nil || got.Status != retailsession.Complete {
				t.Fatalf("resume: %+v %v", got, err)
			}
			if s.Card.Authorized() != 1 || len(s.Card.Taken) != 1 || s.Card.Taken[0] != 3700 {
				t.Fatalf("authorized %d, captured %v: not exactly once", s.Card.Authorized(), s.Card.Taken)
			}
			if k := s.Card.Auths[0].IdempotencyKey; s.Card.Auths[len(s.Card.Auths)-1].IdempotencyKey != k {
				t.Fatal("the processor idempotency key moved across the resume")
			}
		})
	}
}

// A resume is still held to the merchant: a mandate that names another one is refused
// even on an attempt that may have authorized.
func TestResumeIsStillHeldToTheMerchant(t *testing.T) {
	s, d, co := mandateRig(t)
	s.Card.SetGrant(liveToken(), nil)
	s.Card.SetMode("lost")
	if _, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", spt(t, s, d)); !errors.Is(err, retail.ErrPaymentUnknown) {
		t.Fatalf("lost: %v", err)
	}
	s.Card.SetMode("")
	retry := spt(t, s, d)
	retry.Mandate.Merchant = "someone-else.example"
	// The claim's digest covers the mandate's merchant, so a resume naming another one
	// is another payment for this checkout: refused before the mandate is read.
	if _, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", retry); !errors.Is(err, ErrConflict) {
		t.Fatalf("another merchant on a resume: %v, want ErrConflict", err)
	}
	if len(s.Card.Taken) != 0 {
		t.Fatal("charged")
	}
}

// A grant that cannot be read now is not "another merchant's": the token's own refusal
// (an Answer) is, any other failure is the processor not answering, which is retryable.
func TestTokenMandateTellsAnAbsentGrantFromAnUnreadableOne(t *testing.T) {
	s, d, _ := mandateRig(t)
	s.Card.SetGrant(nil, &processor.Answer{Err: errors.New("no such token")})
	var me *MandateError
	if _, err := d.TokenMandate(s.Ctx, s.Org, s.Host, "spt_1"); !errors.As(err, &me) || me.Code != MandateWrongMerchant {
		t.Fatalf("a token the processor refused: %v", err)
	}
	s.Card.SetGrant(nil, errors.New("connection reset"))
	m, err := d.TokenMandate(s.Ctx, s.Org, s.Host, "spt_1")
	if m != nil || err == nil || errors.As(err, &me) || !errors.Is(err, retail.ErrPaymentUnknown) {
		t.Fatalf("a failed read: %v %v", m, err)
	}
}

// On a resume an exact mandate is held to what was claimed, not to what the basket would
// price at now: a price that moved meanwhile does not make the mandate stop matching, and
// the order that was created at the claimed total is the one that is paid.
func TestResumeHoldsTheMandateToTheClaimedTotal(t *testing.T) {
	s, d, co := mandateRig(t)
	s.Card.SetMode("down")
	pay := Payment{Token: "tok_ok", Host: s.Host, Mandate: cartMandate(s)}
	if _, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", pay); !errors.Is(err, retail.ErrPaymentUnknown) {
		t.Fatalf("down: %v", err)
	}
	s.Card.SetMode("")
	movePrice(t, s, 3000)
	got, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", pay)
	if err != nil || got.Status != retailsession.Complete || len(s.Card.Taken) != 1 || s.Card.Taken[0] != 3700 {
		t.Fatalf("resume after the price moved: %+v %v captured=%v", got, err, s.Card.Taken)
	}
}

// interrupted places the basket's order and stops before the processor is asked: the
// first attempt is made with the processor down and the order's record of having asked it
// is then cleared, as if the process had died between reserving the stock and writing
// that record. The order exists, holds its stock at the claimed total, and nothing was
// authorized. It returns the order's id.
func interrupted(t *testing.T, d *Desk, s *shoptest.Shop, id, key string, pay Payment) string {
	t.Helper()
	s.Card.SetMode("down")
	if _, err := d.Complete(s.Ctx, s.Org, "agent-1", id, key, pay); !errors.Is(err, retail.ErrPaymentUnknown) {
		t.Fatalf("interrupted: %v", err)
	}
	s.Card.SetMode("")
	o, err := s.Svc.Attempt(s.Ctx, s.Org, id+"/1")
	if err != nil || o == nil || o.PaymentAttemptedAt.IsZero() {
		t.Fatalf("attempt: %+v %v", o, err)
	}
	row := order.New(s.DB)
	if err := row.GetById(o.ID); err != nil {
		t.Fatal(err)
	}
	var st map[string]any
	if err := json.Unmarshal([]byte(row.Metadata["retail"].(string)), &st); err != nil {
		t.Fatal(err)
	}
	delete(st, "authAskedAt")
	b, _ := json.Marshal(st)
	row.Metadata["retail"] = string(b)
	if err := row.Update(); err != nil {
		t.Fatal(err)
	}
	s.Card.Auths = nil
	if o, err := s.Svc.Attempt(s.Ctx, s.Org, id+"/1"); err != nil || o == nil || !o.PaymentAttemptedAt.IsZero() {
		t.Fatalf("the order still says it was asked: %+v %v", o, err)
	}
	if _, reserved := s.Stock(s.ItemB); reserved != 1 {
		t.Fatalf("reserved = %d before the resume", reserved)
	}
	return o.ID
}

// A resume that the processor cannot have heard of (the claim was made and nothing was
// asked of it) is held to the mandate as a new completion is held, but to the basket the
// claim recorded, not to a fresh quote: expiry now, revocation and room against the
// claimed total. A refusal ends the completion for good, Failed, with nothing charged
// and the stock given back, and the basket can be paid again under another key. Only a
// resume that may already have authorized is relaxed
// (TestResumeAfterALostAuthorizeAnswerCompletesOnce).
func TestResumeBeforeAnyAuthorizeIsHeldInFull(t *testing.T) {
	// refused checks what a refused never-asked resume leaves behind.
	refused := func(t *testing.T, d *Desk, s *shoptest.Shop, id string, pay Payment, got *Checkout, err error, code string) {
		t.Helper()
		var me *MandateError
		if !errors.As(err, &me) || me.Code != code {
			t.Fatalf("resume: %v; want %s", err, code)
		}
		if got == nil || got.Status != retailsession.Failed || got.Failure != code {
			t.Fatalf("the refused resume left %+v; want Failed with %s", got, code)
		}
		if s.Card.Charges() != 0 || len(s.Card.Taken) != 0 {
			t.Fatal("charged on a refused mandate")
		}
		// The same key is answered with the same refusal, and charges nothing.
		again, err := d.Complete(s.Ctx, s.Org, "agent-1", id, "k1", pay)
		if !errors.As(err, &me) || me.Code != code || again == nil || again.Status != retailsession.Failed {
			t.Fatalf("the same key again: %+v %v", again, err)
		}
		// Another key pays, with a payment that holds.
		d.Now = func() time.Time { return noon }
		paid, err := d.Complete(s.Ctx, s.Org, "agent-1", id, "k2", Payment{Token: "tok_ok", Host: s.Host})
		if err != nil || paid.Status != retailsession.Complete || len(s.Card.Taken) != 1 || s.Card.Taken[0] != 3700 {
			t.Fatalf("another key: %+v %v captured=%v", paid, err, s.Card.Taken)
		}
	}
	t.Run("expired cart mandate", func(t *testing.T) {
		s, d, co := mandateRig(t)
		pay := Payment{Token: "tok_ok", Host: s.Host, Mandate: cartMandate(s)}
		claimOnly(t, d, s, co.ID, "k1", pay)
		d.Now = func() time.Time { return noon.Add(2 * time.Hour) }
		got, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", pay)
		refused(t, d, s, co.ID, pay, got, err, MandateExpired)
	})
	t.Run("revoked grant", func(t *testing.T) {
		s, d, co := mandateRig(t)
		s.Card.SetGrant(liveToken(), nil)
		pay := spt(t, s, d)
		claimOnly(t, d, s, co.ID, "k1", pay)
		g := liveToken()
		g.Active, g.Why = false, "revoked"
		s.Card.SetGrant(g, nil)
		retry := Payment{Token: "spt_1", Host: s.Host, Mandate: &Mandate{Merchant: s.Host, Grant: g}}
		got, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", retry)
		refused(t, d, s, co.ID, retry, got, err, MandateRevoked)
	})
	t.Run("order held, never asked, price moved", func(t *testing.T) {
		s, d, co := mandateRig(t)
		pay := Payment{Token: "tok_ok", Host: s.Host, Mandate: cartMandate(s)}
		interrupted(t, d, s, co.ID, "k1", pay)
		movePrice(t, s, 3000)
		got, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", pay)
		if err != nil || got.Status != retailsession.Complete || got.Totals.Total != 3700 {
			t.Fatalf("resume after the price moved: %+v %v", got, err)
		}
		if s.Card.Charges() != 1 || len(s.Card.Taken) != 1 || s.Card.Taken[0] != 3700 {
			t.Fatalf("authorized %d, captured %v: not the claimed total, once", s.Card.Charges(), s.Card.Taken)
		}
	})
	t.Run("order held, never asked, mandate expired", func(t *testing.T) {
		s, d, co := mandateRig(t)
		pay := Payment{Token: "tok_ok", Host: s.Host, Mandate: cartMandate(s)}
		orderID := interrupted(t, d, s, co.ID, "k1", pay)
		d.Now = func() time.Time { return noon.Add(2 * time.Hour) }
		got, err := d.Complete(s.Ctx, s.Org, "agent-1", co.ID, "k1", pay)
		// The order is cancelled and its stock is back on the shelf.
		o, oerr := s.Svc.Get(s.Ctx, s.Org, orderID)
		if oerr != nil || o.Status != retail.StatusCancelled {
			t.Fatalf("order = %+v %v; want cancelled", o, oerr)
		}
		if _, reserved := s.Stock(s.ItemB); reserved != 0 {
			t.Fatalf("reserved = %d after the refusal: the stock is held for good", reserved)
		}
		refused(t, d, s, co.ID, pay, got, err, MandateExpired)
	})
}

// The expiry of a resume that may already have authorized is read at the time the
// processor was first asked, not now: a mandate good then is good for the resume, one that
// had already expired is not.
func TestAttemptedResumeReadsExpiryAtTheAttempt(t *testing.T) {
	s, d, _ := mandateRig(t)
	good := cartMandate(s)
	if err := d.CheckAttempted(s.Host, good, noon.Add(30*time.Minute)); err != nil {
		t.Fatalf("good at the attempt: %v", err)
	}
	var me *MandateError
	if err := d.CheckAttempted(s.Host, good, noon.Add(time.Hour)); !errors.As(err, &me) || me.Code != MandateExpired {
		t.Fatalf("expired at the attempt: %v", err)
	}
	g := &Mandate{Merchant: s.Host, Grant: liveToken()}
	if err := d.CheckAttempted(s.Host, g, noon); err != nil {
		t.Fatalf("a grant good at the attempt: %v", err)
	}
	if err := d.CheckAttempted(s.Host, g, noon.Add(2*time.Hour)); !errors.As(err, &me) || me.Code != MandateExpired {
		t.Fatalf("a grant expired at the attempt: %v", err)
	}
	if err := d.CheckAttempted(s.Host, nil, noon); err != nil {
		t.Fatalf("no mandate: %v", err)
	}
}
