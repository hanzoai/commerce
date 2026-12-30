// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package stripe

import (
	"context"
	"net/http"
	"testing"

	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment/processor"
)

var (
	_ processor.CaptureReader       = (*Provider)(nil)
	_ processor.AuthorizeIdempotent = (*Provider)(nil)
	_ processor.AuthorizationReader = (*Provider)(nil)
)

// A PaymentIntent is captured when Stripe says "succeeded" (or money was received);
// "requires_capture" is an authorization only, and "processing" is not yet either.
func TestCapturedReadsThePaymentIntent(t *testing.T) {
	for _, c := range []struct {
		body string
		want currency.Cents
	}{
		{`{"id":"pi_1","status":"requires_capture","amount":1000,"amount_received":0}`, 0},
		{`{"id":"pi_1","status":"processing","amount":1000}`, 0},
		{`{"id":"pi_1","status":"canceled","amount":1000}`, 0},
		{`{"id":"pi_1","status":"succeeded","amount":1000,"amount_received":1000,"currency":"eur"}`, 1000},
		{`{"id":"pi_1","status":"requires_capture","amount":1000,"amount_received":400}`, 400},
	} {
		p := newInterceptingProvider(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/v1/payment_intents/pi_1" {
				t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			}
			_, _ = w.Write([]byte(c.body))
		})
		got, _, err := p.Captured(context.Background(), "pi_1")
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
	if got, _, err := p.Captured(context.Background(), "pi_1"); err == nil || got != 0 {
		t.Fatalf("captured = %v, %v; want zero and an error", got, err)
	}
	if _, _, err := p.Captured(context.Background(), ""); err == nil {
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

// Authorization says where an authorization stands from the PaymentIntent's own
// status: requires_capture is held, succeeded is captured, canceled or a payment
// that failed back to requires_payment_method is over, and everything else is not
// decided yet.
func TestAuthorizationReadsThePaymentIntent(t *testing.T) {
	for _, c := range []struct {
		status string
		want   processor.AuthState
	}{
		{"requires_capture", processor.AuthHeld},
		{"succeeded", processor.AuthCaptured},
		{"canceled", processor.AuthOver},
		{"requires_payment_method", processor.AuthOver},
		{"processing", processor.AuthPending},
		{"requires_action", processor.AuthPending},
		{"requires_confirmation", processor.AuthPending},
		{"something_new", processor.AuthPending},
	} {
		p := newInterceptingProvider(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/v1/payment_intents/pi_1" {
				t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			}
			_, _ = w.Write([]byte(`{"id":"pi_1","status":"` + c.status + `","amount":1000}`))
		})
		got, err := p.Authorization(context.Background(), "pi_1")
		if err != nil || got != c.want {
			t.Fatalf("%s: state = %v, %v; want %v", c.status, got, err, c.want)
		}
	}
}

// A read that fails is an error, never a state; an empty id is not read.
func TestAuthorizationReadFailureIsAnError(t *testing.T) {
	p := newInterceptingProvider(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":{"message":"upstream"}}`))
	})
	if _, err := p.Authorization(context.Background(), "pi_1"); err == nil {
		t.Fatal("a failed read answered a state")
	}
	if _, err := p.Authorization(context.Background(), ""); err == nil {
		t.Fatal("an empty id was read")
	}
}

// An intent that is still processing comes back unsuccessful with Stripe's own
// status, not a made-up "authorized", and carries its id so a caller can read it.
func TestAuthorizeReportsTheIntentsOwnStatus(t *testing.T) {
	p := newInterceptingProvider(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"pi_9","status":"processing","amount":1000}`))
	})
	res, err := p.Authorize(context.Background(), processor.PaymentRequest{Amount: 1000, Currency: "usd", Token: "pm_1", IdempotencyKey: "k"})
	if err != nil || res == nil || res.Success || res.Status != "processing" || res.TransactionID != "pi_9" {
		t.Fatalf("result = %+v, %v; want unsuccessful, status processing, id pi_9", res, err)
	}
}
