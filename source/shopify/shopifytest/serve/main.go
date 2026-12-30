// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

// Command serve runs the Shopify test double on a loopback port:
//
//	SHOPIFY_DOUBLE_SECRET=<webhook secret> go run ./source/shopify/shopifytest/serve \
//	  -data shop.json -listen 127.0.0.1:9651 \
//	  -webhook http://127.0.0.1:8080/v1/commerce/source/shopify/webhook \
//	  -return 'http://127.0.0.1:9642/order/{cart}/confirmed'
//
// The commerce it serves is started with SHOPIFY_ORIGIN=http://127.0.0.1:9651.
// With -app and -client-id it is also the shop's admin, at /admin/apps/hanzo:
// it frames the app and signs session tokens as Shopify does, and /admin/visit
// runs the installed web pixel.
//
// It listens on loopback only.
package main

import (
	"encoding/json"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"time"

	"hanzo.ai/commerce/source/shopify/shopifytest"
)

func main() {
	file := flag.String("data", "", "JSON file of the store's contents (shopifytest.Data)")
	listen := flag.String("listen", "127.0.0.1:9651", "loopback address to serve on")
	webhook := flag.String("webhook", "", "commerce's Shopify webhook address")
	back := flag.String("return", "", "storefront address after paying; {cart} is the cart id")
	app := flag.String("app", "", "the embedded app's address, to frame at /admin/apps/hanzo")
	id := flag.String("client-id", "", "the app's client id; the secret is SHOPIFY_DOUBLE_SECRET")
	flag.Parse()

	host, _, err := net.SplitHostPort(*listen)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		log.Fatalf("shopify test double: -listen must be a loopback address, not %q", *listen)
	}
	secret := os.Getenv("SHOPIFY_DOUBLE_SECRET")
	if secret == "" || *webhook == "" {
		log.Fatal("shopify test double: SHOPIFY_DOUBLE_SECRET and -webhook are required")
	}
	raw, err := os.ReadFile(*file)
	if err != nil {
		log.Fatal(err)
	}
	var data shopifytest.Data
	if err := json.Unmarshal(raw, &data); err != nil {
		log.Fatal(err)
	}
	shop := shopifytest.New(data, secret)
	shop.Webhook, shop.Return = *webhook, *back
	shop.App, shop.ClientID = *app, *id
	log.Printf("shopify test double for %s on http://%s", data.Shop, *listen)
	srv := &http.Server{Addr: *listen, Handler: shop, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
