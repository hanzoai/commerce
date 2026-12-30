package store

import (
	"encoding/json"
	"net/http"
	"testing"
)

// The buyer reads their order with the cart's secret; nobody else does.
func TestAnOrderIsReadByItsBuyerOnly(t *testing.T) {
	f := checkoutEnv(t, 5)
	w := doJSONReq(f.cl, http.MethodPost, "/store/carts", "carbon.hanzo.app",
		`{"email":"buyer@example.ie","shipping_address":{"first_name":"Ann","last_name":"Shopper","address_1":"1 Quay St","city":"Cork","country_code":"ie"}}`, f.hdr())
	expectStatus(t, "create", "POST carts", w, http.StatusOK)
	var created struct {
		Cart StoreCartDTO `json:"cart"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	id, token := created.Cart.ID, w.Header().Get("X-Cart-Token")
	mine := f.hdr("X-Cart-Token", token)
	for _, call := range [][2]string{
		{"/store/carts/" + id + "/line-items", `{"variant_id":"` + f.vari.Id() + `","quantity":1}`},
		{"/store/carts/" + id + "/shipping-methods", `{"option_id":"` + f.env.freeShip.Id() + `"}`},
		{"/store/carts/" + id + "/complete", `{"payment_method_id":"pm_card_visa"}`},
	} {
		w = doJSONReq(f.cl, http.MethodPost, call[0], "carbon.hanzo.app", call[1], mine)
		expectStatus(t, "buyer", call[0], w, http.StatusOK)
	}
	var placed struct {
		Order struct {
			ID string `json:"id"`
		} `json:"order"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &placed)
	path := "/store/orders/" + placed.Order.ID

	w = doJSONReq(f.cl, http.MethodGet, path, "carbon.hanzo.app", "", mine)
	expectStatus(t, "buyer", "GET order", w, http.StatusOK)
	var got struct {
		Order struct {
			Email string  `json:"email"`
			Total float64 `json:"total"`
			Items []any   `json:"items"`
		} `json:"order"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if got.Order.Email != "buyer@example.ie" || got.Order.Total != 1200 || len(got.Order.Items) != 1 {
		t.Fatalf("order: %s", w.Body.String())
	}
	for who, hdr := range map[string]map[string]string{
		"no secret": f.hdr(), "another secret": f.hdr("X-Cart-Token", "not-the-secret"),
	} {
		// A fresh client: it has none of the buyer's cookies.
		w = doJSONReq(newCartClient(f.env.ctx, false), http.MethodGet, path, "carbon.hanzo.app", "", hdr)
		expectStatus(t, who, "GET order", w, http.StatusNotFound)
	}
}
