// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	storeapi "hanzo.ai/commerce/api/store"

	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
	"hanzo.ai/commerce/source/shopify/shopifytest"
)

func splitter(id int) shopifytest.Product {
	v := func(n int, finish, side, price string, stock int) shopifytest.Variant {
		return shopifytest.Variant{ID: id*10 + n, Title: finish + " / " + side, SKU: "SPL-" + finish + "-" + side,
			Price: price, Stock: stock, Values: []string{finish, side}}
	}
	return shopifytest.Product{ID: id, Title: "Front Splitter", Handle: "front-splitter", Options: []string{"Finish", "Side"},
		Variants: []shopifytest.Variant{v(1, "Matte", "Left", "100.00", 5), v(2, "Matte", "Right", "100.00", 5),
			v(3, "Gloss", "Left", "120.00", 5), v(4, "Gloss", "Right", "120.00", 0)}}
}

type listed struct {
	Products []listedProduct
}

type listedProduct struct {
	Handle  string
	Options []struct {
		ID, Title string
		Values    []struct{ Value string }
	}
	Variants []struct {
		Title   string
		Options []struct {
			Value    string
			OptionID string `json:"option_id"`
		}
	}
}

func checkChooser(t *testing.T, e *shopEnv, how string) {
	t.Helper()
	found, err := storeapi.StorefrontProducts(context.Background(), e.org, storeapi.StorefrontProductsQuery{Limit: 50})
	raw, _ := json.Marshal(found)
	var got listed
	if err != nil || json.Unmarshal(raw, &got) != nil {
		t.Fatalf("%s: %v %s", how, err, raw)
	}
	body := string(raw)
	got.Products = slices.DeleteFunc(got.Products, func(p listedProduct) bool { return p.Handle != "front-splitter" })
	if len(got.Products) != 1 {
		t.Fatalf("%s: %s", how, body)
	}
	p := got.Products[0]
	said := []string{}
	names := map[string]string{}
	for _, o := range p.Options {
		values := []string{}
		for _, v := range o.Values {
			values = append(values, v.Value)
		}
		names[o.ID] = o.Title
		said = append(said, o.Title+"="+strings.Join(values, ","))
	}
	if strings.Join(said, ";") != "Finish=Matte,Gloss;Side=Left,Right" || len(p.Variants) != 4 {
		t.Fatalf("%s: options %v over %d variants: %s", how, said, len(p.Variants), body)
	}
	for _, v := range p.Variants {
		picked := []string{}
		for _, o := range v.Options {
			picked = append(picked, o.Value)
			if names[o.OptionID] == "" {
				t.Fatalf("%s: %s names no option of the product", how, v.Title)
			}
		}
		if strings.Join(picked, " / ") != v.Title {
			t.Fatalf("%s: variant %s picks %v", how, v.Title, picked)
		}
	}
}

// A product sold in two finishes and two sides offers both choices, however it
// arrived: by webhook or by reading the catalogue.
func TestAProductsOptionsArrive(t *testing.T) {
	t.Run("webhook", func(t *testing.T) {
		e := newShopEnv(t, hub.SyncIngestOnly)
		e.shop.Add(splitter(60))
		e.ok("products/create", e.shop.ProductPayload(60))
		checkChooser(t, e, "webhook")
	})
	t.Run("import", func(t *testing.T) {
		e := newShopEnv(t, hub.SyncIngestOnly)
		e.shop.Add(splitter(61))
		products, _, err := shopify.NewDriver(e.net.Client()).Pull(context.Background(), &hub.StoreSource{Shop: roShop}, hub.SourceCredentials{AccessToken: "t"})
		if err != nil {
			t.Fatal(err)
		}
		engine := hub.NewEngine()
		for _, p := range products {
			if p.Slug == "front-splitter" {
				if _, _, err := engine.IngestProduct(context.Background(), roOrg, e.src.SourceId, p); err != nil {
					t.Fatal(err)
				}
			}
		}
		checkChooser(t, e, "import")
	})
}

// A sold-out refusal names the product and the variant.
func TestARefusalNamesTheProductAndVariant(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	e.shop.Add(splitter(62))
	e.ok("products/create", e.shop.ProductPayload(62))
	b := e.basket("", 1, e.variant("SPL-Gloss-Left").Id())
	e.shop.Change(func(d *shopifytest.Data) {
		for i := range d.Products {
			if d.Products[i].ID == 62 {
				d.Products[i].Variants[2].Stock = 0
			}
		}
	})
	code, body := b.checkout()
	if code != http.StatusConflict || !strings.Contains(body, `Front Splitter, Gloss / Left`) {
		t.Fatalf("= %d %s", code, body)
	}
}

type discounted struct {
	Cart struct {
		Total      float64
		Promotions []struct {
			Code       string
			Applicable *bool
		}
		Estimate *struct {
			Available     bool
			Subtotal      float64
			DiscountTotal float64 `json:"discount_total"`
			Total         float64
			CurrencyCode  string `json:"currency_code"`
		} `json:"shopify_estimate"`
	}
}

// A code on the basket shows Shopify's answer and figures, or that it is
// refused; the cart's own total claims no discount.
func TestACodeShowsShopifysFigure(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	e.shop.Add(splitter(63))
	e.shop.Change(func(d *shopifytest.Data) {
		d.Discounts = []shopifytest.Discount{{ID: 1, Code: "TEN", Percentage: 0.1}}
	})
	e.ok("products/create", e.shop.ProductPayload(63))
	b := e.basket("", 2, e.variant("SPL-Matte-Left").Id())
	add := func(code string) discounted {
		status, body := b.call(http.MethodPost, "/v1/store/carts/"+b.cart, `{"promo_codes":["`+code+`"]}`)
		var got discounted
		if status != http.StatusOK || json.Unmarshal([]byte(body), &got) != nil {
			t.Fatalf("%s = %d %s", code, status, body)
		}
		return got
	}
	got := add("ten").Cart
	if len(got.Promotions) != 1 || got.Promotions[0].Applicable == nil || !*got.Promotions[0].Applicable {
		t.Fatalf("promotions %+v", got.Promotions)
	}
	est := got.Estimate
	if est == nil || !est.Available || est.Subtotal != 200 || est.DiscountTotal != 20 || est.Total != 180 || est.CurrencyCode != "eur" || got.Total != 200 {
		t.Fatalf("estimate %+v, cart total %v", est, got.Total)
	}
	got = add("NOPE").Cart
	if got.Promotions[0].Applicable == nil || *got.Promotions[0].Applicable || got.Estimate.DiscountTotal != 0 || got.Estimate.Total != 200 {
		t.Fatalf("a refused code: %+v %+v", got.Promotions, got.Estimate)
	}
	for _, c := range e.shop.Carts() {
		if len(c.Attributes) != 0 {
			t.Fatalf("an estimate named a cart: %+v", c.Attributes)
		}
	}
}
