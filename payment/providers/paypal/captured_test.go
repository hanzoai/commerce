// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package paypal

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hanzoai/commerce/payment/processor"
)

var _ processor.CaptureReader = (*Provider)(nil)

// Captured reads the AUTHORIZATION, never the order: the order says COMPLETED as
// soon as it is authorized.
func TestCapturedReadsTheAuthorizationNotTheOrder(t *testing.T) {
	for _, c := range []struct {
		status string
		want   bool
	}{
		{"CREATED", false},
		{"PENDING", false},
		{"VOIDED", false},
		{"EXPIRED", false},
		{"CAPTURED", true},
		{"PARTIALLY_CAPTURED", true},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v2/payments/authorizations/AUTH-1":
				_, _ = w.Write([]byte(`{"id":"AUTH-1","status":"` + c.status + `"}`))
			default:
				// The order is COMPLETED already; reading it would say "captured".
				t.Errorf("read %s: Captured must read the authorization", r.URL.Path)
				_, _ = w.Write([]byte(`{"id":"ORDER-1","status":"COMPLETED"}`))
			}
		}))
		p := configuredProvider(srv.URL)
		got, err := p.Captured(context.Background(), "AUTH-1")
		srv.Close()
		if err != nil || got != c.want {
			t.Fatalf("%s: captured = %v, %v; want %v", c.status, got, err, c.want)
		}
	}
}

func TestCapturedReadFailureIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"name":"INTERNAL_SERVER_ERROR"}`))
	}))
	defer srv.Close()
	p := configuredProvider(srv.URL)
	if got, err := p.Captured(context.Background(), "AUTH-1"); err == nil || got {
		t.Fatalf("captured = %v, %v; want false and an error", got, err)
	}
	if _, err := p.Captured(context.Background(), " "); err == nil {
		t.Fatal("an empty id was read")
	}
}
