// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"hanzo.ai/commerce/models/stockledger"
)

// Whether stock is counted is the variant's own fact, not what its count says:
// a counted variant at zero is shown as sold out and cannot be added.
func TestSoldOut_CountedIsNotInferredFromTheCount(t *testing.T) {
	for _, c := range []struct {
		name    string
		policy  string
		stock   int
		tracked bool
		add     map[int]int // quantity -> status
	}{
		{"counted at zero", stockledger.Finite, 0, true, map[int]int{1: http.StatusConflict}},
		{"counted with two", stockledger.Finite, 2, true, map[int]int{2: http.StatusOK, 3: http.StatusConflict}},
		{"not counted", stockledger.MadeToOrder, 0, false, map[int]int{5: http.StatusOK}},
		{"keeps selling at zero", stockledger.MadeToOrder, 0, false, map[int]int{1: http.StatusOK}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := checkoutEnv(t, 1)
			f.vari.StockPolicy, f.vari.Inventory = c.policy, c.stock
			if err := f.vari.Update(); err != nil {
				t.Fatal(err)
			}
			InvalidateStoreCatalogCache("")
			shown, ok, err := StorefrontVariant(context.Background(), f.env.carbon, f.vari.Id())
			if err != nil || !ok {
				t.Fatalf("variant: %v %v", ok, err)
			}
			if shown.ManageInventory != c.tracked || (c.tracked && shown.InventoryQuantity != c.stock) {
				t.Errorf("shown managed=%v quantity=%d", shown.ManageInventory, shown.InventoryQuantity)
			}
			for qty, want := range c.add {
				w := doJSONReq(f.cl, http.MethodPost, "/store/carts", "carbon.hanzo.app",
					fmt.Sprintf(`{"items":[{"variant_id":%q,"quantity":%d}]}`, f.vari.Id(), qty), f.hdr())
				if w.Code != want {
					t.Errorf("adding %d = %d, want %d: %s", qty, w.Code, want, w.Body.String())
				}
			}
		})
	}
}
