// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
	"hanzo.ai/commerce/source/shopify/shopifytest"
)

// One double serves two shops through one origin: the driver reaches each by
// its validated name, and nothing of one is in, or sent for, the other.
func TestOneDoubleServesShopsApart(t *testing.T) {
	const a, b = "alpha.myshopify.com", "beta.myshopify.com"
	var mu sync.Mutex
	heard := []string{}
	doubles := map[string]*shopifytest.Shop{}
	stores := &shopifytest.Stores{Load: func(name string) (*shopifytest.Shop, error) {
		if name != a && name != b {
			return nil, errors.New("no such shop")
		}
		s := shopifytest.New(shopifytest.Data{Shop: name, Name: name, Currency: "EUR", Products: []shopifytest.Product{
			{ID: 1, Title: "Of " + name, Handle: "p", Variants: []shopifytest.Variant{{ID: 11, SKU: name, Price: "1.00", Stock: 5}}}}}, "secret-"+name)
		s.Webhook = "http://commerce.invalid/webhook"
		s.Send = func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			heard = append(heard, r.Header.Get("X-Shopify-Shop-Domain"))
			mu.Unlock()
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok"))}, nil
		}
		doubles[name] = s
		return s, nil
	}}
	server := httptest.NewServer(stores)
	defer server.Close()
	t.Setenv("SHOPIFY_ORIGIN", server.URL)
	driver := shopify.NewDriver(nil)

	for _, shop := range []string{a, b} {
		products, _, err := driver.Pull(context.Background(), &hub.StoreSource{Shop: shop}, hub.SourceCredentials{AccessToken: "t"})
		if err != nil || len(products) != 1 || products[0].Name != "Of "+shop {
			t.Fatalf("%s: %+v %v", shop, products, err)
		}
	}
	// A payment in alpha, on its own checkout page.
	cart := shopifytest.Cart{ID: "c1", Lines: []shopifytest.Line{{Variant: 11, Quantity: 1}}, Email: "x@example.ie"}
	order := doubles[a].Pay(cart, shopifytest.Address{})
	doubles[a].Deliver(shopifytest.Delivery{Topic: "orders/paid", Payload: doubles[a].Payload(order)})
	if len(heard) != 1 || heard[0] != a {
		t.Fatalf("webhooks = %v", heard)
	}
	if got := doubles[b].Order(order.ID); got.ID != 0 {
		t.Fatalf("beta holds alpha's order: %+v", got)
	}
	for _, path := range []string{"/gamma.myshopify.com/admin/token", "/..%2f..%2fetc/admin/token", "/admin/token"} {
		res, err := http.Get(server.URL + path)
		if err != nil || res.StatusCode != http.StatusNotFound {
			t.Fatalf("%s = %v %v", path, res.Status, err)
		}
		res.Body.Close()
	}
}

// A changed shop file is read again; what the shop sold stays.
func TestAChangedShopIsReadAgain(t *testing.T) {
	const name = "gamma.myshopify.com"
	title, changed, broken := "Before", time.Unix(100, 0), false
	var held *shopifytest.Shop
	stores := &shopifytest.Stores{
		Modified: func(string) (time.Time, error) { return changed, nil },
		Load: func(string) (*shopifytest.Shop, error) {
			if broken {
				return nil, errors.New("half written")
			}
			s := shopifytest.New(shopifytest.Data{Shop: name, Products: []shopifytest.Product{{ID: 1, Title: title,
				Variants: []shopifytest.Variant{{ID: 11, Price: "1.00", Stock: 5}}}}}, "s")
			if held == nil {
				held = s
			}
			return s, nil
		},
	}
	server := httptest.NewServer(stores)
	defer server.Close()
	t.Setenv("SHOPIFY_ORIGIN", server.URL)
	driver := shopify.NewDriver(nil)
	read := func() string {
		products, _, err := driver.Pull(context.Background(), &hub.StoreSource{Shop: name}, hub.SourceCredentials{AccessToken: "t"})
		if err != nil || len(products) != 1 {
			t.Fatalf("%v %v", products, err)
		}
		return products[0].Name
	}
	read()
	order := held.Pay(shopifytest.Cart{Lines: []shopifytest.Line{{Variant: 11, Quantity: 1}}}, shopifytest.Address{})
	title = "After"
	if got := read(); got != "Before" {
		t.Fatalf("read again with the file unchanged: %s", got)
	}
	changed, broken = time.Unix(200, 0), true
	if got := read(); got != "Before" {
		t.Fatalf("a half-written file replaced the shop: %s", got)
	}
	broken = false
	if got := read(); got != "After" || held.Order(order.ID).ID != order.ID {
		t.Fatalf("after the change: %s, order %+v", got, held.Order(order.ID))
	}
}
