// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package stripe

import (
	"context"
	"net/http"
	"testing"

	"github.com/hanzoai/commerce/payment/processor"
)

var (
	_ processor.CaptureReader       = (*Provider)(nil)
	_ processor.AuthorizeIdempotent = (*Provider)(nil)
)

// A PaymentIntent is captured when Stripe says "succeeded" (or money was received);
// "requires_capture" is an authorization only, and "processing" is not yet either.
func TestCapturedReadsThePaymentIntent(t *testing.T) {
	for _, c := range []struct {
		body string
		want bool
	}{
		{`{"id":"pi_1","status":"requires_capture","amount":1000,"amount_received":0}`, false},
		{`{"id":"pi_1","status":"processing","amount":1000}`, false},
		{`{"id":"pi_1","status":"canceled","amount":1000}`, false},
		{`{"id":"pi_1","status":"succeeded","amount":1000,"amount_received":1000}`, true},
		{`{"id":"pi_1","status":"requires_capture","amount":1000,"amount_received":400}`, true},
	} {
		p := newInterceptingProvider(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/v1/payment_intents/pi_1" {
				t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			}
			_, _ = w.Write([]byte(c.body))
		})
		got, err := p.Captured(context.Background(), "pi_1")
		if err != nil || got != c.want {
			t.Fatalf("%s: captured = %v, %v; want %v", c.body, got, err, c.want)
		}
	}
}

// A read that fails is an error, never "not captured".
func TestCapturedReadFailureIsAnError(t *testing.T) {
	p := newInterceptingProvider(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":{"message":"upstream"}}`))
	})
	if got, err := p.Captured(context.Background(), "pi_1"); err == nil || got {
		t.Fatalf("captured = %v, %v; want false and an error", got, err)
	}
	if _, err := p.Captured(context.Background(), ""); err == nil {
		t.Fatal("an empty id was read")
	}
}

// An authorization that needs the buyer to act (3DS) comes back unsuccessful with
// Stripe's own status, so a caller can tell it from a decline.
func TestAuthorizeReportsRequiresAction(t *testing.T) {
	p := newInterceptingProvider(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"pi_1","status":"requires_action","amount":1000}`))
	})
	res, err := p.Authorize(context.Background(), processor.PaymentRequest{Amount: 1000, Currency: "usd", Token: "pm_1", IdempotencyKey: "k"})
	if err != nil || res == nil || res.Success || res.Status != "requires_action" {
		t.Fatalf("result = %+v, %v; want unsuccessful with status requires_action", res, err)
	}
}
