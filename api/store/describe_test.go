// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"net/http"
	"strings"
	"testing"

	"zap-proto.io/zip"
)

func TestStorefrontCheckoutRoutesDescribed(t *testing.T) {
	routes := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/v1/commerce/store/carts"},
		{http.MethodGet, "/v1/commerce/store/carts/:cartid"},
		{http.MethodPost, "/v1/commerce/store/carts/:cartid"},
		{http.MethodPost, "/v1/commerce/store/carts/:cartid/line-items"},
		{http.MethodPost, "/v1/commerce/store/carts/:cartid/line-items/:lineid"},
		{http.MethodDelete, "/v1/commerce/store/carts/:cartid/line-items/:lineid"},
		{http.MethodPost, "/v1/commerce/store/carts/:cartid/shipping-methods"},
		{http.MethodPost, "/v1/commerce/store/carts/:cartid/complete"},
		{http.MethodPost, "/v1/commerce/store/payment-collections"},
		{http.MethodPost, "/v1/commerce/store/payment-collections/:paycolid/payment-sessions"},
		{http.MethodPost, "/v1/commerce/store/webhooks/stripe"},
		{http.MethodPost, "/v1/commerce/store/orders/:orderid/tracking"},
	}

	for _, r := range routes {
		summary, desc, ok := zip.Prose(r.method, r.path)
		if !ok {
			t.Errorf("zip.Prose(%s, %s) missing", r.method, r.path)
			continue
		}
		if strings.TrimSpace(summary) == "" {
			t.Errorf("zip.Prose(%s, %s) returned empty summary", r.method, r.path)
		}
		if strings.TrimSpace(desc) == "" {
			t.Errorf("zip.Prose(%s, %s) returned empty description", r.method, r.path)
		}
	}
}
