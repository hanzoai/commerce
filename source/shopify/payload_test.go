// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
	"hanzo.ai/commerce/source/shopify/shopifytest"
)

type shown struct {
	Order struct {
		Email  string `json:"email"`
		Test   bool   `json:"test"`
		Number int    `json:"display_id"`
		Items  []struct {
			Product string `json:"product_title"`
			Variant struct {
				Title string `json:"title"`
			} `json:"variant"`
		} `json:"items"`
		Address struct {
			First string `json:"first_name"`
			Last  string `json:"last_name"`
			Line  string `json:"address_1"`
		} `json:"shipping_address"`
		Methods []struct {
			Name  string  `json:"name"`
			Total float64 `json:"total"`
		} `json:"shipping_methods"`
	} `json:"order"`
}

// A guest pays on the checkout page: the confirmation shows the product by its
// name, the variant by its own, the email typed there, and who and how it ships.
func TestTheConfirmationShowsWhatShopifysOrderSays(t *testing.T) {
	for _, test := range []bool{false, true} {
		t.Run(fmt.Sprintf("test=%v", test), func(t *testing.T) { payAndSee(t, test) })
	}
}

func payAndSee(t *testing.T, test bool) {
	t.Helper()
	e := newShopEnv(t, hub.SyncIngestOnly)
	e.shop.Add(shopifytest.Product{ID: 50, Title: "Carbon Hoodie", Handle: "carbon-hoodie", Variants: []shopifytest.Variant{
		{ID: 501, Title: "Ash / L", SKU: "HOOD-ASH-L", Price: "40.00", Stock: 9}}})
	e.ok("products/create", e.shop.ProductPayload(50))
	b := &buyer{e: e}
	code, body := b.call(http.MethodPost, "/v1/store/carts", `{"currency_code":"eur"}`)
	var made struct {
		Cart struct{ ID string } `json:"cart"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &made) != nil {
		t.Fatalf("cart = %d %s", code, body)
	}
	b.cart = made.Cart.ID
	v := e.variant("HOOD-ASH-L").Id()
	if code, body = b.call(http.MethodPost, "/v1/store/carts/"+b.cart+"/line-items", `{"variant_id":"`+v+`","quantity":1}`); code != http.StatusOK {
		t.Fatalf("line = %d %s", code, body)
	}
	code, body = b.checkout()
	var session struct {
		URL string `json:"checkoutUrl"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &session) != nil {
		t.Fatalf("checkout = %d %s", code, body)
	}

	// The buyer's browser on the checkout page: no email was known, one is typed.
	form := url.Values{"email": {"typed@example.ie"}, "first_name": {"Niamh"}, "last_name": {"Walsh"},
		"address1": {"9 Harbour Rd"}, "city": {"Galway"}, "country": {"IE"}}
	if test {
		form.Set("test", "true")
	}
	req := httptest.NewRequest(http.MethodPost, session.URL, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	page := httptest.NewRecorder()
	e.shop.ServeHTTP(page, req)
	if said, _ := io.ReadAll(page.Body); page.Code != http.StatusOK || !strings.Contains(string(said), "orders/paid -&gt; 200") {
		t.Fatalf("pay = %d %s", page.Code, said)
	}

	code, body = b.order(b.cart)
	var got shown
	if code != http.StatusOK || json.Unmarshal([]byte(body), &got) != nil {
		t.Fatalf("order = %d %s", code, body)
	}
	o := got.Order
	if o.Number != 1001 {
		t.Fatalf("display_id = %d", o.Number)
	}
	if o.Test != test {
		t.Fatalf("test order = %v, paid as %v", o.Test, test)
	}
	if o.Email != "typed@example.ie" || len(o.Items) != 1 || o.Items[0].Product != "Carbon Hoodie" || o.Items[0].Variant.Title != "Ash / L" {
		t.Fatalf("email %q items %+v", o.Email, o.Items)
	}
	if o.Address.First != "Niamh" || o.Address.Last != "Walsh" || o.Address.Line != "9 Harbour Rd" {
		t.Fatalf("address %+v", o.Address)
	}
	if len(o.Methods) != 1 || o.Methods[0].Name != shopifytest.ShippingTitle || o.Methods[0].Total != 10 {
		t.Fatalf("shipping %+v", o.Methods)
	}
}

// A variant Shopify does not count, or sells past zero, is not sold out; one it
// counts and has none of is. Both as a webhook says it and as an import does.
func TestOnlyCountedStockSellsOut(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	e.shop.Add(shopifytest.Product{ID: 51, Title: "Print", Handle: "print", Variants: []shopifytest.Variant{
		{ID: 511, Title: "A2", SKU: "UNCOUNTED", Price: "20.00", Untracked: true},
		{ID: 512, Title: "A3", SKU: "OVERSOLD", Price: "20.00", Oversell: true},
		{ID: 513, Title: "A4", SKU: "GONE", Price: "20.00"}}})
	check := func(how string) {
		t.Helper()
		for sku, sells := range map[string]bool{"UNCOUNTED": true, "OVERSOLD": true, "GONE": false} {
			if got := e.variant(sku).Available; got != sells {
				t.Fatalf("%s: %s available = %v", how, sku, got)
			}
		}
	}
	e.ok("products/create", e.shop.ProductPayload(51))
	check("webhook")
	src, _ := hub.LookupByShop(context.Background(), hub.ProviderShopify, roShop)
	products, _, err := shopify.NewDriver(e.net.Client()).Pull(context.Background(), src, hub.SourceCredentials{AccessToken: "t"})
	if err != nil {
		t.Fatal(err)
	}
	sells := map[string]bool{}
	for _, p := range products {
		for _, v := range p.Variants {
			sells[v.SKU] = v.Available
		}
	}
	if !sells["UNCOUNTED"] || !sells["OVERSOLD"] || sells["GONE"] {
		t.Fatalf("import: %v", sells)
	}
}

// customers/update does not carry consent, and does not take away what is known.
func TestACustomerUpdateKeepsConsent(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	e.ok("customers_email_marketing_consent/update", map[string]any{"customer_id": 900, "email_address": "c@example.ie",
		"email_marketing_consent": map[string]any{"state": "subscribed"}})
	e.ok("customers/update", map[string]any{"id": 900, "email": "c@example.ie", "first_name": "Cara"})
	u := user.New(e.db)
	if ok, err := u.Query().Filter("Email=", "c@example.ie").Get(); !ok || err != nil {
		t.Fatalf("customer: %v %v", ok, err)
	}
	if u.Metadata["marketing_consent"] != "subscribed" || u.FirstName != "Cara" {
		t.Fatalf("consent %v name %q", u.Metadata["marketing_consent"], u.FirstName)
	}
}

// An order is shown by the number Shopify gave it, and two orders by two.
func TestAnOrderKeepsShopifysNumber(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	for i, n := range []int{1001, 1002} {
		e.ok("orders/paid", e.shop.Payload(shopifytest.Order{ID: 800 + i, Number: n, Updated: time.Now()}))
	}
	rows := []*order.Order{}
	if _, err := order.Query(e.db).GetAll(&rows); err != nil {
		t.Fatal(err)
	}
	got := []int{}
	for _, o := range rows {
		fresh := order.New(e.db)
		if err := fresh.Get(e.db.NewKey(o.Kind(), o.Id(), 0, nil)); err != nil {
			t.Fatal(err)
		}
		if err := fresh.Put(); err != nil {
			t.Fatal(err)
		}
		got = append(got, fresh.Number)
	}
	slices.Sort(got)
	if !slices.Equal(got, []int{1001, 1002}) {
		t.Fatalf("numbers = %v", got)
	}
}
