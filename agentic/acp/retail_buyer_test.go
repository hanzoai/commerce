// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package acp

import (
	"errors"
	"fmt"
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
	return &processor.Grant{ID: "spt_123", Active: true, Currency: "eur", MaxAmount: 100000, ExpiresAt: grantExpires}
}

// ready opens a one-line session with the shipping option chosen.
func (r *retailRig) ready(t *testing.T, key string, hdr ...map[string]string) string {
	t.Helper()
	h := map[string]string{"Idempotency-Key": "c" + key}
	for _, m := range hdr {
		for k, v := range m {
			h[k] = v
		}
	}
	w := r.post("/checkout_sessions", r.createBody(`[{"id":"`+r.a.VarB+`"}]`, frAddress), h)
	if w.Code != 201 {
		t.Fatalf("create = %d %s", w.Code, w.Body)
	}
	id := w.get("id").(string)
	h["Idempotency-Key"] = "u" + key
	opt := fmt.Sprintf(`{"selected_fulfillment_options":[{"type":"shipping","option_id":%q,"item_ids":["l1"]}]}`, r.a.OptEU)
	if w := r.post("/checkout_sessions/"+id, opt, h); w.get("status") != "ready_for_payment" {
		t.Fatalf("update = %d %s", w.Code, w.Body)
	}
	return id
}

// The seller is the store the request's host serves, from the Service's own statement of
// the host: headers a caller writes name nobody, and the caller's organization is no store.
func TestRetailSellerIsTheHostNotAHeader(t *testing.T) {
	r := newRetailRig(t)
	id := r.ready(t, "1")
	r.host = "nobody.example"
	for _, hdr := range []map[string]string{{"X-Forwarded-Host": r.a.Host}, {"X-Org-Id": r.a.Org.Name}} {
		wantErr(t, r.get("/checkout_sessions/"+id, hdr), 404, "invalid_request", "not_found", "")
	}
}

// A caller bound to nobody (no customer and no client) is unauthorized.
func TestRetailNeedsABoundBuyerOrClient(t *testing.T) {
	r := newRetailRig(t, func(c *Config) {
		c.Identify = func(*http.Request) (Caller, error) { return Caller{Org: "agent-org"}, nil }
	})
	wantErr(t, r.post("/checkout_sessions", r.createBody(`[{"id":"`+r.a.VarB+`"}]`, frAddress), map[string]string{"Idempotency-Key": "c1"}), 401, "invalid_request", "unauthorized", "")
}

// An authenticated customer owns their sessions whichever agent acts for them; a guest is
// bound to the client that opened it and becomes the seller's customer by email. The
// caller's organization is neither.
func TestRetailBuyerIsACustomerNotTheCallersOrg(t *testing.T) {
	r := newRetailRig(t)
	cust := map[string]string{"Authorization": "Bearer customer_key"}
	id := r.ready(t, "1", cust)
	if w := r.get("/checkout_sessions/"+id, cust); w.Code != 200 {
		t.Fatalf("the customer: %d %s", w.Code, w.Body)
	}
	wantErr(t, r.get("/checkout_sessions/"+id), 404, "invalid_request", "not_found", "")
	w := r.post("/checkout_sessions/"+id+"/complete", completeBody, map[string]string{"Authorization": "Bearer customer_key", "Idempotency-Key": "p1"})
	if w.get("status") != "completed" {
		t.Fatalf("complete: %d %s", w.Code, w.Body)
	}
	o, err := r.a.Svc.Get(r.a.Ctx, r.a.Org, w.get("order", "id").(string))
	if err != nil || o.UserID != "customer_9" {
		t.Fatalf("order customer %q (%v)", o.UserID, err)
	}

	gid := r.ready(t, "2")
	w = r.post("/checkout_sessions/"+gid+"/complete", completeBody, map[string]string{"Idempotency-Key": "p2"})
	if w.get("status") != "completed" {
		t.Fatalf("guest complete: %d %s", w.Code, w.Body)
	}
	go1, _ := r.a.Svc.Get(r.a.Ctx, r.a.Org, w.get("order", "id").(string))
	if go1.UserID != guestcustomer.ID(r.a.Org.Name, "jane@example.com") {
		t.Fatalf("guest customer: order %q", go1.UserID)
	}
}

// A shared payment token is held to its grant on the seller's own processor before
// anything is charged, each refusal charges nothing, and a good one pays once.
func TestRetailTokenGrantIsCheckedBeforeCharging(t *testing.T) {
	for name, tc := range map[string]struct {
		g    *processor.Grant
		err  error
		code string
	}{
		"another seller's token": {err: &processor.Answer{Err: errors.New("not found")}, code: "payment_declined"},
		"expired": {g: func() *processor.Grant {
			g := liveGrant()
			g.ExpiresAt = time.Now().Add(-time.Minute).Unix()
			return g
		}(), code: "expired"},
		"another currency": {g: func() *processor.Grant { g := liveGrant(); g.Currency = "usd"; return g }(), code: "conflict"},
		"not enough room":  {g: func() *processor.Grant { g := liveGrant(); g.MaxAmount = 3699; return g }(), code: "conflict"},
		"revoked":          {g: func() *processor.Grant { g := liveGrant(); g.Active, g.Why = false, "revoked"; return g }(), code: "payment_declined"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRetailRig(t)
			id := r.ready(t, "1")
			r.a.Card.SetGrant(tc.g, tc.err)
			w := r.post("/checkout_sessions/"+id+"/complete", completeBody, map[string]string{"Idempotency-Key": "p1"})
			msgs, _ := w.get("messages").([]any)
			if w.Code != 200 || w.get("status") != "ready_for_payment" || len(msgs) == 0 || msgs[len(msgs)-1].(map[string]any)["code"] != tc.code {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			validSession(t, w, "CheckoutSession")
			if r.a.Card.Charges() != 0 || len(r.a.Card.Taken) != 0 {
				t.Fatal("charged")
			}
			// The basket is still payable with a good token.
			r.a.Card.SetGrant(liveGrant(), nil)
			if w := r.post("/checkout_sessions/"+id+"/complete", completeBody, map[string]string{"Idempotency-Key": "p2"}); w.get("status") != "completed" || len(r.a.Card.Taken) != 1 {
				t.Fatalf("pay after: %d %s", w.Code, w.Body)
			}
		})
	}
}

// A seller whose processor the retail core does not sell through (PayPal) offers no
// payment handler, and a completion that reaches it is refused with nothing charged.
func TestRetailDoesNotAdvertiseWhatTheProcessorCannotTake(t *testing.T) {
	// The host wires its handler list through the backend's wrapper.
	rr := newRetailRig(t, func(c *Config) {
		c.Handlers = c.Backend.(*Retail).Handlers(c.Handlers)
	})
	id := rr.ready(t, "1")
	if n := len(rr.get("/checkout_sessions/"+id).get("capabilities", "payment", "handlers").([]any)); n != 1 {
		t.Fatalf("a card seller offers %d handlers", n)
	}
	rr.a.Svc.Processor = shoptest.Bare(rr.a.Card, processor.PayPal)
	w := rr.get("/checkout_sessions/" + id)
	if hs, _ := w.get("capabilities", "payment", "handlers").([]any); len(hs) != 0 {
		t.Fatalf("a PayPal seller offers %v", hs)
	}
	w = rr.post("/checkout_sessions/"+id+"/complete", completeBody, map[string]string{"Idempotency-Key": "p1"})
	if w.Code != 400 || rr.a.Card.Charges() != 0 {
		t.Fatalf("complete on PayPal: %d %s", w.Code, w.Body)
	}
}
