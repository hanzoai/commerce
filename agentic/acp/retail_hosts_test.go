// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package acp

import (
	"fmt"
	"net/http"
	"testing"
)

// With no Sellers the retail backend refuses everything, 404: there is no default store.
func TestRetailWithNoSellersRefusesEverything(t *testing.T) {
	r := newRetailRig(t, func(c *Config) { c.Backend.(*Retail).Sellers = nil })
	body := r.createBody(`[{"id":"`+r.a.VarB+`"}]`, frAddress)
	wantErr(t, r.post("/checkout_sessions", body, map[string]string{"Idempotency-Key": "c1"}), 404, "invalid_request", "not_found", "")
	wantErr(t, r.get("/checkout_sessions/anything"), 404, "invalid_request", "not_found", "")
	if r.a.Card.Charges() != 0 {
		t.Fatal("charged")
	}
}

// One key and one body sent to two hosts are two requests: each store makes its own
// session.
func TestRetailIdempotencyIsPerHost(t *testing.T) {
	r := newRetailRig(t)
	r.a.Claimed = []string{"alias.shop.example"}
	body := r.createBody(`[{"id":"`+r.a.VarB+`"}]`, frAddress)
	first := r.post("/checkout_sessions", body, map[string]string{"Idempotency-Key": "same-key"})
	r.host = "alias.shop.example"
	second := r.post("/checkout_sessions", body, map[string]string{"Idempotency-Key": "same-key"})
	if first.Code != 201 || second.Code != 201 || first.get("id") == second.get("id") {
		t.Fatalf("one key at two hosts: %d %s / %d %s", first.Code, first.Body, second.Code, second.Body)
	}
	if again := r.post("/checkout_sessions", body, map[string]string{"Idempotency-Key": "same-key"}); again.Body.String() != second.Body.String() {
		t.Fatal("a repeat at one host did not replay")
	}
}

// The billing backend's scope is the one it always had: no host in it.
func TestBillingIdempotencyScopeHasNoHost(t *testing.T) {
	r := newRig(t)
	body := createBody
	first := r.post("/checkout_sessions", body, map[string]string{"Idempotency-Key": "k-billing"})
	r.svc.cfg.Host = func(*http.Request) string { return "other.example" }
	second := r.post("/checkout_sessions", body, map[string]string{"Idempotency-Key": "k-billing"})
	if first.Code != 201 || second.Header().Get("Idempotent-Replayed") != "true" || fmt.Sprint(first.get("id")) != fmt.Sprint(second.get("id")) {
		t.Fatalf("billing: %d / %d %s", first.Code, second.Code, second.Body)
	}
}
