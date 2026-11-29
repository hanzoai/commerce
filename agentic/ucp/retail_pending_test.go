// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package ucp

import (
	"errors"
	"testing"
)

// A card that does not answer is a 503; the same key sent again once the card is back
// finishes the same completion: one authorization, one capture, a completed checkout.
// The checkout reads complete_in_progress meanwhile, and the server must still hand a
// same-key retry to the backend; another key is in_progress.
func TestRetailPendingCompletionIsFinishedByTheSameKey(t *testing.T) {
	h := newRetailHarness(t)
	s := h.a
	id := h.req("POST", "/checkout-sessions", map[string]any{"line_items": line(s.VarB, 2), "buyer": buyerJSON, "fulfillment": frDest(s.OptEU)}, key1).checkout().ID

	s.Card.SetMode("down")
	r := h.req("POST", "/checkout-sessions/"+id+"/complete", payment(sptHandler, "spt_1"), key2)
	if r.code != 503 {
		t.Fatalf("card down: %d %s", r.code, r.raw)
	}
	if c := h.req("GET", "/checkout-sessions/"+id, nil, "").checkout(); c.Status != CompleteInProgress {
		t.Fatalf("while pending: %s", c.Status)
	}
	// Another key meets the completion under way.
	r = h.req("POST", "/checkout-sessions/"+id+"/complete", payment(sptHandler, "spt_1"), key3)
	if m := r.checkout().Messages; r.code != 200 || len(m) == 0 || m[len(m)-1].Code != "in_progress" {
		t.Fatalf("another key: %d %s", r.code, r.raw)
	}
	s.Card.SetMode("")
	r = h.req("POST", "/checkout-sessions/"+id+"/complete", payment(sptHandler, "spt_1"), key2)
	if c := r.checkout(); r.code != 200 || c.Status != Completed || c.Order == nil {
		t.Fatalf("retry on the same key: %d %s", r.code, r.raw)
	}
	if s.Card.Authorized() != 1 || len(s.Card.Taken) != 1 || s.Card.Taken[0] != 6200 {
		t.Fatalf("authorized %d, captured %v", s.Card.Authorized(), s.Card.Taken)
	}
}

// A completion refused while the checkout is pending or complete reports the checkout as
// it is: complete_in_progress or completed, never incomplete.
func TestRetailRefusalReportsTheCheckoutsRealStatus(t *testing.T) {
	// An instrument with a security code is refused by the backend before anything else.
	rawCvv := map[string]any{"payment": map[string]any{"instruments": []any{map[string]any{
		"id": "pi_1", "handler_id": sptHandler, "type": "card", "cvv": "123", "credential": map[string]any{"type": "card", "token": "spt_1"},
	}}}}
	h := newRetailHarness(t)
	s := h.a
	id := h.req("POST", "/checkout-sessions", map[string]any{"line_items": line(s.VarB, 2), "buyer": buyerJSON, "fulfillment": frDest(s.OptEU)}, key1).checkout().ID
	s.Card.SetMode("down")
	if r := h.req("POST", "/checkout-sessions/"+id+"/complete", payment(sptHandler, "spt_1"), key2); r.code != 503 {
		t.Fatalf("card down: %d %s", r.code, r.raw)
	}
	s.Card.SetMode("")
	// Pending: a refused completion, and the checkout is in progress.
	r := h.req("POST", "/checkout-sessions/"+id+"/complete", rawCvv, key3)
	if c := r.checkout(); r.code != 200 || c.Status != CompleteInProgress {
		t.Fatalf("refused while pending: %d %s", r.code, r.raw)
	}
	r = h.req("POST", "/checkout-sessions/"+id+"/complete", payment(sptHandler, "spt_1"), key2)
	if c := r.checkout(); c.Status != Completed {
		t.Fatalf("finish: %d %s", r.code, r.raw)
	}
	// Completed: the same refusal shows a completed checkout.
	r = h.req("POST", "/checkout-sessions/"+id+"/complete", rawCvv, nthKey(90))
	if c := r.checkout(); r.code != 200 || c.Status != Completed {
		t.Fatalf("refused once paid: %d %s", r.code, r.raw)
	}
}

// A completion whose authorization answer was lost, resumed on the same key after the
// shared payment token was used up by that very authorization, completes once: the
// protocol must not answer the resume with a final refusal that leaves the checkout
// pending with its stock held.
func TestRetailLostAuthorizeResumesOnTheSameKey(t *testing.T) {
	h := newRetailHarness(t)
	s := h.a
	id := h.req("POST", "/checkout-sessions", map[string]any{"line_items": line(s.VarB, 1), "buyer": buyerJSON, "fulfillment": frDest(s.OptEU)}, key1).checkout().ID
	s.Card.SetMode("lost")
	if r := h.req("POST", "/checkout-sessions/"+id+"/complete", payment(sptHandler, "spt_1"), key2); r.code != 503 {
		t.Fatalf("lost: %d %s", r.code, r.raw)
	}
	s.Card.SetMode("")
	g := liveGrant()
	g.Active, g.Why, g.Captured = false, "consumed", 3700
	s.Card.SetGrant(g, nil)
	r := h.req("POST", "/checkout-sessions/"+id+"/complete", payment(sptHandler, "spt_1"), key2)
	if c := r.checkout(); r.code != 200 || c.Status != Completed || s.Card.Authorized() != 1 || len(s.Card.Taken) != 1 {
		t.Fatalf("resume: %d %s (authorized %d, captured %v)", r.code, r.raw, s.Card.Authorized(), s.Card.Taken)
	}
}

// A grant that cannot be read now is the processor not answering: 503, retryable, and
// not stored as the answer to the key; the same key then pays.
func TestRetailUnreadableGrantIsRetryable(t *testing.T) {
	h := newRetailHarness(t)
	s := h.a
	id := h.req("POST", "/checkout-sessions", map[string]any{"line_items": line(s.VarB, 1), "buyer": buyerJSON, "fulfillment": frDest(s.OptEU)}, key1).checkout().ID
	s.Card.SetGrant(nil, errors.New("connection reset"))
	if r := h.req("POST", "/checkout-sessions/"+id+"/complete", payment(sptHandler, "spt_1"), key2); r.code != 503 || s.Card.Charges() != 0 {
		t.Fatalf("unreadable grant: %d %s", r.code, r.raw)
	}
	s.Card.SetGrant(liveGrant(), nil)
	r := h.req("POST", "/checkout-sessions/"+id+"/complete", payment(sptHandler, "spt_1"), key2)
	if c := r.checkout(); c.Status != Completed || s.Card.Authorized() != 1 {
		t.Fatalf("same key after the grant is readable: %d %s", r.code, r.raw)
	}
}
