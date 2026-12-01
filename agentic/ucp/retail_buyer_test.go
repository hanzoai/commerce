// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package ucp

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/hanzoai/commerce/agentic/internal/shoptest"
	"github.com/hanzoai/commerce/models/guestcustomer"
	"github.com/hanzoai/commerce/payment/processor"
)

// grantExpires is the one expiry of the test grant, fixed when the package's
// tests start: a processor's grant does not move its expiry between reads, and the
// claim's payment digest covers it.
var grantExpires = time.Now().Add(time.Hour).Unix()

func liveGrant() *processor.Grant {
	return &processor.Grant{ID: "spt_1", Active: true, Currency: "eur", MaxAmount: 100000, ExpiresAt: grantExpires}
}

func (h *retailHarness) open(t *testing.T, qty int) string {
	t.Helper()
	r := h.req("POST", "/checkout-sessions", map[string]any{"line_items": line(h.a.VarB, int64(qty)), "buyer": buyerJSON, "fulfillment": frDest(h.a.OptEU)}, nthKey(40+qty))
	if r.code != 201 {
		t.Fatalf("create: %d %s", r.code, r.raw)
	}
	return r.checkout().ID
}

// The seller is the store the request's host serves, from the server's own statement of
// the host: headers a caller writes name nobody, and an unknown host is a 404.
func TestRetailSellerIsTheHostNotAHeader(t *testing.T) {
	h := newRetailHarness(t)
	id := h.open(t, 1)
	h.host = "nobody.example"
	for _, hdr := range []map[string]string{
		{"X-Forwarded-Host": h.a.Host}, {"X-Org-Id": h.a.Org.Name}, {"X-Forwarded-Host": h.a.Host, "X-Org-Id": h.a.Org.Name},
	} {
		if w := h.do(call{method: "GET", path: "/checkout-sessions/" + id, header: hdr}); w.Code != 404 {
			t.Fatalf("headers %v: %d %s", hdr, w.Code, w.Body)
		}
	}
	// The caller's own organization is not a store either.
	h.identify = func(*http.Request) (Caller, error) { return Caller{Org: h.a.Org.Name, Subject: "agent-1"}, nil }
	if w := h.do(call{method: "GET", path: "/checkout-sessions/" + id}); w.Code != 404 {
		t.Fatalf("caller org: %d %s", w.Code, w.Body)
	}
}

// A caller bound to nobody (no customer, platform or client) is unauthorized.
func TestRetailNeedsABoundBuyerOrClient(t *testing.T) {
	h := newRetailHarness(t)
	h.identify = func(*http.Request) (Caller, error) { return Caller{Org: h.a.Org.Name}, nil }
	r := h.req("POST", "/checkout-sessions", map[string]any{"line_items": line(h.a.VarB, 1), "fulfillment": frDest("")}, key1)
	if r.code != 401 {
		t.Fatalf("%d %s", r.code, r.raw)
	}
}

// An authenticated customer owns their checkouts whichever agent acts for them, and
// nobody else's customer reaches them; the order is recorded for that customer. A guest
// is bound to the client that opened the checkout and becomes the seller's customer by
// email.
func TestRetailBuyerIsACustomerNotTheCallersOrg(t *testing.T) {
	h := newRetailHarness(t)
	as := func(c Caller) { h.identify = func(*http.Request) (Caller, error) { return c, nil } }

	as(Caller{Org: "agent-org", Subject: "agent-x", Customer: "cust-1"})
	id := h.open(t, 1)
	as(Caller{Org: "other-org", Subject: "agent-y", Customer: "cust-1"})
	if r := h.req("GET", "/checkout-sessions/"+id, nil, ""); r.code != 200 || r.checkout().ID != id {
		t.Fatalf("the customer through another agent: %d %s", r.code, r.raw)
	}
	as(Caller{Org: "agent-org", Subject: "agent-x", Customer: "cust-2"})
	if e := h.req("GET", "/checkout-sessions/"+id, nil, "").errorResponse(); len(e.Messages) != 1 || e.Messages[0].Code != "not_found" {
		t.Fatalf("another customer: %+v", e)
	}
	as(Caller{Org: "agent-org", Subject: "agent-x"})
	if e := h.req("GET", "/checkout-sessions/"+id, nil, "").errorResponse(); len(e.Messages) != 1 || e.Messages[0].Code != "not_found" {
		t.Fatalf("a guest of the same agent: %+v", e)
	}
	as(Caller{Subject: "agent-y", Customer: "cust-1"})
	done := h.req("POST", "/checkout-sessions/"+id+"/complete", payment(sptHandler, "spt_1"), key1).checkout()
	if done.Status != Completed {
		t.Fatalf("complete: %+v", done)
	}
	o, err := h.a.Svc.Get(h.a.Ctx, h.a.Org, done.Order.ID)
	if err != nil || o.UserID != "cust-1" {
		t.Fatalf("order customer %q (%v)", o.UserID, err)
	}

	// A guest: bound to its platform, made a customer by email.
	as(Caller{Platform: "https://platform.example/profile", Subject: "ignored"})
	gid := h.open(t, 2)
	as(Caller{Platform: "https://other-platform.example/profile", Subject: "ignored"})
	if e := h.req("GET", "/checkout-sessions/"+gid, nil, "").errorResponse(); len(e.Messages) != 1 || e.Messages[0].Code != "not_found" {
		t.Fatalf("another platform: %+v", e)
	}
	as(Caller{Platform: "https://platform.example/profile", Subject: "someone-else"})
	gdone := h.req("POST", "/checkout-sessions/"+gid+"/complete", payment(sptHandler, "spt_1"), key2).checkout()
	if gdone.Status != Completed {
		t.Fatalf("guest complete: %+v", gdone)
	}
	go1, _ := h.a.Svc.Get(h.a.Ctx, h.a.Org, gdone.Order.ID)
	if go1.UserID != guestcustomer.ID(h.a.Org.Name, "jane@example.com") {
		t.Fatalf("guest customer: order %q", go1.UserID)
	}
}

