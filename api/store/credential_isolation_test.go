package store

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/shippingoption"
	"hanzo.ai/commerce/payment/processor"
	stripeprovider "hanzo.ai/commerce/payment/providers/stripe"
	"hanzo.ai/commerce/types/integration"
)

func signStripeWebhookBody(secret string, payload []byte) string {
	ts := fmt.Sprintf("%d", time.Now().Unix())
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(ts + "." + string(payload)))
	return "t=" + ts + ",v1=" + hex.EncodeToString(m.Sum(nil))
}

// TestStorefront_NeverFallsBackToPlatformStripeCredentials proves that setting
// platform Stripe credentials (STRIPE_SECRET_KEY / STRIPE_TEST_SECRET_KEY /
// STRIPE_WEBHOOK_SECRET) NEVER allows a merchant org without its own Stripe keys
// (or with mode-mismatched keys) to advertise Stripe, create a Stripe payment
// session, complete a checkout, or validate a Stripe webhook.
func TestStorefront_NeverFallsBackToPlatformStripeCredentials(t *testing.T) {
	restoreAccounts := processor.SetAccounts(processor.Stripe, []processor.Account{
		{
			ID:       "live",
			Settings: map[string]string{"publishableKey": "pk_live_PLATFORM_DO_NOT_USE"},
			Secrets:  map[string]string{"secretKey": "sk_live_PLATFORM_DO_NOT_USE", "webhook": "whsec_PLATFORM_LIVE"},
		},
		{
			ID:       "test",
			Settings: map[string]string{"publishableKey": "pk_test_PLATFORM_DO_NOT_USE"},
			Secrets:  map[string]string{"secretKey": "sk_test_PLATFORM_DO_NOT_USE", "webhook": "whsec_PLATFORM_TEST"},
		},
	})
	t.Cleanup(restoreAccounts)

	var stripeCreateCalls atomic.Int32
	restoreHook := setStripeCreateHook(func(_ context.Context, _ *organization.Organization, _ stripeprovider.Credentials, _ processor.LocalIntent) (*processor.LocalIntentOut, error) {
		stripeCreateCalls.Add(1)
		return &processor.LocalIntentOut{ID: "pi_leaked", ClientSecret: "pi_leaked_secret"}, nil
	})
	t.Cleanup(restoreHook)

	env := setupCartTestEnv(t)
	// Carbon has NativeCheckout enabled in test mode, but ZERO Stripe credentials of its own.
	// Acme has its own Stripe test keys and webhook secret (cross-tenant sibling).
	env.carbon.NativeCheckout = "test"
	env.carbon.Stripe = integration.Stripe{}
	if err := env.carbon.Update(); err != nil {
		t.Fatalf("update carbon: %v", err)
	}
	env.acme.NativeCheckout = "test"
	env.acme.Stripe.Test.AccessToken = "sk_test_ACME_OWN_KEY"
	env.acme.Stripe.Test.PublishableKey = "pk_test_ACME_OWN_KEY"
	env.acme.Stripe.Test.WebhookSecret = "whsec_ACME_OWN_SECRET"
	if err := env.acme.Update(); err != nil {
		t.Fatalf("update acme: %v", err)
	}

	cl := newCartClient(env.ctx, false)

	// 1. GET /store/payment-providers MUST NOT advertise pp_stripe_stripe using platform keys.
	w := doJSONReq(cl, http.MethodGet, "/store/payment-providers", "carbon.hanzo.app", "", nil)
	expectStatus(t, "providers-unconfigured", "GET /store/payment-providers", w, http.StatusOK)
	var provResp struct {
		PaymentProviders []StorePaymentProviderDTO `json:"payment_providers"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &provResp); err != nil {
		t.Fatalf("decode providers: %v", err)
	}
	for _, p := range provResp.PaymentProviders {
		if isStripePaymentProvider(p.ID) {
			t.Fatalf("unconfigured merchant advertised Stripe provider %q from platform credentials", p.ID)
		}
	}

	// Create cart with item, email, address, shipping method, and payment collection.
	w = doJSONReq(cl, http.MethodPost, "/store/carts", "carbon.hanzo.app", `{"region_id":"`+env.ieRegion.Id()+`"}`, nil)
	expectStatus(t, "create-cart", "POST /store/carts", w, http.StatusOK)
	cartTok := w.Header().Get(cartTokenHeader)
	if cartTok == "" {
		t.Fatal("missing X-Cart-Token from POST /store/carts")
	}
	hdr := map[string]string{cartTokenHeader: cartTok}
	var cartResp struct {
		Cart StoreCartDTO `json:"cart"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &cartResp); err != nil {
		t.Fatalf("decode cart: %v", err)
	}
	cartID := cartResp.Cart.ID

	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/line-items", "carbon.hanzo.app",
		`{"variant_id":"`+env.pubVar.Id()+`","quantity":1}`, hdr)
	expectStatus(t, "add-item", "POST line-items", w, http.StatusOK)
	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID, "carbon.hanzo.app",
		`{"email":"buyer@example.com","shipping_address":{"first_name":"Jane","last_name":"Doe","address_1":"1 Main St","city":"Dublin","country_code":"ie"}}`, hdr)
	expectStatus(t, "update-cart", "POST update cart", w, http.StatusOK)
	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/shipping-methods", "carbon.hanzo.app",
		`{"option_id":"`+env.paidShip.Id()+`"}`, hdr)
	expectStatus(t, "add-shipping", "POST shipping-methods", w, http.StatusOK)
	w = doJSONReq(cl, http.MethodPost, "/store/payment-collections", "carbon.hanzo.app",
		`{"cart_id":"`+cartID+`"}`, hdr)
	expectStatus(t, "create-paycol", "POST payment-collections", w, http.StatusOK)
	var pcResp struct {
		PaymentCollection StorePaymentCollectionDTO `json:"payment_collection"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &pcResp); err != nil {
		t.Fatalf("decode paycol: %v", err)
	}
	payColID := pcResp.PaymentCollection.ID

	// 2. POST /store/payment-collections/:id/payment-sessions with Stripe providers MUST fail closed (503).
	for _, pid := range []string{paymentProviderStripe, paymentProviderHanzoDefault} {
		w = doJSONReq(cl, http.MethodPost, "/store/payment-collections/"+payColID+"/payment-sessions", "carbon.hanzo.app",
			`{"provider_id":"`+pid+`"}`, hdr)
		expectStatus(t, "session-"+pid, "POST payment-sessions", w, http.StatusServiceUnavailable)
	}
	if stripeCreateCalls.Load() != 0 {
		t.Fatalf("Stripe intent creator was invoked %d times for unconfigured merchant", stripeCreateCalls.Load())
	}

	// 3. POST /store/carts/:id/complete MUST fail closed (503) and never borrow platform Stripe.
	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/complete", "carbon.hanzo.app",
		`{"payment_method_id":"pm_card_visa"}`, hdr)
	expectStatus(t, "complete-unconfigured", "POST /store/carts/:id/complete", w, http.StatusServiceUnavailable)

	// 4. POST /store/webhooks/stripe signed with platform or sibling org secrets MUST fail closed.
	whBody := []byte(`{"id":"evt_plat_1","type":"payment_intent.succeeded","livemode":false,"data":{"object":{"id":"pi_1","amount":1000,"currency":"eur","metadata":{"order_id":"ord_x"}}}}`)
	for name, sec := range map[string]string{
		"platform-test": "whsec_PLATFORM_TEST",
		"platform-live": "whsec_PLATFORM_LIVE",
		"sibling-acme":  "whsec_ACME_OWN_SECRET",
	} {
		w = doJSONReq(cl, http.MethodPost, "/store/webhooks/stripe", "carbon.hanzo.app", string(whBody),
			map[string]string{"Stripe-Signature": signStripeWebhookBody(sec, whBody)})
		expectStatus(t, "webhook-unconfigured-"+name, "POST /store/webhooks/stripe", w, http.StatusServiceUnavailable)
	}

	// 5. Mode mismatch: give carbon ONLY live Stripe keys while NativeCheckout="test" — MUST fail closed.
	env.carbon.Stripe.Live.AccessToken = "sk_live_CARBON_ONLY"
	env.carbon.Stripe.Live.PublishableKey = "pk_live_CARBON_ONLY"
	env.carbon.Stripe.Live.WebhookSecret = "whsec_CARBON_LIVE_ONLY"
	if err := env.carbon.Update(); err != nil {
		t.Fatalf("update carbon live keys: %v", err)
	}
	w = doJSONReq(cl, http.MethodPost, "/store/payment-collections/"+payColID+"/payment-sessions", "carbon.hanzo.app",
		`{"provider_id":"pp_stripe_stripe"}`, hdr)
	expectStatus(t, "session-mode-mismatch", "POST payment-sessions (test mode, live keys only)", w, http.StatusServiceUnavailable)
	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/complete", "carbon.hanzo.app",
		`{"payment_method_id":"pm_card_visa"}`, hdr)
	expectStatus(t, "complete-mode-mismatch", "POST complete (test mode, live keys only)", w, http.StatusServiceUnavailable)
	if stripeCreateCalls.Load() != 0 {
		t.Fatalf("Stripe intent creator was invoked %d times on mode mismatch", stripeCreateCalls.Load())
	}

	// 6. Webhook mode mismatch: give carbon test keys+webhook secret, send livemode=true event -> MUST reject (400).
	env.carbon.Stripe.Test.AccessToken = "sk_test_CARBON_OWN"
	env.carbon.Stripe.Test.PublishableKey = "pk_test_CARBON_OWN"
	env.carbon.Stripe.Test.WebhookSecret = "whsec_CARBON_TEST_OWN"
	if err := env.carbon.Update(); err != nil {
		t.Fatalf("update carbon test keys: %v", err)
	}
	liveEvt := []byte(`{"id":"evt_live_mismatch","type":"payment_intent.succeeded","livemode":true,"data":{"object":{"id":"pi_live_1","amount":1000,"currency":"eur","metadata":{"order_id":"ord_x"}}}}`)
	w = doJSONReq(cl, http.MethodPost, "/store/webhooks/stripe", "carbon.hanzo.app", string(liveEvt),
		map[string]string{"Stripe-Signature": signStripeWebhookBody("whsec_CARBON_TEST_OWN", liveEvt)})
	expectStatus(t, "webhook-livemode-mismatch", "POST /store/webhooks/stripe livemode mismatch", w, http.StatusBadRequest)
	// And signed with platform secret -> 400 Invalid webhook signature.
	w = doJSONReq(cl, http.MethodPost, "/store/webhooks/stripe", "carbon.hanzo.app", string(whBody),
		map[string]string{"Stripe-Signature": signStripeWebhookBody("whsec_PLATFORM_TEST", whBody)})
	expectStatus(t, "webhook-platform-secret-rejected", "POST /store/webhooks/stripe platform sig", w, http.StatusBadRequest)
}

// TestStorefront_IdempotencyKeyAndCustomShippingOption verifies PR #155
// hardening: custom string-keyed shipping option IDs ("so_ddp_ie"),
// shipping_option_id alias, and cross-cart Idempotency-Key conflict (409).
func TestStorefront_IdempotencyKeyAndCustomShippingOption(t *testing.T) {
	env := setupCartTestEnv(t)
	env.carbon.NativeCheckout = "test"
	if err := env.carbon.Update(); err != nil {
		t.Fatalf("update carbon: %v", err)
	}
	carbonDB := datastore.NewNamespaced(env.carbon.Namespaced(env.ctx))

	// Create a string-keyed shipping option ("so_ddp_ie").
	so := shippingoption.New(carbonDB)
	if err := so.SetKey(carbonDB.NewKey(so.Kind(), "so_ddp_ie", 0, nil)); err != nil {
		t.Fatalf("set custom shipping key: %v", err)
	}
	so.Name = "DDP Ireland"
	so.Amount = 1500
	if err := so.Put(); err != nil {
		t.Fatalf("put custom shipping option: %v", err)
	}

	cl := newCartClient(env.ctx, false)
	mkCart := func(sess string) (string, string) {
		w := doJSONReq(cl, http.MethodPost, "/store/carts", "carbon.hanzo.app", `{"region_id":"`+env.ieRegion.Id()+`"}`, nil)
		expectStatus(t, sess, "create cart", w, http.StatusOK)
		tok := w.Header().Get(cartTokenHeader)
		h := map[string]string{cartTokenHeader: tok}
		var out struct {
			Cart StoreCartDTO `json:"cart"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		w = doJSONReq(cl, http.MethodPost, "/store/carts/"+out.Cart.ID+"/line-items", "carbon.hanzo.app",
			`{"variant_id":"`+env.pubVar.Id()+`","quantity":1}`, h)
		expectStatus(t, sess, "add item", w, http.StatusOK)
		w = doJSONReq(cl, http.MethodPost, "/store/carts/"+out.Cart.ID, "carbon.hanzo.app",
			`{"email":"buyer@example.com","shipping_address":{"first_name":"Jane","last_name":"Doe","address_1":"1 Main St","city":"Dublin","country_code":"ie"}}`, h)
		expectStatus(t, sess, "update cart", w, http.StatusOK)
		// Use shipping_option_id alias with custom string id "so_ddp_ie".
		w = doJSONReq(cl, http.MethodPost, "/store/carts/"+out.Cart.ID+"/shipping-methods", "carbon.hanzo.app",
			`{"shipping_option_id":"so_ddp_ie"}`, h)
		expectStatus(t, sess, "add custom shipping option", w, http.StatusOK)
		return out.Cart.ID, tok
	}

	cart1, tok1 := mkCart("idem-sess-1")
	cart2, tok2 := mkCart("idem-sess-2")

	// First complete with Idempotency-Key binds key to cart1 (fails at payment_method_required after binding).
	w := doJSONReq(cl, http.MethodPost, "/store/carts/"+cart1+"/complete", "carbon.hanzo.app", `{}`,
		map[string]string{cartTokenHeader: tok1, "Idempotency-Key": "shared-idem-key-1"})
	expectStatus(t, "cart1-first", "complete cart1", w, http.StatusBadRequest)

	// Reusing the same Idempotency-Key for cart2 MUST be rejected with 409 Conflict.
	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cart2+"/complete", "carbon.hanzo.app", `{}`,
		map[string]string{cartTokenHeader: tok2, "Idempotency-Key": "shared-idem-key-1"})
	expectStatus(t, "cart2-conflict", "complete cart2 reused idem key", w, http.StatusConflict)
}
