// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package ucp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hanzoai/commerce/agentic/internal/shoptest"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/payment/processor"
)

// With no Sellers the retail backend refuses everything, 404: there is no default store.
func TestRetailWithNoSellersRefusesEverything(t *testing.T) {
	h := newRetailHarness(t)
	h.r.Sellers = nil
	for _, c := range []call{
		{method: "GET", path: "/checkout-sessions/anything"},
		{method: "POST", path: "/checkout-sessions", body: mustJSON(t, map[string]any{"line_items": line(h.a.VarB, 1), "fulfillment": frDest("")})},
		{method: "GET", path: "/orders/anything"},
	} {
		if w := h.do(c); w.Code != 404 {
			t.Fatalf("%s %s: %d %s", c.method, c.path, w.Code, w.Body)
		}
	}
	if h.a.Card.Charges() != 0 {
		t.Fatal("charged")
	}
}

// What a platform signs as @authority is the host the store is found by. A server told
// another host than the one that was signed refuses the request, so a request signed
// for one store is never served as another.
func TestRetailHostIsTheSignedAuthority(t *testing.T) {
	h := newRetailHarness(t)
	plat, pub := newKeyPair(t, ES256)
	pp := platform(Version, CapCheckout, CapOrder, CapFulfillment)
	pp.Keys = []Key{pub}
	h.peers.m[platformURL] = pp
	h.srv.cfg.Verifier, h.srv.cfg.Require = &Verifier{Keys: AgentKeys{Profiles: h.peers}}, true
	h.a.Claimed = []string{"merchant.example"}
	payload := mustJSON(t, map[string]any{"line_items": line(h.a.VarB, 1), "buyer": buyerJSON, "fulfillment": frDest(h.a.OptEU)})
	send := func(key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "https://merchant.example/ucp/v1/checkout-sessions", bytes.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("UCP-Agent", `profile="`+platformURL+`"`)
		r.Header.Set("Idempotency-Key", key)
		if err := plat.SignRequest(r, payload, Options{}); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		h.srv.ServeHTTP(w, r)
		return w
	}
	// The server is told it was addressed at another host than the one signed.
	h.host = h.a.Host
	if w := send(key1); w.Code != 401 || problemOf(t, w).Code != CodeSignatureInvalid {
		t.Fatalf("a host that is not the signed authority: %d %s", w.Code, w.Body)
	}
	// The signed authority is the host.
	h.srv.cfg.Host = nil
	if w := send(key2); w.Code != 201 {
		t.Fatalf("the signed authority: %d %s", w.Code, w.Body)
	}
}

// One key and one body sent to two hosts are two requests: each store makes its own
// checkout.
func TestRetailIdempotencyIsPerHost(t *testing.T) {
	h := newRetailHarness(t)
	h.a.Claimed = []string{"alias.shop.example"}
	body := map[string]any{"line_items": line(h.a.VarB, 1), "buyer": buyerJSON, "fulfillment": frDest(h.a.OptEU)}
	first := h.req("POST", "/checkout-sessions", body, key1)
	h.host = "alias.shop.example"
	second := h.req("POST", "/checkout-sessions", body, key1)
	if first.code != 201 || second.code != 201 || first.checkout().ID == second.checkout().ID {
		t.Fatalf("one key at two hosts: %d %s / %d %s", first.code, first.raw, second.code, second.raw)
	}
	// At one host the key still replays.
	again := h.req("POST", "/checkout-sessions", body, key1)
	if string(again.raw) != string(second.raw) {
		t.Fatal("a repeat at one host did not replay")
	}
}

// A guest bound to a platform and a guest bound to a subject are never the same holder,
// whatever the two strings are.
func TestRetailGuestHolderKindsAreSeparate(t *testing.T) {
	o := &organization.Organization{Name: "a"}
	if holder(o, Caller{Platform: "x"}) == holder(o, Caller{Subject: "x"}) {
		t.Fatal("a platform and a subject of the same text share a holder")
	}
}

// The profile a host serves lists the payment handlers its own store can take: a store
// whose processor the retail core does not sell through lists none.
func TestRetailProfileListsOnlyWhatTheHostCanTake(t *testing.T) {
	h := newRetailHarness(t)
	h.b.Svc.Processor = shoptest.Bare(h.b.Card, processor.PayPal)
	profile := func(host string) map[string]any {
		h.host = host
		w := httptest.NewRecorder()
		h.srv.Profile().ServeHTTP(w, httptest.NewRequest("GET", "https://"+host+"/.well-known/ucp", nil))
		var p struct {
			UCP struct {
				PaymentHandlers map[string]any `json:"payment_handlers"`
			} `json:"ucp"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || w.Code != 200 {
			t.Fatalf("%s: %d %v", host, w.Code, err)
		}
		return p.UCP.PaymentHandlers
	}
	if hs := profile(h.a.Host); len(hs) == 0 {
		t.Fatal("a card store lists no handler")
	}
	if hs := profile(h.b.Host); len(hs) != 0 {
		t.Fatalf("a PayPal store lists %v", hs)
	}
	if hs := profile("nobody.example"); len(hs) != 0 {
		t.Fatalf("an unknown host lists %v", hs)
	}
}

// gated is a backend that can take no payment for its caller.
type gated struct{ *fakeBackend }

func (gated) OffersPayment(context.Context, Caller) bool { return false }

// The server itself refuses a payment instrument for a backend that offers none, before
// the backend is asked to complete.
func TestServerRefusesPaymentWhereTheBackendOffersNone(t *testing.T) {
	h := newHarness(t, gpay())
	pre := fixtureCheckout(t, "shopping-checkout-rest-829.json")
	pre.Status, pre.Order = ReadyForComplete, nil
	h.backend.next = pre
	h.srv.cfg.Backend = gated{h.backend}
	w := h.do(call{method: "POST", path: "/checkout-sessions/chk_123456789/complete", body: fixture(t, "shopping-checkout-rest-786.json")})
	var c Checkout
	decodeBody(t, w, &c)
	last := c.Messages[len(c.Messages)-1]
	if w.Code != http.StatusOK || last.Code != "payment_failed" || last.Severity != Unrecoverable || h.backend.count("complete") != 0 {
		t.Fatalf("%d %s (%d completions)", w.Code, w.Body, h.backend.count("complete"))
	}
	if len(c.UCP.PaymentHandlers) != 0 {
		t.Fatalf("the response advertises %v", c.UCP.PaymentHandlers)
	}
}
