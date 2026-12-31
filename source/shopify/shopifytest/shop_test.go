// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopifytest_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
	"hanzo.ai/commerce/source/shopify/shopifytest"
)

// A local stack uses the double over HTTP: the cart commerce makes opens a
// checkout page, and paying there sends the signed webhooks asked for.
func TestPayingOnThePageSendsTheWebhooks(t *testing.T) {
	var topics []string
	commerce := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !shopify.VerifyWebhookHMAC(r.Header.Get("X-Shopify-Hmac-Sha256"), body, "s3cret") {
			t.Errorf("unsigned %s", r.Header.Get("X-Shopify-Topic"))
		}
		topics = append(topics, r.Header.Get("X-Shopify-Topic"))
	}))
	defer commerce.Close()

	shop := shopifytest.New(shopifytest.Data{Shop: "d.myshopify.com", Products: []shopifytest.Product{{ID: 1, Title: "Tee",
		Variants: []shopifytest.Variant{{ID: 2, SKU: "TEE", Title: "M", Price: "40.00", Stock: 3, InventoryItemID: 9}}}}}, "s3cret")
	shop.Webhook, shop.Return = commerce.URL, "http://127.0.0.1:9642/order/{cart}/confirmed"
	srv := httptest.NewServer(&shopifytest.Stores{Load: func(string) (*shopifytest.Shop, error) { return shop, nil }})
	defer srv.Close()

	t.Setenv("SHOPIFY_ORIGIN", srv.URL)
	driver := shopify.NewDriver(nil)
	at, err := driver.CreateCart(t.Context(), &hub.StoreSource{Shop: "d.myshopify.com"}, shopify.CartRequest{
		CartID: "cart_1", Email: "a@b.ie", Lines: []shopify.CartLine{{VariantID: "2", Quantity: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	read := func(resp *http.Response, err error) string {
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	if page := read(http.Get(at)); !strings.Contains(page, "TEST DOUBLE") || !strings.Contains(page, "a@b.ie") || !strings.Contains(page, "TEE M x 2") {
		t.Fatalf("checkout page: %s", page)
	}
	done := read(http.PostForm(at, url.Values{"deliver": {"reorder"}}))
	if !strings.Contains(done, "http://127.0.0.1:9642/order/cart_1/confirmed") {
		t.Fatalf("no way back: %s", done)
	}
	want := "inventory_levels/update orders/paid orders/updated"
	if got := strings.Join(topics, " "); got != want {
		t.Fatalf("webhooks = %s, want %s", got, want)
	}
	read(http.PostForm(srv.URL+"/d.myshopify.com/_double/stock?variant=2&stock=7", nil))
	read(http.PostForm(srv.URL+"/d.myshopify.com/_double/sync", nil))
	if got := strings.Join(topics[3:], " "); got != "inventory_levels/update products/create" {
		t.Fatalf("controls sent %s", got)
	}
}

func TestOnlyLoopbackStandsInForShopify(t *testing.T) {
	for raw, want := range map[string]string{
		"http://127.0.0.1:9651": "http://127.0.0.1:9651",
		"https://evil.example":  "",
		"http://192.0.2.5:9651":  "",
		"http://localhost:9651": "",
		"":                      "",
	} {
		t.Setenv("SHOPIFY_ORIGIN", raw)
		if got := shopify.NewDriver(nil).Origin; got != want {
			t.Errorf("SHOPIFY_ORIGIN=%q gives %q, want %q", raw, got, want)
		}
	}
}
