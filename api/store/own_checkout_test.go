// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"encoding/json"
	"net/http"
	"testing"

	checkoutApi "hanzo.ai/commerce/api/checkout"
)

// A store that takes payment itself answers its storefront's session with no
// hosted address, and only to the cart's owner.
func TestCheckoutSession_AStoreThatTakesPaymentItself(t *testing.T) {
	f := checkoutEnv(t, 5)
	checkoutApi.Route(f.cl.Router)
	cart := f.shopper(1)
	body := `{"cartId":"` + cart + `"}`
	secret, _ := cartTokens.Load(cart)

	w := doJSONReq(f.cl, http.MethodPost, "/checkout/sessions", "carbon.hanzo.app", body, f.hdr(cartTokenHeader, secret.(string)))
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("session = %d %s", w.Code, w.Body.String())
	}
	if got["sessionId"] != cart || got["checkoutUrl"] != nil {
		t.Fatalf("session = %v", got)
	}
	// Without the cart's secret, the same request names a cart that is not there.
	w = doJSONReq(f.cl, http.MethodPost, "/checkout/sessions", "carbon.hanzo.app", body, f.hdr())
	if w.Code != http.StatusNotFound {
		t.Fatalf("a stranger's session = %d %s", w.Code, w.Body.String())
	}
}
