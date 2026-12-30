// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"testing"

	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
	"hanzo.ai/commerce/source/shopify/shopifytest"
)

// A withdrawal from email reaches the customer in Shopify only with consent
// switched on; a subscription is never written.
func TestAWithdrawalIsWrittenBack(t *testing.T) {
	for _, on := range []bool{false, true} {
		var writes []string
		if on {
			writes = []string{hub.WriteConsent}
		}
		e := newShopEnv(t, hub.SyncBidirectional, writes...)
		e.shop.Change(func(d *shopifytest.Data) {
			d.Customers = []shopifytest.Customer{{ID: 900, Email: "c@example.ie"}, {ID: 901, Email: "d@example.ie"}}
		})
		eng := hub.NewEngine()
		eng.RegisterDriver(shopify.NewDriver(e.net.Client()))
		publish := func(email, consent string) {
			if err := eng.FanOutCustomerConsent(context.Background(), roOrg, "", hub.CanonicalCustomer{Email: email, MarketingConsent: consent}); err != nil {
				t.Fatal(err)
			}
		}
		publish("c@example.ie", "unsubscribed")
		publish("d@example.ie", "subscribed")
		want := ""
		if on {
			want = "UNSUBSCRIBED"
		}
		if got := e.shop.Consent(900); got != want {
			t.Fatalf("consent on=%v: %q", on, got)
		}
		if got := e.shop.Consent(901); got != "" {
			t.Fatalf("a subscription was written: %q", got)
		}
	}
}
