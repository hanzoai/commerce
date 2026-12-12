// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"encoding/json"
	"net/http"
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/models/variant"
)

func newCartID(t *testing.T, env *cartTestEnv, cl interface{}) {}

// A managed-stock variant (Inventory > 0) must never be sold past its stock,
// and a variant's own price must win over its parent product's price.
func TestStorefrontCart_StockCapAndVariantPricing(t *testing.T) {
	env := setupCartTestEnv(t)
	db := datastore.NewNamespaced(env.carbon.Namespaced(env.ctx))

	prod := product.New(db)
	prod.Name = "M3 Carbon Mirror Caps"
	prod.Slug = "m3-carbon-mirror-caps"
	prod.SKU = "CD-M3-MIRROR"
	prod.Currency = currency.EUR
	prod.Price = 29900
	prod.Available = true
	if err := prod.Create(); err != nil {
		t.Fatalf("create product: %v", err)
	}
	vari := variant.New(db)
	vari.ProductId = prod.Id()
	vari.Name = "Gloss Twill, in stock"
	vari.SKU = "CD-M3-MIRROR-GT"
	vari.Currency = currency.EUR
	vari.Price = 34900
	vari.Inventory = 2
	if err := vari.Create(); err != nil {
		t.Fatalf("create variant: %v", err)
	}

	hdr := map[string]string{"x-publishable-api-key": env.activePubTok}
	for _, coreOnly := range []bool{false, true} {
		cl := newCartClient(env.ctx, coreOnly)
		w := doJSONReq(cl, http.MethodPost, "/store/carts", "carbon.hanzo.app", `{}`, hdr)
		expectStatus(t, "create", "POST /store/carts", w, http.StatusOK)
		var created struct {
			Cart StoreCartDTO `json:"cart"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
			t.Fatal(err)
		}
		cart := "/store/carts/" + created.Cart.ID

		// Variant price (349.00), not product price (299.00).
		w = doJSONReq(cl, http.MethodPost, cart+"/line-items", "carbon.hanzo.app",
			`{"variant_id":"`+vari.Id()+`","quantity":1}`, hdr)
		expectStatus(t, "add1", "line-items", w, http.StatusOK)
		var got struct {
			Cart StoreCartDTO `json:"cart"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Cart.Items) != 1 || got.Cart.Items[0].UnitPrice != 349 && got.Cart.Items[0].UnitPrice != 34900 {
			t.Fatalf("variant price not used: %+v", got.Cart.Items)
		}

		// Second unit fits the stock of 2; a third does not.
		w = doJSONReq(cl, http.MethodPost, cart+"/line-items", "carbon.hanzo.app",
			`{"variant_id":"`+vari.Id()+`","quantity":1}`, hdr)
		expectStatus(t, "add2", "line-items", w, http.StatusOK)
		w = doJSONReq(cl, http.MethodPost, cart+"/line-items", "carbon.hanzo.app",
			`{"variant_id":"`+vari.Id()+`","quantity":1}`, hdr)
		expectStatus(t, "add3-over-stock", "line-items", w, http.StatusConflict)

		// Setting the quantity past stock is refused; within stock is accepted.
		lineID := got.Cart.Items[0].ID
		w = doJSONReq(cl, http.MethodPost, cart+"/line-items/"+lineID, "carbon.hanzo.app", `{"quantity":3}`, hdr)
		expectStatus(t, "qty3-over-stock", "line-items/:id", w, http.StatusConflict)
		w = doJSONReq(cl, http.MethodPost, cart+"/line-items/"+lineID, "carbon.hanzo.app", `{"quantity":1}`, hdr)
		expectStatus(t, "qty1", "line-items/:id", w, http.StatusOK)

		// Creating a cart with an over-stock item is refused as well.
		w = doJSONReq(cl, http.MethodPost, "/store/carts", "carbon.hanzo.app",
			`{"items":[{"variant_id":"`+vari.Id()+`","quantity":5}]}`, hdr)
		expectStatus(t, "create-over-stock", "POST /store/carts", w, http.StatusConflict)
	}
}

// Cart ids are the shopper's only credential: two carts never share one, an
// id is not derivable from another, and an unknown or foreign id is 404.
func TestStorefrontCart_OwnershipIsUnguessableCapability(t *testing.T) {
	env := setupCartTestEnv(t)
	cl := newCartClient(env.ctx, false)
	hdr := map[string]string{"x-publishable-api-key": env.activePubTok}

	ids := map[string]bool{}
	for i := 0; i < 20; i++ {
		w := doJSONReq(cl, http.MethodPost, "/store/carts", "carbon.hanzo.app", `{"email":"a@example.ie"}`, hdr)
		expectStatus(t, "create", "POST /store/carts", w, http.StatusOK)
		var r struct {
			Cart StoreCartDTO `json:"cart"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		if ids[r.Cart.ID] {
			t.Fatalf("duplicate cart id %q", r.Cart.ID)
		}
		ids[r.Cart.ID] = true
		if len(r.Cart.ID) < 16 {
			t.Fatalf("cart id %q too short to be an unguessable capability", r.Cart.ID)
		}
	}
	for _, guess := range []string{"1", "cart_1", "0", "../store", "carts"} {
		w := doJSONReq(cl, http.MethodGet, "/store/carts/"+guess, "carbon.hanzo.app", "", hdr)
		if w.Code != http.StatusNotFound {
			t.Fatalf("GET guessed id %q: got %d, want 404", guess, w.Code)
		}
	}
}
