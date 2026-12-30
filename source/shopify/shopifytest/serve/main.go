// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

// Command serve runs the Shopify test double on a loopback port, one for every
// local shop:
//
//	SHOPIFY_DOUBLE_SECRET=<the app's client secret> go run ./source/shopify/shopifytest/serve \
//	  -data <dir> -listen 127.0.0.1:9644 \
//	  -webhook http://127.0.0.1:8080/v1/commerce/source/shopify/webhook
//
// The commerce it serves is started with SHOPIFY_ORIGIN=http://127.0.0.1:9644.
// Shop <name>.myshopify.com is <dir>/<name>.myshopify.com.json, read when the
// shop is first asked for and again when it changes (its orders are kept), and is served under /<name>.myshopify.com/. The file
// is shopifytest.Data and may add:
//
//	"return"             storefront address after paying; {cart} is the cart id
//	"webhookSecretFile"  what this shop signs webhooks with; else the secret
//	"app", "clientId"    the embedded app framed at /<shop>/admin/apps/hanzo
//
// -app and -client-id are the defaults for those. It listens on loopback only.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hanzo.ai/commerce/source/shopify/shopifytest"
)

func main() {
	dir := flag.String("data", "", "directory of <shop>.myshopify.com.json files")
	listen := flag.String("listen", "127.0.0.1:9644", "loopback address to serve on")
	webhook := flag.String("webhook", "", "commerce's Shopify webhook address")
	app := flag.String("app", "", "the embedded app's address")
	id := flag.String("client-id", "", "the app's client id")
	flag.Parse()

	host, _, err := net.SplitHostPort(*listen)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		log.Fatalf("shopify test double: -listen must be a loopback address, not %q", *listen)
	}
	secret := os.Getenv("SHOPIFY_DOUBLE_SECRET")
	if secret == "" || *webhook == "" || *dir == "" {
		log.Fatal("shopify test double: SHOPIFY_DOUBLE_SECRET, -data and -webhook are required")
	}
	modified := func(name string) (time.Time, error) {
		info, err := os.Stat(filepath.Join(*dir, name+".json"))
		if err != nil {
			return time.Time{}, err
		}
		return info.ModTime(), nil
	}
	stores := &shopifytest.Stores{Modified: modified, Load: func(name string) (*shopifytest.Shop, error) {
		// name is a validated shop domain, so it names no other directory.
		raw, err := os.ReadFile(filepath.Join(*dir, name+".json"))
		if err != nil {
			return nil, err
		}
		var file struct {
			shopifytest.Data
			Return            string `json:"return"`
			WebhookSecretFile string `json:"webhookSecretFile"`
			App               string `json:"app"`
			ClientID          string `json:"clientId"`
		}
		file.App, file.ClientID = *app, *id
		if err := json.Unmarshal(raw, &file); err != nil {
			return nil, err
		}
		if file.Shop != name {
			return nil, errors.New("shopify test double: " + name + ".json is for another shop")
		}
		signs := secret
		if file.WebhookSecretFile != "" {
			b, err := os.ReadFile(file.WebhookSecretFile)
			if err != nil {
				return nil, err
			}
			signs = strings.TrimSpace(string(b))
		}
		shop := shopifytest.New(file.Data, signs)
		shop.ClientSecret, shop.Webhook, shop.Return = secret, *webhook, file.Return
		shop.App, shop.ClientID = file.App, file.ClientID
		log.Printf("shopify test double: serving %s", name)
		return shop, nil
	}}
	log.Printf("shopify test double on http://%s, shops from %s", *listen, *dir)
	srv := &http.Server{Addr: *listen, Handler: stores, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