// Raw card data is never accepted, whatever else the instrument carries.
func TestRetailRefusesRawCardData(t *testing.T) {
	h := newRetailHarness(t)
	id := h.open(t, 1)
	for i, extra := range []map[string]any{
		{"number": "4242424242424242"}, {"cvc": "123"}, {"card_number": "4242"}, {"expiry": "12/30"},
	} {
		cred := map[string]any{"type": "card", "token": "spt_1"}
		for k, v := range extra {
			cred[k] = v
		}
		body := map[string]any{"payment": map[string]any{"instruments": []any{map[string]any{
			"id": "pi_1", "handler_id": sptHandler, "type": "card", "credential": cred,
		}}}}
		r := h.req("POST", "/checkout-sessions/"+id+"/complete", body, nthKey(60+i))
		if m := r.checkout().Messages; r.code != 200 || len(m) == 0 || m[len(m)-1].Code != "payment_failed" || h.a.Card.Charges() != 0 {
			t.Fatalf("%v: %d %s", extra, r.code, r.raw)
		}
	}
	// On the instrument itself too.
	body := map[string]any{"payment": map[string]any{"instruments": []any{map[string]any{
		"id": "pi_1", "handler_id": sptHandler, "type": "card", "cvv": "123", "credential": map[string]any{"type": "card", "token": "spt_1"},
	}}}}
	if r := h.req("POST", "/checkout-sessions/"+id+"/complete", body, nthKey(70)); h.a.Card.Charges() != 0 || r.checkout().Status == Completed {
		t.Fatalf("an instrument with a cvv: %d %s", r.code, r.raw)
	}
}

// A shared payment token is held to its grant on the seller's own processor before
// anything is charged; a good one pays once.
func TestRetailTokenGrantIsCheckedBeforeCharging(t *testing.T) {
	for name, tc := range map[string]struct {
		g       *processor.Grant
		err     error
		message string
	}{
		"another seller's token": {err: &processor.Answer{Err: errors.New("not found")}, message: "mandate_wrong_merchant"},
		"expired": {g: func() *processor.Grant {
			g := liveGrant()
			g.ExpiresAt = time.Now().Add(-time.Minute).Unix()
			return g
		}(), message: "mandate_expired"},
		"another currency": {g: func() *processor.Grant { g := liveGrant(); g.Currency = "usd"; return g }(), message: "mandate_currency"},
		"not enough room":  {g: func() *processor.Grant { g := liveGrant(); g.MaxAmount = 3699; return g }(), message: "mandate_amount"},
		"revoked":          {g: func() *processor.Grant { g := liveGrant(); g.Active, g.Why = false, "revoked"; return g }(), message: "mandate_revoked"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newRetailHarness(t)
			id := h.open(t, 1)
			h.a.Card.SetGrant(tc.g, tc.err)
			r := h.req("POST", "/checkout-sessions/"+id+"/complete", payment(sptHandler, "spt_1"), key1)
			m := r.checkout().Messages
			if r.code != 200 || len(m) == 0 || h.a.Card.Charges() != 0 || len(h.a.Card.Taken) != 0 {
				t.Fatalf("%d %s (%d charges)", r.code, r.raw, h.a.Card.Charges())
			}
			if got := m[len(m)-1]; got.Code != "payment_failed" && got.Code != "totals_changed" {
				t.Fatalf("message = %+v", got)
			}
		})
	}
	h := newRetailHarness(t)
	id := h.open(t, 1)
	r := h.req("POST", "/checkout-sessions/"+id+"/complete", payment(sptHandler, "spt_1"), key1)
	if done := r.checkout(); done.Status != Completed || len(h.a.Card.Taken) != 1 || h.a.Card.Authorized() != 1 {
		t.Fatalf("a good token: %d %s", r.code, r.raw)
	}
}

// A seller whose processor the retail core does not sell through (PayPal) advertises no
// payment handler, and a completion that reaches it is refused unrecoverably with
// nothing charged.
func TestRetailDoesNotAdvertiseWhatTheProcessorCannotTake(t *testing.T) {
	h := newRetailHarness(t)
	id := h.open(t, 1)
	if hs := h.req("GET", "/checkout-sessions/"+id, nil, "").checkout().UCP.PaymentHandlers; len(hs) == 0 {
		t.Fatalf("a card seller advertises no handler: %+v", hs)
	}
	h.a.Svc.Processor = shoptest.Bare(h.a.Card, processor.PayPal)
	c := h.req("GET", "/checkout-sessions/"+id, nil, "").checkout()
	if len(c.UCP.PaymentHandlers) != 0 {
		t.Fatalf("a PayPal seller advertises %+v", c.UCP.PaymentHandlers)
	}
	r := h.req("POST", "/checkout-sessions/"+id+"/complete", payment(sptHandler, "spt_1"), key1)
	m := r.checkout().Messages
	if r.code != 200 || len(m) == 0 || m[len(m)-1].Code != "payment_failed" || m[len(m)-1].Severity != Unrecoverable || h.a.Card.Charges() != 0 {
		t.Fatalf("complete on PayPal: %d %s", r.code, r.raw)
	}
}
