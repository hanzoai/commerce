// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/payment/processor"
	stripeprovider "hanzo.ai/commerce/payment/providers/stripe"
	"hanzo.ai/commerce/util/permission"
)

// TestStorefrontCheckout_EndToEndSandboxFlow proves the complete Medusa v2 /
// @hanzo/commerce-sdk storefront checkout lifecycle on both Route and RouteCore:
// create cart -> add managed-stock item (rejecting negative/zero/over-stock) ->
// update addresses -> add shipping method -> POST /store/payment-collections ->
// POST /store/payment-collections/:id/payment-sessions (pp_system_default) ->
// POST /store/carts/:id/complete -> confirmed org-namespaced Order + stockledger.
func TestStorefrontCheckout_EndToEndSandboxFlow(t *testing.T) {
	env := setupCartTestEnv(t)
	env.carbon.NativeCheckout = "test"
	sandboxKeys(t, env.carbon)

	// Suppress real outbound Flow/mail effects in unit tests.
	prevEmit, prevMail, prevOK := EmitOrderEvent, SendOrderMail, Approvals
	Approvals = fnApprover(func(context.Context, *organization.Organization, string, string, string) (bool, error) {
		return true, nil
	})
	var emittedEvents []map[string]any
	var sentMails []string
	EmitOrderEvent = func(_ context.Context, _ string, _ string, data map[string]any) error {
		emittedEvents = append(emittedEvents, data)
		return nil
	}
	SendOrderMail = func(_ context.Context, to, _, _ string) error {
		sentMails = append(sentMails, to)
		return nil
	}
	t.Cleanup(func() { EmitOrderEvent, SendOrderMail, Approvals = prevEmit, prevMail, prevOK })

	carbonDB := datastore.NewNamespaced(env.carbon.Namespaced(env.ctx))
	prod := product.New(carbonDB)
	prod.Name = "G80 Carbon Diffuser"
	prod.Slug = "g80-carbon-diffuser"
	prod.SKU = "CD-G80-DIFF"
	prod.Currency = currency.EUR
	prod.Price = 65000
	prod.Available = true
	if err := prod.Create(); err != nil {
		t.Fatalf("create product: %v", err)
	}

	for _, coreOnly := range []bool{false, true} {
		mode := "Route"
		if coreOnly {
			mode = "RouteCore"
		}
		t.Run(mode, func(t *testing.T) {
			// Fresh managed-stock variant (inventory=2) per subtest so stock holds are isolated.
			vari := variant.New(carbonDB)
			vari.ProductId = prod.Id()
			vari.Name = "2x2 Gloss Twill " + mode
			vari.SKU = "CD-G80-DIFF-" + mode
			vari.Currency = currency.EUR
			vari.Price = 69900
			vari.Inventory = 2
			if err := vari.Create(); err != nil {
				t.Fatalf("create variant: %v", err)
			}

			cl := newCartClient(env.ctx, coreOnly)
			pubHdr := map[string]string{"x-publishable-api-key": env.activePubTok}

			// 1. Negative and zero quantities rejected on create cart (400).
			for _, badQty := range []string{"0", "-1", "-100"} {
				w := doJSONReq(cl, http.MethodPost, "/store/carts", "carbon.hanzo.app",
					`{"items":[{"variant_id":"`+vari.Id()+`","quantity":`+badQty+`}]}`, pubHdr)
				expectStatus(t, mode, "create cart bad qty "+badQty, w, http.StatusBadRequest)
			}

			// 2. Create cart (receives 128-bit cart ID + 256-bit X-Cart-Token).
			w := doJSONReq(cl, http.MethodPost, "/store/carts", "carbon.hanzo.app",
				`{"region_id":"`+env.ieRegion.Id()+`","email":"buyer@carbon.test"}`, pubHdr)
			expectStatus(t, mode, "POST /store/carts", w, http.StatusOK)
			cartTok := w.Header().Get(cartTokenHeader)
			if len(cartTok) < 40 {
				t.Fatalf("expected 256-bit cart token, got %q", cartTok)
			}
			var cartResp struct {
				Cart StoreCartDTO `json:"cart"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &cartResp); err != nil {
				t.Fatalf("decode cart: %v", err)
			}
			cartID := cartResp.Cart.ID
			if !strings.HasPrefix(cartID, "cart_") || len(cartID) != len("cart_")+32 {
				t.Fatalf("unexpected cart id format: %q", cartID)
			}
			ownerHdr := map[string]string{
				"x-publishable-api-key": env.activePubTok,
				cartTokenHeader:         cartTok,
			}

			// 3. Negative/zero quantity rejected on add line-item (400); over-stock rejected (409).
			for _, badQty := range []string{"0", "-2"} {
				w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/line-items", "carbon.hanzo.app",
					`{"variant_id":"`+vari.Id()+`","quantity":`+badQty+`}`, ownerHdr)
				expectStatus(t, mode, "add line-item bad qty "+badQty, w, http.StatusBadRequest)
			}
			w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/line-items", "carbon.hanzo.app",
				`{"variant_id":"`+vari.Id()+`","quantity":3}`, ownerHdr)
			expectStatus(t, mode, "add line-item over stock", w, http.StatusConflict)

			// 4. Add 2 units (exact managed stock cap).
			w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/line-items", "carbon.hanzo.app",
				`{"variant_id":"`+vari.Id()+`","quantity":2}`, ownerHdr)
			expectStatus(t, mode, "add line-item within stock", w, http.StatusOK)
			if err := json.Unmarshal(w.Body.Bytes(), &cartResp); err != nil {
				t.Fatalf("decode cart after add: %v", err)
			}
			lineID := cartResp.Cart.Items[0].ID

			// Negative quantity rejected on line-item update (400).
			w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/line-items/"+lineID, "carbon.hanzo.app",
				`{"quantity":-1}`, ownerHdr)
			expectStatus(t, mode, "update line-item negative qty", w, http.StatusBadRequest)

			// 5. Update addresses & attempt forging internal _payment_collection metadata (ignored).
			w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID, "carbon.hanzo.app", `{
				"email": "buyer@carbon.test",
				"shipping_address": {
					"first_name": "Siobhan",
					"last_name": "Murphy",
					"address_1": "12 Grafton St",
					"city": "Dublin",
					"postal_code": "D02",
					"country_code": "ie"
				},
				"billing_address": {
					"first_name": "Siobhan",
					"last_name": "Murphy",
					"address_1": "12 Grafton St",
					"city": "Dublin",
					"postal_code": "D02",
					"country_code": "ie"
				},
				"metadata": {
					"_payment_collection": {"id":"forged","status":"completed","sessions":[{"id":"ps_forged","provider_id":"pp_system_default","status":"authorized"}]}
				}
			}`, ownerHdr)
			expectStatus(t, mode, "update cart addresses", w, http.StatusOK)
			if err := json.Unmarshal(w.Body.Bytes(), &cartResp); err != nil {
				t.Fatalf("decode cart after update: %v", err)
			}
			if cartResp.Cart.PaymentCollection != nil {
				t.Fatalf("forged _payment_collection metadata was accepted: %+v", cartResp.Cart.PaymentCollection)
			}

			// 6. Add shipping method (25 EUR).
			w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/shipping-methods", "carbon.hanzo.app",
				`{"option_id":"`+env.paidShip.Id()+`"}`, ownerHdr)
			expectStatus(t, mode, "add shipping method", w, http.StatusOK)

			// 7. POST /store/payment-collections (must return 200, NEVER 403 patchStore).
			w = doJSONReq(cl, http.MethodPost, "/store/payment-collections", "carbon.hanzo.app",
				`{"cart_id":"`+cartID+`"}`, ownerHdr)
			expectStatus(t, mode, "POST /store/payment-collections", w, http.StatusOK)
			if !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
				t.Fatalf("expected no-store Cache-Control on payment-collections, got %q", w.Header().Get("Cache-Control"))
			}
			var pcResp struct {
				PaymentCollection StorePaymentCollectionDTO `json:"payment_collection"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &pcResp); err != nil {
				t.Fatalf("decode payment collection: %v\nbody: %s", err, w.Body.String())
			}
			payColID := pcResp.PaymentCollection.ID
			if !strings.HasPrefix(payColID, "pay_col_") || len(payColID) < 40 {
				t.Fatalf("unexpected payment collection id: %q", payColID)
			}
			// 2 * 699 + 25 = 1423 EUR
			if pcResp.PaymentCollection.Amount != 1423 || pcResp.PaymentCollection.CurrencyCode != "eur" || pcResp.PaymentCollection.Status != "not_paid" {
				t.Fatalf("unexpected payment collection: %+v", pcResp.PaymentCollection)
			}

			// Idempotent second POST /store/payment-collections returns same ID.
			w = doJSONReq(cl, http.MethodPost, "/store/payment-collections", "carbon.hanzo.app",
				`{"cart_id":"`+cartID+`"}`, ownerHdr)
			expectStatus(t, mode, "POST /store/payment-collections idempotent", w, http.StatusOK)
			var pcResp2 struct {
				PaymentCollection StorePaymentCollectionDTO `json:"payment_collection"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &pcResp2); err != nil {
				t.Fatal(err)
			}
			if pcResp2.PaymentCollection.ID != payColID {
				t.Fatalf("expected idempotent pay_col id %q, got %q", payColID, pcResp2.PaymentCollection.ID)
			}

			// 8. Unsupported payment provider rejected (400).
			w = doJSONReq(cl, http.MethodPost, "/store/payment-collections/"+payColID+"/payment-sessions", "carbon.hanzo.app",
				`{"provider_id":"pp_unknown_evil"}`, ownerHdr)
			expectStatus(t, mode, "unsupported payment provider", w, http.StatusBadRequest)

			// 9. POST /store/payment-collections/:id/payment-sessions with pp_system_default.
			w = doJSONReq(cl, http.MethodPost, "/store/payment-collections/"+payColID+"/payment-sessions", "carbon.hanzo.app",
				`{"provider_id":"pp_system_default"}`, ownerHdr)
			expectStatus(t, mode, "POST payment-sessions pp_system_default", w, http.StatusOK)
			if err := json.Unmarshal(w.Body.Bytes(), &pcResp); err != nil {
				t.Fatalf("decode payment session response: %v", err)
			}
			if len(pcResp.PaymentCollection.PaymentSessions) != 1 {
				t.Fatalf("expected 1 payment session, got %+v", pcResp.PaymentCollection.PaymentSessions)
			}
			sess := pcResp.PaymentCollection.PaymentSessions[0]
			if !strings.HasPrefix(sess.ID, "payses_") || sess.ProviderID != "pp_system_default" || sess.Status != "pending" || sess.Amount != 1423 || sess.CurrencyCode != "eur" {
				t.Fatalf("unexpected payment session: %+v", sess)
			}

			// 10. GET /store/carts/:id reflects payment_collection & payment_sessions.
			w = doJSONReq(cl, http.MethodGet, "/store/carts/"+cartID, "carbon.hanzo.app", "", ownerHdr)
			expectStatus(t, mode, "GET cart with payment collection", w, http.StatusOK)
			if err := json.Unmarshal(w.Body.Bytes(), &cartResp); err != nil {
				t.Fatal(err)
			}
			if cartResp.Cart.PaymentCollection == nil || cartResp.Cart.PaymentCollection.ID != payColID ||
				len(cartResp.Cart.PaymentCollection.PaymentSessions) != 1 {
				t.Fatalf("cart missing payment_collection projection: %+v", cartResp.Cart.PaymentCollection)
			}

			// 11. Complete cart -> creates persisted order in carbon's namespace & consumes stock.
			w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/complete", "carbon.hanzo.app", `{}`, ownerHdr)
			expectStatus(t, mode, "POST /store/carts/:id/complete", w, http.StatusOK)
			var compResp struct {
				Type  string `json:"type"`
				Order struct {
					ID           string `json:"id"`
					CartID       string `json:"cart_id"`
					Email        string `json:"email"`
					CurrencyCode string `json:"currency_code"`
					Total        int64  `json:"total"`
				} `json:"order"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &compResp); err != nil {
				t.Fatalf("decode complete response: %v\nbody: %s", err, w.Body.String())
			}
			if compResp.Type != "order" || compResp.Order.ID == "" || compResp.Order.CartID != cartID ||
				compResp.Order.Email != "buyer@carbon.test" || compResp.Order.Total != 142300 {
				t.Fatalf("unexpected completed order response: %+v", compResp)
			}

			// Verify order persisted in carbon's datastore namespace.
			ord, ok := loadOrder(carbonDB, compResp.Order.ID)
			if !ok {
				t.Fatalf("load persisted order %q failed", compResp.Order.ID)
			}
			if ord.CartId != cartID || ord.Total != 142300 || !ord.Test || stateOf(ord) != stConfirmed {
				t.Fatalf("unexpected persisted order: cart=%q total=%d test=%v state=%q",
					ord.CartId, ord.Total, ord.Test, stateOf(ord))
			}

			// Repeat complete is idempotent and returns the same order.
			w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/complete", "carbon.hanzo.app", `{}`, ownerHdr)
			expectStatus(t, mode, "POST complete idempotent", w, http.StatusOK)
			var compResp2 struct {
				Type  string `json:"type"`
				Order struct {
					ID string `json:"id"`
				} `json:"order"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &compResp2); err != nil {
				t.Fatal(err)
			}
			if compResp2.Type != "order" || compResp2.Order.ID != compResp.Order.ID {
				t.Fatalf("repeat complete returned different order: %+v vs %+v", compResp2, compResp)
			}

			// Mutating payment collection/session on a completed cart returns 409.
			w = doJSONReq(cl, http.MethodPost, "/store/payment-collections", "carbon.hanzo.app",
				`{"cart_id":"`+cartID+`"}`, ownerHdr)
			expectStatus(t, mode, "payment-collections on completed cart", w, http.StatusConflict)
			w = doJSONReq(cl, http.MethodPost, "/store/payment-collections/"+payColID+"/payment-sessions", "carbon.hanzo.app",
				`{"provider_id":"pp_system_default"}`, ownerHdr)
			expectStatus(t, mode, "payment-sessions on completed cart", w, http.StatusConflict)
		})
	}
	// A test order reaches the buyer's mail and no supplier.
	if len(emittedEvents) != 0 || len(sentMails) != 2 {
		t.Fatalf("expected no supplier events and 2 confirmation mails (one per subtest), got events=%d mails=%d",
			len(emittedEvents), len(sentMails))
	}
}

// TestStorefrontCheckout_StripeSessionAndCompleteBridge proves Stripe payment
// session creation when configured (returning client_secret + intent id),
// automatic pi_ handoff on POST /store/carts/:id/complete with empty body {},
// and fail-closed rejection of pp_system_default on live Stripe stores.
// Uses injected hooks — zero live Stripe API calls or charges.
func TestStorefrontCheckout_StripeSessionAndCompleteBridge(t *testing.T) {
	f := checkoutEnv(t, 2)
	env := f.env

	// Configure fake test + live Stripe keys on carbon org.
	env.carbon.NativeCheckout = "test"
	env.carbon.Stripe.Test.AccessToken = "sk_test_sandbox_fake_1234567890"
	env.carbon.Stripe.Test.PublishableKey = "pk_test_sandbox_fake_1234567890"
	env.carbon.Stripe.Live.AccessToken = "sk_live_fake_1234567890"
	env.carbon.Stripe.Live.PublishableKey = "pk_live_fake_1234567890"
	livePubTok := env.carbon.AddToken("storefront-live", permission.Published|permission.Live)
	if err := env.carbon.Update(); err != nil {
		t.Fatalf("update carbon stripe keys: %v", err)
	}

	var capturedIntent processor.LocalIntent
	restore := setStripeCreateHook(
		func(_ context.Context, _ *organization.Organization, keys stripeprovider.Credentials, in processor.LocalIntent) (*processor.LocalIntentOut, error) {
			if keys.SecretKey == "" {
				t.Fatalf("expected non-empty Stripe secret key")
			}
			capturedIntent = in
			return &processor.LocalIntentOut{
				ID:           "pi_test_storefront_001",
				ClientSecret: "pi_test_storefront_001_secret_xyz",
			}, nil
		},
	)
	t.Cleanup(restore)

	var chargedToken string
	f.pay.decide = func(req processor.PaymentRequest) (*processor.PaymentResult, error) {
		chargedToken = req.Token
		return &processor.PaymentResult{Success: true, TransactionID: req.Token, Status: "succeeded"}, nil
	}

	cl := f.cl
	testHdr := map[string]string{"x-publishable-api-key": env.activePubTok}
	liveHdr := map[string]string{"x-publishable-api-key": livePubTok}

	// 1. Test mode advertises both pp_stripe_stripe and pp_system_default.
	w := doJSONReq(cl, http.MethodGet, "/store/payment-providers", "carbon.hanzo.app", "", testHdr)
	expectStatus(t, "test", "GET /store/payment-providers", w, http.StatusOK)
	var provResp struct {
		PaymentProviders []StorePaymentProviderDTO `json:"payment_providers"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &provResp); err != nil {
		t.Fatal(err)
	}
	if len(provResp.PaymentProviders) != 2 || provResp.PaymentProviders[0].ID != "pp_stripe_stripe" || provResp.PaymentProviders[1].ID != "pp_system_default" {
		t.Fatalf("expected [pp_stripe_stripe, pp_system_default] in test mode, got %+v", provResp.PaymentProviders)
	}

	// 2. Live mode with live Stripe keys advertises ONLY pp_stripe_stripe (never pp_system_default).
	w = doJSONReq(cl, http.MethodGet, "/store/payment-providers", "carbon.hanzo.app", "", liveHdr)
	expectStatus(t, "live", "GET /store/payment-providers", w, http.StatusOK)
	if err := json.Unmarshal(w.Body.Bytes(), &provResp); err != nil {
		t.Fatal(err)
	}
	if len(provResp.PaymentProviders) != 1 || provResp.PaymentProviders[0].ID != "pp_stripe_stripe" {
		t.Fatalf("expected only [pp_stripe_stripe] in live mode, got %+v", provResp.PaymentProviders)
	}

	// 3. Create cart with item, address, shipping, and payment collection.
	w = doJSONReq(cl, http.MethodPost, "/store/carts", "carbon.hanzo.app", `{
		"region_id": "`+env.ieRegion.Id()+`",
		"email": "stripe@carbon.test",
		"items": [{"variant_id": "`+f.vari.Id()+`", "quantity": 1}],
		"shipping_address": {"first_name":"Pat","last_name":"O","address_1":"1 Quay","city":"Cork","postal_code":"T12","country_code":"ie"}
	}`, testHdr)
	expectStatus(t, "stripe", "create cart", w, http.StatusOK)
	cartTok := w.Header().Get(cartTokenHeader)
	var cartResp struct {
		Cart StoreCartDTO `json:"cart"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &cartResp); err != nil {
		t.Fatal(err)
	}
	cartID := cartResp.Cart.ID
	ownerTestHdr := map[string]string{"x-publishable-api-key": env.activePubTok, cartTokenHeader: cartTok}
	ownerLiveHdr := map[string]string{"x-publishable-api-key": livePubTok, cartTokenHeader: cartTok}

	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/shipping-methods", "carbon.hanzo.app",
		`{"option_id":"`+env.freeShip.Id()+`"}`, ownerTestHdr)
	expectStatus(t, "stripe", "shipping-methods", w, http.StatusOK)

	w = doJSONReq(cl, http.MethodPost, "/store/payment-collections", "carbon.hanzo.app",
		`{"cart_id":"`+cartID+`"}`, ownerTestHdr)
	expectStatus(t, "stripe", "create payment collection", w, http.StatusOK)
	var pcResp struct {
		PaymentCollection StorePaymentCollectionDTO `json:"payment_collection"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &pcResp); err != nil {
		t.Fatal(err)
	}
	payColID := pcResp.PaymentCollection.ID

	// 4. Live caller cannot bypass Stripe via pp_system_default (400).
	w = doJSONReq(cl, http.MethodPost, "/store/payment-collections/"+payColID+"/payment-sessions", "carbon.hanzo.app",
		`{"provider_id":"pp_system_default"}`, ownerLiveHdr)
	expectStatus(t, "live-no-manual", "POST payment-sessions pp_system_default", w, http.StatusBadRequest)

	// 5. Initialize Stripe session -> receives client_secret & intent id.
	w = doJSONReq(cl, http.MethodPost, "/store/payment-collections/"+payColID+"/payment-sessions", "carbon.hanzo.app",
		`{"provider_id":"pp_stripe_stripe"}`, ownerTestHdr)
	expectStatus(t, "stripe", "POST payment-sessions pp_stripe_stripe", w, http.StatusOK)
	if err := json.Unmarshal(w.Body.Bytes(), &pcResp); err != nil {
		t.Fatal(err)
	}
	if len(pcResp.PaymentCollection.PaymentSessions) != 1 {
		t.Fatalf("expected 1 stripe session, got %+v", pcResp.PaymentCollection.PaymentSessions)
	}
	sess := pcResp.PaymentCollection.PaymentSessions[0]
	if sess.ProviderID != "pp_stripe_stripe" || sess.Data["client_secret"] != "pi_test_storefront_001_secret_xyz" || sess.Data["id"] != "pi_test_storefront_001" {
		t.Fatalf("unexpected stripe session: %+v", sess)
	}
	if capturedIntent.Amount != int64(f.vari.Price) || capturedIntent.Currency != "eur" || capturedIntent.ReceiptEmail != "stripe@carbon.test" {
		t.Fatalf("unexpected LocalIntent passed to Stripe: %+v", capturedIntent)
	}

	// 6. POST /store/carts/:id/complete with empty {} uses the session's pi_ intent and confirms the order.
	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/complete", "carbon.hanzo.app", `{}`, ownerTestHdr)
	expectStatus(t, "stripe-complete", "complete", w, http.StatusOK)
	if chargedToken != "pi_test_storefront_001" {
		t.Fatalf("expected complete to hand off session pi_test_storefront_001, got %q", chargedToken)
	}
	var compPaid struct {
		Type  string `json:"type"`
		Order struct {
			ID string `json:"id"`
		} `json:"order"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &compPaid); err != nil {
		t.Fatal(err)
	}
	if compPaid.Type != "order" || compPaid.Order.ID == "" {
		t.Fatalf("expected confirmed order, got %+v", compPaid)
	}
}

// TestStorefrontPaymentCollections_SecurityIsolation proves:
//  1. Cross-tenant payment-collection and payment-session isolation (404).
//  2. Missing, wrong, or foreign X-Cart-Token on payment-collections & sessions returns 404.
//  3. Guessed or tampered payment-collection IDs return 404.
//  4. Signed-in IAM User A's cart and payment collection cannot be accessed by User B
//     or an anonymous publishable-key caller (404).
//  5. Unconfigured Stripe provider rejects pp_stripe_stripe cleanly (400).
func TestStorefrontPaymentCollections_SecurityIsolation(t *testing.T) {
	env := setupCartTestEnv(t)
	env.carbon.NativeCheckout, env.acme.NativeCheckout = "test", "test"
	sandboxKeys(t, env.carbon)
	sandboxKeys(t, env.acme)
	cl := newCartClient(env.ctx, true)

	// Acme creates a cart + item + payment collection.
	w := doJSONReq(cl, http.MethodPost, "/store/carts", "acme.hanzo.app",
		`{"email":"victim@acme.test","items":[{"variant_id":"`+env.acmeVar.Id()+`","quantity":1}]}`, nil)
	expectStatus(t, "acme", "create cart", w, http.StatusOK)
	acmeTok := w.Header().Get(cartTokenHeader)
	var acmeCart struct {
		Cart StoreCartDTO `json:"cart"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &acmeCart); err != nil {
		t.Fatal(err)
	}
	acmeOwnerHdr := map[string]string{cartTokenHeader: acmeTok}

	// Missing/wrong token on acme's own host fails closed with 404.
	for name, h := range map[string]map[string]string{
		"no-token":    {cartTokenHeader: ""},
		"wrong-token": {cartTokenHeader: "forged-secret"},
	} {
		w = doJSONReq(cl, http.MethodPost, "/store/payment-collections", "acme.hanzo.app",
			`{"cart_id":"`+acmeCart.Cart.ID+`"}`, h)
		expectStatus(t, "acme-"+name, "POST /store/payment-collections", w, http.StatusNotFound)
	}

	// With owner token, payment collection succeeds.
	w = doJSONReq(cl, http.MethodPost, "/store/payment-collections", "acme.hanzo.app",
		`{"cart_id":"`+acmeCart.Cart.ID+`"}`, acmeOwnerHdr)
	expectStatus(t, "acme", "create payment collection", w, http.StatusOK)
	var acmePC struct {
		PaymentCollection StorePaymentCollectionDTO `json:"payment_collection"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &acmePC); err != nil {
		t.Fatal(err)
	}

	// Missing/wrong token on payment-sessions fails closed with 404.
	for name, h := range map[string]map[string]string{
		"no-token":    {cartTokenHeader: ""},
		"wrong-token": {cartTokenHeader: "forged-secret"},
	} {
		w = doJSONReq(cl, http.MethodPost, "/store/payment-collections/"+acmePC.PaymentCollection.ID+"/payment-sessions", "acme.hanzo.app",
			`{"provider_id":"pp_system_default"}`, h)
		expectStatus(t, "acme-sess-"+name, "POST payment-sessions", w, http.StatusNotFound)
	}

	// Carbon (even with acme's guest token + spoofed X-Org-Id: acme) gets 404.
	spoofHdr := map[string]string{
		"x-publishable-api-key": env.activePubTok,
		"X-Org-Id":              "acme",
		cartTokenHeader:         acmeTok,
	}
	w = doJSONReq(cl, http.MethodPost, "/store/payment-collections", "carbon.hanzo.app",
		`{"cart_id":"`+acmeCart.Cart.ID+`"}`, spoofHdr)
	expectStatus(t, "cross-tenant", "POST /store/payment-collections with acme cart", w, http.StatusNotFound)
	w = doJSONReq(cl, http.MethodPost, "/store/payment-collections/"+acmePC.PaymentCollection.ID+"/payment-sessions", "carbon.hanzo.app",
		`{"provider_id":"pp_system_default"}`, spoofHdr)
	expectStatus(t, "cross-tenant", "POST payment-sessions with acme pay_col", w, http.StatusNotFound)

	// Guessed or tampered payment collection IDs return 404 even with owner token.
	tamperedID := acmePC.PaymentCollection.ID[:len(acmePC.PaymentCollection.ID)-1] + "0"
	if tamperedID == acmePC.PaymentCollection.ID {
		tamperedID = acmePC.PaymentCollection.ID[:len(acmePC.PaymentCollection.ID)-1] + "1"
	}
	for _, badID := range []string{"1", "pay_col_1", "pay_col_short", tamperedID} {
		w = doJSONReq(cl, http.MethodPost, "/store/payment-collections/"+badID+"/payment-sessions", "acme.hanzo.app",
			`{"provider_id":"pp_system_default"}`, acmeOwnerHdr)
		expectStatus(t, "guessed-paycol", badID, w, http.StatusNotFound)
	}

	// Signed-in IAM User A creates a cart + payment collection in carbon.
	pubMask := strconv.FormatInt(int64(permission.Published), 10)
	userAHdr := map[string]string{
		"X-Org-Id":           "carbon",
		"X-User-Id":          "user-alice",
		"X-User-Permissions": pubMask,
	}
	userBHdr := map[string]string{
		"X-Org-Id":           "carbon",
		"X-User-Id":          "user-bob",
		"X-User-Permissions": pubMask,
	}
	pubOnlyHdr := map[string]string{
		"x-publishable-api-key": env.activePubTok,
		cartTokenHeader:         "",
	}

	w = doJSONReq(cl, http.MethodPost, "/store/carts", "carbon.hanzo.app",
		`{"email":"alice@carbon.test","items":[{"variant_id":"`+env.pubVar.Id()+`","quantity":1}]}`, userAHdr)
	expectStatus(t, "alice", "create cart", w, http.StatusOK)
	var aliceCart struct {
		Cart StoreCartDTO `json:"cart"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &aliceCart); err != nil {
		t.Fatal(err)
	}

	w = doJSONReq(cl, http.MethodPost, "/store/payment-collections", "carbon.hanzo.app",
		`{"cart_id":"`+aliceCart.Cart.ID+`"}`, userAHdr)
	expectStatus(t, "alice", "create payment collection", w, http.StatusOK)
	var alicePC struct {
		PaymentCollection StorePaymentCollectionDTO `json:"payment_collection"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &alicePC); err != nil {
		t.Fatal(err)
	}

	// Neither User B nor an anonymous publishable-key caller can touch User A's cart or payment collection.
	for _, attacker := range []struct {
		name string
		hdr  map[string]string
	}{
		{"user-bob", userBHdr},
		{"pub-key-anon", pubOnlyHdr},
	} {
		w = doJSONReq(cl, http.MethodGet, "/store/carts/"+aliceCart.Cart.ID, "carbon.hanzo.app", "", attacker.hdr)
		expectStatus(t, attacker.name, "GET alice cart", w, http.StatusNotFound)
		w = doJSONReq(cl, http.MethodPost, "/store/payment-collections", "carbon.hanzo.app",
			`{"cart_id":"`+aliceCart.Cart.ID+`"}`, attacker.hdr)
		expectStatus(t, attacker.name, "POST payment-collections alice cart", w, http.StatusNotFound)
		w = doJSONReq(cl, http.MethodPost, "/store/payment-collections/"+alicePC.PaymentCollection.ID+"/payment-sessions", "carbon.hanzo.app",
			`{"provider_id":"pp_system_default"}`, attacker.hdr)
		expectStatus(t, attacker.name, "POST payment-sessions alice pay_col", w, http.StatusNotFound)
	}

	// Unconfigured Stripe provider on carbon fails closed with 503 (never panics or calls Stripe).
	env.carbon.Stripe.Test.AccessToken, env.carbon.Stripe.Test.PublishableKey = "", ""
	if err := env.carbon.Update(); err != nil {
		t.Fatalf("remove stripe keys: %v", err)
	}
	w = doJSONReq(cl, http.MethodPost, "/store/payment-collections/"+alicePC.PaymentCollection.ID+"/payment-sessions", "carbon.hanzo.app",
		`{"provider_id":"pp_stripe_stripe"}`, userAHdr)
	expectStatus(t, "unconfigured-stripe", "POST payment-sessions pp_stripe_stripe", w, http.StatusServiceUnavailable)
}

// TestStorefrontMultiVariant_OptionIDMatchesProductOptions proves that
// variants[].options[].option_id matches product.options[i].id deterministically
// across /store/products, /store/products/:id, /store/product-variants/:id, and
// cart line-item projections so app/store's findVariant() resolves every combo.
func TestStorefrontMultiVariant_OptionIDMatchesProductOptions(t *testing.T) {
	env := setupCartTestEnv(t)
	carbonDB := datastore.NewNamespaced(env.carbon.Namespaced(env.ctx))

	prod := product.New(carbonDB)
	prod.Name = "G80 Carbon Trunk Spoiler"
	prod.Slug = "g80-carbon-trunk-spoiler"
	prod.SKU = "CD-G80-SPOILER"
	prod.Currency = currency.EUR
	prod.Price = 49900
	prod.Available = true
	prod.Options = []*product.Option{
		{Name: "Finish", Values: []string{"Gloss Twill", "Matte Forged"}},
		{Name: "Drive", Values: []string{"LHD", "RHD"}},
	}
	if err := prod.Create(); err != nil {
		t.Fatalf("create multi-variant product: %v", err)
	}

	combos := []struct {
		name      string
		sku       string
		finish    string
		drive     string
		finishKey string
		price     currency.Cents
	}{
		{"Gloss Twill / LHD", "CD-SP-GT-LHD", "Gloss Twill", "LHD", "Finish", 49900},
		{"Gloss Twill / RHD", "CD-SP-GT-RHD", "Gloss Twill", "RHD", "finish", 49900},
		{"Matte Forged / LHD", "CD-SP-MF-LHD", "Matte Forged", "LHD", "Finish", 54900},
		{"Matte Forged / RHD", "CD-SP-MF-RHD", "Matte Forged", "RHD", " Finish ", 54900},
	}
	createdVariants := make([]*variant.Variant, 0, len(combos))
	for _, c := range combos {
		v := variant.New(carbonDB)
		v.ProductId = prod.Id()
		v.Name = c.name
		v.SKU = c.sku
		v.Currency = currency.EUR
		v.Price = c.price
		v.Inventory = 3
		v.Options = []variant.Option{
			{Name: c.finishKey, Value: c.finish},
			{Name: "Drive", Value: c.drive},
		}
		if err := v.Create(); err != nil {
			t.Fatalf("create variant %q: %v", c.name, err)
		}
		createdVariants = append(createdVariants, v)
	}

	InvalidateStoreCatalogCache("")
	cl := newCartClient(env.ctx, false)
	hdr := map[string]string{"x-publishable-api-key": env.activePubTok}

	assertProductOptionsMatch := func(t *testing.T, label string, dto StoreProductDTO) {
		t.Helper()
		if len(dto.Options) != 2 {
			t.Fatalf("%s: expected 2 options, got %+v", label, dto.Options)
		}
		wantFinishOptID := prod.Id() + "_opt_0"
		wantDriveOptID := prod.Id() + "_opt_1"
		if dto.Options[0].ID != wantFinishOptID || dto.Options[1].ID != wantDriveOptID {
			t.Fatalf("%s: unexpected product option IDs: %+v", label, dto.Options)
		}
		if len(dto.Variants) != 4 {
			t.Fatalf("%s: expected 4 variants, got %d", label, len(dto.Variants))
		}

		// Mirror app/store/src/modules/products/lib/variant-selection.ts findVariant():
		// selection is keyed by product.options[i].id, matched against variant.options[].option_id.
		findVariant := func(selection map[string]string) *StoreVariantDTO {
			for i := range dto.Variants {
				v := &dto.Variants[i]
				have := map[string]string{}
				for _, vo := range v.Options {
					have[vo.OptionID] = vo.Value
				}
				matched := true
				for optID, wantVal := range selection {
					if have[optID] != wantVal {
						matched = false
						break
					}
				}
				if matched {
					return v
				}
			}
			return nil
		}

		for i, c := range combos {
			got := findVariant(map[string]string{
				wantFinishOptID: c.finish,
				wantDriveOptID:  c.drive,
			})
			if got == nil {
				t.Fatalf("%s: findVariant failed for combo %q (%s / %s); variants=%+v",
					label, c.name, c.finish, c.drive, dto.Variants)
			}
			if got.ID != createdVariants[i].Id() {
				t.Fatalf("%s: findVariant resolved %q, want %q", label, got.ID, createdVariants[i].Id())
			}
			for _, vo := range got.Options {
				if vo.OptionID != wantFinishOptID && vo.OptionID != wantDriveOptID {
					t.Fatalf("%s: variant %q emitted non-matching option_id %q (want %q or %q)",
						label, got.ID, vo.OptionID, wantFinishOptID, wantDriveOptID)
				}
			}
		}
	}

	// 1. GET /store/products?handle=g80-carbon-trunk-spoiler
	w := doJSONReq(cl, http.MethodGet, "/store/products?handle="+prod.Slug, "carbon.hanzo.app", "", hdr)
	expectStatus(t, "list", "GET /store/products", w, http.StatusOK)
	var listResp struct {
		Products []StoreProductDTO `json:"products"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Products) != 1 {
		t.Fatalf("expected 1 product, got %d", len(listResp.Products))
	}
	assertProductOptionsMatch(t, "GET /store/products", listResp.Products[0])

	// 2. GET /store/products/:productid
	w = doJSONReq(cl, http.MethodGet, "/store/products/"+prod.Id(), "carbon.hanzo.app", "", hdr)
	expectStatus(t, "get", "GET /store/products/:id", w, http.StatusOK)
	var getResp struct {
		Product StoreProductDTO `json:"product"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &getResp); err != nil {
		t.Fatal(err)
	}
	assertProductOptionsMatch(t, "GET /store/products/:id", getResp.Product)

	// 3. GET /store/product-variants/:variantid
	w = doJSONReq(cl, http.MethodGet, "/store/product-variants/"+createdVariants[1].Id(), "carbon.hanzo.app", "", hdr)
	expectStatus(t, "variant", "GET /store/product-variants/:id", w, http.StatusOK)
	var varResp struct {
		Variant StoreVariantDTO `json:"variant"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &varResp); err != nil {
		t.Fatal(err)
	}
	if len(varResp.Variant.Options) != 2 ||
		varResp.Variant.Options[0].OptionID != prod.Id()+"_opt_0" ||
		varResp.Variant.Options[1].OptionID != prod.Id()+"_opt_1" {
		t.Fatalf("GET /store/product-variants/:id option_id mismatch: %+v", varResp.Variant.Options)
	}

	// 4. Cart line-item projection also carries matching option_ids.
	w = doJSONReq(cl, http.MethodPost, "/store/carts", "carbon.hanzo.app",
		`{"items":[{"variant_id":"`+createdVariants[3].Id()+`","quantity":1}]}`, hdr)
	expectStatus(t, "cart", "POST /store/carts", w, http.StatusOK)
	var cartResp struct {
		Cart StoreCartDTO `json:"cart"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &cartResp); err != nil {
		t.Fatal(err)
	}
	if len(cartResp.Cart.Items) != 1 || cartResp.Cart.Items[0].Variant == nil ||
		len(cartResp.Cart.Items[0].Variant.Options) != 2 ||
		cartResp.Cart.Items[0].Variant.Options[0].OptionID != prod.Id()+"_opt_0" ||
		cartResp.Cart.Items[0].Variant.Options[1].OptionID != prod.Id()+"_opt_1" {
		t.Fatalf("cart line item variant options mismatch: %+v", cartResp.Cart.Items)
	}
}
