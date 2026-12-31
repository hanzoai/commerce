// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"hanzo.ai/commerce/mail"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify/shopifytest"
)

type outbox struct {
	mu   sync.Mutex
	sent []struct {
		to            []string
		subject, body string
	}
	down bool
}

func (o *outbox) Send(_ context.Context, to []string, subject, body string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.down {
		return errors.New("no mail")
	}
	o.sent = append(o.sent, struct {
		to            []string
		subject, body string
	}{to, subject, body})
	return nil
}

var linkRe = regexp.MustCompile(`https://\S+/export\?request=\S+`)

// A data request reaches the holder's administrator by email, without data; the
// data is taken signed in, by an administrator of that organization, in time.
func TestADataRequestReachesTheOwner(t *testing.T) {
	h := newReadOnlyHarness(t, []string{"read_products", "read_orders"})
	box := &outbox{}
	mail.Set(box)
	t.Cleanup(func() { mail.Set(nil) })
	h.shop.Webhook = "/v1/source/shopify/webhook"
	h.shop.Send = func(req *http.Request) (*http.Response, error) {
		req.RequestURI = req.URL.Path
		return h.app.Test(req)
	}
	_, page := h.link()
	h.confirm(page)
	deliver := func(topic string, payload map[string]any) string {
		code, body, err := h.shop.Deliver(shopifytest.Delivery{Topic: topic, Payload: payload})
		if err != nil || code != http.StatusOK {
			t.Fatalf("%s = %d %s %v", topic, code, body, err)
		}
		return body
	}
	deliver("orders/paid", h.shop.Payload(shopifytest.Order{ID: 4001, Email: "buyer@example.ie", Customer: 4, Updated: time.Now()}))
	asked := map[string]any{"shop_domain": roShop, "customer": map[string]any{"id": 4, "email": "buyer@example.ie"},
		"orders_requested": []any{4001}, "data_request": map[string]any{"id": 9}}

	box.down = true
	if body := deliver("customers/data_request", asked); strings.Contains(body, "buyer@example.ie") {
		t.Fatalf("the answer to Shopify carries data: %s", body)
	}
	box.down = false
	hub.NewEngine().Sweep(context.Background())
	hub.NewEngine().Sweep(context.Background())
	if len(box.sent) != 1 || box.sent[0].to[0] != "ada@example.com" || strings.Contains(box.sent[0].body, "buyer@") {
		t.Fatalf("mail = %+v", box.sent)
	}
	link, err := url.Parse(linkRe.FindString(box.sent[0].body))
	if err != nil || link.Path != "/v1/source/shopify/export" {
		t.Fatalf("link in %q", box.sent[0].body)
	}
	take := func() (int, string) {
		res, err := h.app.Test(httptest.NewRequest(http.MethodGet, link.RequestURI(), nil))
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != http.StatusFound {
			return res.StatusCode, ""
		}
		code, state := h.iam.approve(t, res.Header.Get("Location"))
		return h.do(httptest.NewRequest(http.MethodGet, "/v1/source/shopify/callback?"+url.Values{"code": {code}, "state": {state}}.Encode(), nil))
	}
	if code, data := take(); code != http.StatusOK || !strings.Contains(data, "buyer@example.ie") || !strings.Contains(data, `"orders"`) {
		t.Fatalf("export = %d %s", code, data)
	}
	h.iam.org = "intruder"
	if code, data := take(); code != http.StatusForbidden || strings.Contains(data, "buyer@") {
		t.Fatalf("another organization's admin = %d %s", code, data)
	}
	h.iam.org = roOrg
	later := time.Now().Add(31 * 24 * time.Hour)
	h.svc.Now = func() time.Time { return later }
	if code, _ := take(); code != http.StatusNotFound {
		t.Fatalf("after it expired = %d", code)
	}
}
