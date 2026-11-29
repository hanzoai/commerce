// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package square

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/square/square-go-sdk/v3/core"
	"github.com/square/square-go-sdk/v3/option"
	"github.com/square/square-go-sdk/v3/payments"
	"github.com/square/square-go-sdk/v3/refunds"

	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/payment/processor"
)

var (
	_ processor.CaptureReader       = (*SquareProcessor)(nil)
	_ processor.AuthorizationReader = (*SquareProcessor)(nil)
)

func squareAPI(url string) *SquareProcessor {
	opts := core.NewRequestOptions(option.WithToken("t"), option.WithBaseURL(url))
	return &SquareProcessor{
		BaseProcessor:  processor.NewBaseProcessor(processor.Square, nil),
		paymentsClient: payments.NewClient(opts),
		refundsClient:  refunds.NewClient(opts),
	}
}

// A Square payment is captured when it is COMPLETED. APPROVED is an authorization.
func TestCapturedReadsThePayment(t *testing.T) {
	for _, c := range []struct {
		status string
		want   bool
	}{{"APPROVED", false}, {"PENDING", false}, {"CANCELED", false}, {"FAILED", false}, {"COMPLETED", true}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"payment":{"id":"p_1","status":"` + c.status + `","amount_money":{"amount":1000,"currency":"EUR"}}}`))
		}))
		got, err := squareAPI(srv.URL).Captured(context.Background(), "p_1")
		srv.Close()
		if err != nil || got != c.want {
			t.Fatalf("%s: captured = %v, %v; want %v", c.status, got, err, c.want)
		}
	}
}

func TestCapturedReadFailureIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	defer srv.Close()
	if got, err := squareAPI(srv.URL).Captured(context.Background(), "p_1"); err == nil || got {
		t.Fatalf("captured = %v, %v; want false and an error", got, err)
	}
}

// Square's refusal of a void or a refund is the processor's answer (Answered), so a
// caller can tell "refused, nothing done" from "no answer"; a 5xx is no answer.
func TestSquareRefusalsAreAnswered(t *testing.T) {
	answeredErr := func(err error) bool {
		var a interface{ Answered() bool }
		return errors.As(err, &a) && a.Answered()
	}
	for _, c := range []struct {
		status int
		want   bool
	}{{http.StatusBadRequest, true}, {http.StatusNotFound, true}, {http.StatusInternalServerError, false}, {http.StatusRequestTimeout, false}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(`{"errors":[{"category":"INVALID_REQUEST_ERROR","code":"BAD_REQUEST","detail":"no"}]}`))
		}))
		sp := squareAPI(srv.URL)
		if err := sp.CancelAuthorization(context.Background(), "p_1"); err == nil || answeredErr(err) != c.want {
			t.Fatalf("void, HTTP %d: err = %v, answered = %v, want %v", c.status, err, answeredErr(err), c.want)
		}
		res, err := sp.Refund(context.Background(), processor.RefundRequest{TransactionID: "p_1", Amount: currency.EUR.Amount(1000), IdempotencyKey: "k"})
		if err == nil || res == nil || answeredErr(err) != c.want {
			t.Fatalf("refund, HTTP %d: err = %v, answered = %v, want %v", c.status, err, answeredErr(err), c.want)
		}
		srv.Close()
	}
}

// Authorization says where a payment stands from Square's own status: APPROVED is an
// authorization held, COMPLETED is captured, CANCELED and FAILED are over, and
// PENDING (or anything new) is not decided yet.
func TestAuthorizationReadsThePayment(t *testing.T) {
	for _, c := range []struct {
		status string
		want   processor.AuthState
	}{
		{"APPROVED", processor.AuthHeld},
		{"COMPLETED", processor.AuthCaptured},
		{"CANCELED", processor.AuthOver},
		{"FAILED", processor.AuthOver},
		{"PENDING", processor.AuthPending},
		{"SOMETHING_NEW", processor.AuthPending},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"payment":{"id":"p_1","status":"` + c.status + `","amount_money":{"amount":1000,"currency":"EUR"}}}`))
		}))
		got, err := squareAPI(srv.URL).Authorization(context.Background(), "p_1")
		srv.Close()
		if err != nil || got != c.want {
			t.Fatalf("%s: state = %v, %v; want %v", c.status, got, err, c.want)
		}
	}
}

func TestAuthorizationReadFailureIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	defer srv.Close()
	if _, err := squareAPI(srv.URL).Authorization(context.Background(), "p_1"); err == nil {
		t.Fatal("a failed read answered a state")
	}
}
