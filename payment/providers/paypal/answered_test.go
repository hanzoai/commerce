// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package paypal

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/payment/processor"
)

func isAnswered(err error) bool {
	var a interface{ Answered() bool }
	return errors.As(err, &a) && a.Answered()
}

// PayPal's refusal of a capture or a void is the processor's own answer: a 4xx
// carrying a PayPal error name (AUTHORIZATION_VOIDED, AUTHORIZATION_EXPIRED, ...).
// A 5xx, a timeout and a lost connection are no answer.
func TestCaptureAndVoidRefusalsAreAnswered(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"voided", http.StatusUnprocessableEntity, `{"name":"UNPROCESSABLE_ENTITY","details":[{"issue":"AUTHORIZATION_VOIDED"}],"message":"x"}`, true},
		{"expired", http.StatusUnprocessableEntity, `{"name":"AUTHORIZATION_EXPIRED","message":"x"}`, true},
		{"not found", http.StatusNotFound, `{"name":"RESOURCE_NOT_FOUND","message":"x"}`, true},
		{"server error", http.StatusInternalServerError, `{"name":"INTERNAL_SERVER_ERROR","message":"x"}`, false},
		{"bad gateway", http.StatusBadGateway, `bad gateway`, false},
		{"timeout", http.StatusRequestTimeout, `{"name":"REQUEST_TIMEOUT","message":"x"}`, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(c.body))
		}))
		p := configuredProvider(srv.URL)
		_, capErr := p.Capture(context.Background(), "AUTH-1", currency.EUR.Amount(2500))
		voidErr := p.CancelAuthorization(context.Background(), "AUTH-1")
		srv.Close()
		if capErr == nil || isAnswered(capErr) != c.want {
			t.Errorf("%s: capture err = %v, answered = %v, want %v", c.name, capErr, isAnswered(capErr), c.want)
		}
		if voidErr == nil || isAnswered(voidErr) != c.want {
			t.Errorf("%s: void err = %v, answered = %v, want %v", c.name, voidErr, isAnswered(voidErr), c.want)
		}
	}

	// A connection that never answers is not an answer.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	p := configuredProvider(srv.URL)
	srv.Close()
	if _, err := p.Capture(context.Background(), "AUTH-1", currency.EUR.Amount(2500)); err == nil || isAnswered(err) {
		t.Errorf("a lost connection: capture err = %v, answered = %v", err, isAnswered(err))
	}
	if err := p.CancelAuthorization(context.Background(), "AUTH-1"); err == nil || isAnswered(err) {
		t.Errorf("a lost connection: void err = %v, answered = %v", err, isAnswered(err))
	}
}

// A capture is the final one, and carries a request id derived from the
// authorization and the amount, never a random one: a retried capture is the same
// request to PayPal and is answered once.
func TestCaptureIsFinalAndItsRequestIDIsDeterministic(t *testing.T) {
	type seen struct {
		id    string
		final bool
		path  string
		value string
	}
	var mu sync.Mutex
	var got []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body struct {
			FinalCapture bool `json:"final_capture"`
			Amount       struct {
				Value string `json:"value"`
			} `json:"amount"`
		}
		_ = json.Unmarshal(b, &body)
		mu.Lock()
		got = append(got, seen{id: r.Header.Get("PayPal-Request-Id"), final: body.FinalCapture, path: r.URL.Path, value: body.Amount.Value})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"CAP-1","status":"COMPLETED","amount":{"currency_code":"EUR","value":"25.00"}}`))
	}))
	defer srv.Close()
	p := configuredProvider(srv.URL)

	for _, c := range []struct {
		auth  string
		cents int64
	}{{"AUTH-1", 2500}, {"AUTH-1", 2500}, {"AUTH-1", 2600}, {"AUTH-2", 2500}} {
		if _, err := p.Capture(context.Background(), c.auth, currency.EUR.Amount(currency.Cents(c.cents))); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 4 {
		t.Fatalf("%d requests", len(got))
	}
	for i, g := range got {
		if !g.final {
			t.Errorf("request %d did not set final_capture", i)
		}
		if g.id == "" {
			t.Errorf("request %d carried no PayPal-Request-Id", i)
		}
	}
	if got[0].id != got[1].id {
		t.Errorf("the same capture twice carried two request ids: %q and %q", got[0].id, got[1].id)
	}
	if got[0].id == got[2].id || got[0].id == got[3].id {
		t.Errorf("different captures share a request id: %q %q %q", got[0].id, got[2].id, got[3].id)
	}
	if got[0].path != "/v2/payments/authorizations/AUTH-1/capture" || got[0].value != "25.00" {
		t.Errorf("request = %+v", got[0])
	}
}

// PayPal is deliberately not a CaptureReader: its documented API does not say which
// capture an authorization became, nor whether that capture is COMPLETED rather than
// PENDING, so a reader would be a guess a caller reconciles money against.
func TestPayPalIsNotACaptureReader(t *testing.T) {
	if _, ok := any(&Provider{}).(processor.CaptureReader); ok {
		t.Fatal("PayPal implements processor.CaptureReader; see the note on the provider")
	}
}
