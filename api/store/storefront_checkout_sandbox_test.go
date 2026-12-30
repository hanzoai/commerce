// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	paymentmodel "hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/models/shippingoption"
	"hanzo.ai/commerce/models/stockledger"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/payment/processor"
	stripeprovider "hanzo.ai/commerce/payment/providers/stripe"
)

type sandboxStripeIntent struct {
	ID             string         `json:"id"`
	Status         string         `json:"status"`
	Amount         int64          `json:"amount"`
	AmountReceived int64          `json:"amount_received"`
	Currency       string         `json:"currency"`
	Livemode       bool           `json:"livemode"`
	LatestCharge   string         `json:"latest_charge,omitempty"`
	ClientSecret   string         `json:"client_secret"`
	PaymentMethod  string         `json:"payment_method,omitempty"`
	Metadata       map[string]any `json:"metadata,omitempty"`
	Refunded       bool           `json:"-"`
	Disputed       bool           `json:"-"`
}

// sandboxStripeHTTPServer is a deterministic local httptest.Server speaking
// Stripe's v1 REST wire format to a REAL *stripe.Provider (Basic Auth sk_test_,
// Idempotency-Key deduplication, PaymentIntents, PaymentMethods, Charges, and
// HMAC-SHA256 webhook signing). Never touches api.stripe.com or live credentials.
type sandboxStripeHTTPServer struct {
	srv           *httptest.Server
	secretKey     string
	webhookSecret string

	mu                sync.Mutex
	seq               int
	intents           map[string]*sandboxStripeIntent
	byIdemKey         map[string]*sandboxStripeIntent
	charges           map[string]*sandboxStripeIntent
	dropFirstForKey   map[string]bool
	droppedOnceForKey map[string]bool
	chargesCreated    atomic.Int64
	postIntentCalls   atomic.Int64
	getIntentCalls    atomic.Int64
}

func newSandboxStripeHTTPServer(t *testing.T, env *cartTestEnv) *sandboxStripeHTTPServer {
	t.Helper()
	s := &sandboxStripeHTTPServer{
		secretKey:         "sk_test_sandbox_carbon_http",
		webhookSecret:     "whsec_test_sandbox_carbon_http",
		intents:           make(map[string]*sandboxStripeIntent),
		byIdemKey:         make(map[string]*sandboxStripeIntent),
		charges:           make(map[string]*sandboxStripeIntent),
		dropFirstForKey:   make(map[string]bool),
		droppedOnceForKey: make(map[string]bool),
	}
	s.srv = httptest.NewServer(http.HandlerFunc(s.handle))

	newProv := func() *stripeprovider.Provider {
		return stripeprovider.NewProvider(stripeprovider.Config{
			SecretKey:      s.secretKey,
			PublishableKey: "pk_test_sandbox_carbon_http",
			WebhookSecret:  s.webhookSecret,
			BaseURL:        s.srv.URL + "/v1",
			HTTPClient:     s.srv.Client(),
		})
	}

	prevPay, prevEmit, prevMail := PaymentsFor, EmitOrderEvent, SendOrderMail
	restoreCreate := setStripeCreateHook(func(ctx context.Context, _ *organization.Organization, _ stripeprovider.Credentials, in processor.LocalIntent) (*processor.LocalIntentOut, error) {
		return newProv().CreateLocalIntent(ctx, in)
	})
	t.Cleanup(func() {
		restoreCreate()
		PaymentsFor, EmitOrderEvent, SendOrderMail = prevPay, prevEmit, prevMail
		s.srv.Close()
	})
	EmitOrderEvent = func(context.Context, string, string, map[string]any) error { return nil }
	SendOrderMail = func(context.Context, string, string, string) error { return nil }
	PaymentsFor = func(_ context.Context, org *organization.Organization) (Payments, error) {
		if org == nil || org.NativeCheckout != "test" {
			return nil, ErrPaymentsNotConfigured
		}
		return newProv(), nil
	}
	env.carbon.NativeCheckout = "test"
	env.carbon.Stripe.Test.AccessToken = s.secretKey
	env.carbon.Stripe.Test.PublishableKey = "pk_test_sandbox_carbon_http"
	env.carbon.Stripe.Test.WebhookSecret = s.webhookSecret
	_ = env.carbon.Update()
	return s
}

func (s *sandboxStripeHTTPServer) addIntent(pi *sandboxStripeIntent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := *pi
	if cp.ClientSecret == "" {
		cp.ClientSecret = cp.ID + "_secret_sandbox"
	}
	s.intents[cp.ID] = &cp
	if cp.LatestCharge != "" {
		s.charges[cp.LatestCharge] = &cp
	}
}

func (s *sandboxStripeHTTPServer) confirmIntent(id, status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pi, ok := s.intents[id]
	if !ok {
		return
	}
	pi.Status = status
	if status == "succeeded" {
		pi.AmountReceived = pi.Amount
		if pi.LatestCharge == "" {
			pi.LatestCharge = "ch_sandbox_" + strings.TrimPrefix(pi.ID, "pi_")
			s.charges[pi.LatestCharge] = pi
		}
	}
}

func (s *sandboxStripeHTTPServer) dropFirstCharge(containsKey string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropFirstForKey[containsKey] = true
}

func (s *sandboxStripeHTTPServer) shouldDropFirstLocked(idemKey string) bool {
	for needle := range s.dropFirstForKey {
		if strings.Contains(idemKey, needle) && !s.droppedOnceForKey[needle] {
			s.droppedOnceForKey[needle] = true
			return true
		}
	}
	return false
}

func (s *sandboxStripeHTTPServer) signWebhook(payload []byte, ts time.Time) string {
	tStr := strconv.FormatInt(ts.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(s.webhookSecret))
	mac.Write([]byte(tStr + "." + string(payload)))
	return fmt.Sprintf("t=%s,v1=%s", tStr, hex.EncodeToString(mac.Sum(nil)))
}

func (s *sandboxStripeHTTPServer) handle(w http.ResponseWriter, r *http.Request) {
	user, _, ok := r.BasicAuth()
	if !ok || user != s.secretKey || !strings.HasPrefix(user, "sk_test_") {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid or non-test Stripe key"}}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")

	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/payment_methods/"):
		pmID := strings.TrimPrefix(r.URL.Path, "/v1/payment_methods/")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": pmID, "type": "card",
			"card": map[string]any{"brand": "visa", "last4": "4242", "exp_month": 12, "exp_year": 2030, "country": "IE"},
		})
		return

	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/charges/"):
		chID := strings.TrimPrefix(r.URL.Path, "/v1/charges/")
		s.mu.Lock()
		pi, found := s.charges[chID]
		s.mu.Unlock()
		if !found {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"resource_missing","message":"no such charge"}}`))
			return
		}
		amtRefunded := int64(0)
		if pi.Refunded {
			amtRefunded = pi.Amount
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": chID, "refunded": pi.Refunded, "disputed": pi.Disputed,
			"amount_refunded": amtRefunded, "amount_captured": pi.AmountReceived,
		})
		return

	case r.Method == http.MethodPost && r.URL.Path == "/v1/payment_intents":
		s.postIntentCalls.Add(1)
		_ = r.ParseForm()
		idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		pm := r.PostForm.Get("payment_method")
		confirm := r.PostForm.Get("confirm") == "true"
		amt, _ := strconv.ParseInt(r.PostForm.Get("amount"), 10, 64)
		cur := strings.ToLower(r.PostForm.Get("currency"))
		meta := map[string]any{}
		for k, vals := range r.PostForm {
			if strings.HasPrefix(k, "metadata[") && strings.HasSuffix(k, "]") && len(vals) > 0 {
				meta[strings.TrimSuffix(strings.TrimPrefix(k, "metadata["), "]")] = vals[0]
			}
		}
		if pm == "pm_card_chargeDeclined" {
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = w.Write([]byte(`{"error":{"type":"card_error","code":"card_declined","message":"Your card was declined."}}`))
			return
		}

		s.mu.Lock()
		if idemKey != "" {
			if existing, exists := s.byIdemKey[idemKey]; exists {
				cp := *existing
				s.mu.Unlock()
				_ = json.NewEncoder(w).Encode(cp)
				return
			}
		}
		s.seq++
		piID := fmt.Sprintf("pi_sandbox_%d", s.seq)
		pi := &sandboxStripeIntent{
			ID:            piID,
			Status:        "requires_payment_method",
			Amount:        amt,
			Currency:      cur,
			Livemode:      false,
			ClientSecret:  piID + "_secret_sandbox",
			PaymentMethod: pm,
			Metadata:      meta,
		}
		if confirm {
			pi.Status = "succeeded"
			pi.AmountReceived = amt
			pi.LatestCharge = fmt.Sprintf("ch_sandbox_%d", s.seq)
			s.charges[pi.LatestCharge] = pi
			s.chargesCreated.Add(1)
		}
		s.intents[pi.ID] = pi
		if idemKey != "" {
			s.byIdemKey[idemKey] = pi
		}
		dropNow := confirm && idemKey != "" && s.shouldDropFirstLocked(idemKey)
		cp := *pi
		s.mu.Unlock()

		if dropNow {
			// Simulate network drop / worker crash AFTER Stripe actually charged
			// and stored the Idempotency-Key result.
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":{"message":"simulated timeout after charge succeeded"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(cp)
		return

	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/payment_intents/"):
		s.getIntentCalls.Add(1)
		piID := strings.TrimPrefix(r.URL.Path, "/v1/payment_intents/")
		s.mu.Lock()
		pi, found := s.intents[piID]
		var cp sandboxStripeIntent
		if found {
			cp = *pi
		}
		s.mu.Unlock()
		if !found {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"resource_missing","message":"no such intent"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(cp)
		return

	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cancel"):
		piID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/payment_intents/"), "/cancel")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": piID, "status": "canceled"})
		return
	}

	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"error":{"message":"unhandled mock route"}}`))
}

func createReadyCheckoutCart(t *testing.T, env *cartTestEnv, variantID, shipOptionID, email string) (cartID, cartTok string) {
	t.Helper()
	cl := newCartClient(env.ctx, false)
	baseHdr := map[string]string{"x-publishable-api-key": env.activePubTok}
	w := doJSONReq(cl, http.MethodPost, "/store/carts", "carbon.hanzo.app",
		`{"region_id":"`+env.ieRegion.Id()+`","email":"`+email+`","shipping_address":{"first_name":"Maeve","last_name":"Driver","address_1":"12 Grafton St","city":"Dublin","country_code":"ie","postal_code":"D02"},"items":[{"variant_id":"`+variantID+`","quantity":1}]}`, baseHdr)
	expectStatus(t, "create-cart", "POST /store/carts", w, http.StatusOK)
	var r struct {
		Cart StoreCartDTO `json:"cart"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	tok := w.Header().Get(cartTokenHeader)
	hdr := map[string]string{"x-publishable-api-key": env.activePubTok, cartTokenHeader: tok}
	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+r.Cart.ID+"/shipping-methods", "carbon.hanzo.app",
		`{"option_id":"`+shipOptionID+`"}`, hdr)
	expectStatus(t, "ship-cart", "POST shipping-methods", w, http.StatusOK)
	return r.Cart.ID, tok
}

func makeSandboxVariant(t *testing.T, env *cartTestEnv, sku string, price currency.Cents, inventory int) *variant.Variant {
	t.Helper()
	db := datastore.NewNamespaced(env.carbon.Namespaced(env.ctx))
	v := variant.New(db)
	v.ProductId = env.pubProd.Id()
	v.Name = "Sandbox " + sku
	v.SKU = sku
	v.Currency = currency.EUR
	v.Price = price
	v.Inventory = inventory
	if err := v.Create(); err != nil {
		t.Fatalf("create variant %s: %v", sku, err)
	}
	return v
}

func TestStorefrontCheckout_RealStripePaymentSessionAndPaidReplay(t *testing.T) {
	env := setupCartTestEnv(t)
	s := newSandboxStripeHTTPServer(t, env)
	vari := makeSandboxVariant(t, env, "CD-PC-HTTP", 34900, 2)
	cl := newCartClient(env.ctx, false)

	cartID, cartTok := createReadyCheckoutCart(t, env, vari.Id(), env.paidShip.Id(), "medusa@carbon.ie")
	ownerHdr := map[string]string{"x-publishable-api-key": env.activePubTok, cartTokenHeader: cartTok}

	// Create payment collection + Stripe sandbox payment session over real HTTP.
	w := doJSONReq(cl, http.MethodPost, "/store/payment-collections", "carbon.hanzo.app", `{"cart_id":"`+cartID+`"}`, ownerHdr)
	expectStatus(t, "paycol", "POST /store/payment-collections", w, http.StatusOK)
	var colResp struct {
		PaymentCollection StorePaymentCollectionDTO `json:"payment_collection"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &colResp); err != nil {
		t.Fatal(err)
	}
	payColID := colResp.PaymentCollection.ID

	w = doJSONReq(cl, http.MethodPost, "/store/payment-collections/"+payColID+"/payment-sessions", "carbon.hanzo.app",
		`{"provider_id":"pp_stripe_stripe"}`, ownerHdr)
	expectStatus(t, "payses", "POST payment-sessions", w, http.StatusOK)
	if err := json.Unmarshal(w.Body.Bytes(), &colResp); err != nil {
		t.Fatal(err)
	}
	if len(colResp.PaymentCollection.PaymentSessions) != 1 {
		t.Fatalf("expected 1 payment session, got %+v", colResp.PaymentCollection.PaymentSessions)
	}
	sess := colResp.PaymentCollection.PaymentSessions[0]
	piID, _ := sess.Data["id"].(string)
	clientSecret, _ := sess.Data["client_secret"].(string)
	if !strings.HasPrefix(piID, "pi_sandbox_") || !strings.Contains(clientSecret, "_secret_") {
		t.Fatalf("unexpected Stripe session data: %+v", sess.Data)
	}

	// Before Stripe confirms the PaymentIntent, complete MUST reject (402) and release stock.
	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/complete", "carbon.hanzo.app", `{}`, ownerHdr)
	expectStatus(t, "unconfirmed", "POST complete before confirm", w, http.StatusPaymentRequired)

	// Confirm intent in mock Stripe sandbox, then empty-body complete!
	s.confirmIntent(piID, "succeeded")
	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/complete", "carbon.hanzo.app", `{}`, ownerHdr)
	expectStatus(t, "complete", "POST complete after confirm", w, http.StatusOK)
	var comp struct {
		Type  string `json:"type"`
		Order struct {
			ID            string `json:"id"`
			PaymentStatus string `json:"payment_status"`
			Total         int64  `json:"total"`
		} `json:"order"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &comp); err != nil {
		t.Fatal(err)
	}
	if comp.Type != "order" || comp.Order.ID == "" || comp.Order.PaymentStatus != "paid" || comp.Order.Total != 37400 {
		t.Fatalf("unexpected completed order: %+v", comp)
	}

	// Replay of completed cart MUST preserve payment_status="paid" (Order.Load fix!).
	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/complete", "carbon.hanzo.app", `{}`, ownerHdr)
	expectStatus(t, "replay", "POST complete replay", w, http.StatusOK)
	var replay struct {
		Type  string `json:"type"`
		Order struct {
			ID            string `json:"id"`
			PaymentStatus string `json:"payment_status"`
		} `json:"order"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &replay)
	if replay.Type != "order" || replay.Order.ID != comp.Order.ID || replay.Order.PaymentStatus != "paid" {
		t.Fatalf("replayed order lost paid status or id: got %+v want id=%q paid", replay, comp.Order.ID)
	}

	db := datastore.NewNamespaced(env.carbon.Namespaced(env.ctx))
	o, ok := loadOrder(db, comp.Order.ID)
	if !ok || o.PaymentStatus != paymentmodel.Paid {
		t.Fatalf("persisted order lost paid status: ok=%v status=%q", ok, o.PaymentStatus)
	}
}

func TestStorefrontCart_ShippingOptionIDCompatibility(t *testing.T) {
	env := setupCartTestEnv(t)
	_ = newSandboxStripeHTTPServer(t, env)
	db := datastore.NewNamespaced(env.carbon.Namespaced(env.ctx))

	// Seed a string-keyed shipping option alongside the default hashid-keyed options.
	strShip := shippingoption.New(db)
	if err := strShip.SetKey(db.NewKey(strShip.Kind(), "so_ddp_ireland_standard", 0, nil)); err != nil {
		t.Fatal(err)
	}
	strShip.Name = "DDP Ireland Standard"
	strShip.PriceType = shippingoption.FlatRate
	strShip.Amount = 1500
	if err := strShip.Create(); err != nil {
		t.Fatalf("create string-keyed shipping option: %v", err)
	}

	cl := newCartClient(env.ctx, false)
	baseHdr := map[string]string{"x-publishable-api-key": env.activePubTok}

	w := doJSONReq(cl, http.MethodGet, "/store/shipping-options", "carbon.hanzo.app", "", baseHdr)
	expectStatus(t, "list", "GET /store/shipping-options", w, http.StatusOK)
	var listResp struct {
		ShippingOptions []StoreShippingOptionDTO `json:"shipping_options"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.ShippingOptions) < 3 {
		t.Fatalf("expected >= 3 shipping options, got %+v", listResp.ShippingOptions)
	}

	w = doJSONReq(cl, http.MethodPost, "/store/carts", "carbon.hanzo.app",
		`{"region_id":"`+env.ieRegion.Id()+`","email":"ship@carbon.ie","shipping_address":{"first_name":"Maeve","last_name":"Driver","address_1":"12 Grafton St","city":"Dublin","country_code":"ie","postal_code":"D02"},"items":[{"variant_id":"`+env.pubVar.Id()+`","quantity":1}]}`, baseHdr)
	expectStatus(t, "create", "POST /store/carts", w, http.StatusOK)
	var created struct {
		Cart StoreCartDTO `json:"cart"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	cartID := created.Cart.ID
	ownerHdr := map[string]string{"x-publishable-api-key": env.activePubTok, cartTokenHeader: w.Header().Get(cartTokenHeader)}

	// Every option_id advertised by GET /store/shipping-options attaches cleanly.
	for _, opt := range listResp.ShippingOptions {
		w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/shipping-methods", "carbon.hanzo.app",
			`{"option_id":"`+opt.ID+`"}`, ownerHdr)
		expectStatus(t, "attach-"+opt.ID, "POST shipping-methods", w, http.StatusOK)
		var resp struct {
			Cart StoreCartDTO `json:"cart"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		if len(resp.Cart.ShippingMethods) != 1 || resp.Cart.ShippingMethods[0].ShippingOptionID != opt.ID || resp.Cart.ShippingTotal != opt.Amount {
			t.Fatalf("option_id %q mismatch: %+v", opt.ID, resp.Cart)
		}
	}

	// Alias field shipping_option_id attaches string-keyed option and completes cleanly through quoteCart.
	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/shipping-methods", "carbon.hanzo.app",
		`{"shipping_option_id":"so_ddp_ireland_standard"}`, ownerHdr)
	expectStatus(t, "attach-alias", "POST shipping-methods alias", w, http.StatusOK)

	// Cross-org shipping option MUST return 404.
	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/shipping-methods", "carbon.hanzo.app",
		`{"option_id":"`+env.acmeShip.Id()+`"}`, ownerHdr)
	expectStatus(t, "cross-org-ship", "POST shipping-methods cross-org", w, http.StatusNotFound)

	// Completing cart with the string-keyed shipping option succeeds and prices 89900 + 1500 = 91400.
	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/complete", "carbon.hanzo.app",
		`{"payment_method_id":"pm_card_visa"}`, ownerHdr)
	expectStatus(t, "complete-str-ship", "POST complete", w, http.StatusOK)
	var comp struct {
		Order struct {
			Total int64 `json:"total"`
		} `json:"order"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &comp)
	if comp.Order.Total != 91400 {
		t.Fatalf("expected total 91400 with string-keyed shipping option, got %d", comp.Order.Total)
	}
}

func TestStorefrontCheckout_RealStripeSandboxCrashReconciliationAndIdempotency(t *testing.T) {
	env := setupCartTestEnv(t)
	s := newSandboxStripeHTTPServer(t, env)
	// Managed variant with EXACTLY 1 unit in stock (last unit!) so we prove retry
	// after crash/502 counts its own hold instead of failing with 409 out_of_stock.
	vari := makeSandboxVariant(t, env, "CD-CRASH-HTTP", 49900, 1)
	cl := newCartClient(env.ctx, true)

	cartID, cartTok := createReadyCheckoutCart(t, env, vari.Id(), env.freeShip.Id(), "crash@carbon.ie")
	ownerHdr := map[string]string{
		"x-publishable-api-key": env.activePubTok,
		cartTokenHeader:         cartTok,
		"Idempotency-Key":       "idem-http-crash-1",
	}

	// Simulate worker crash / 502 right AFTER Stripe charged & cached the Idempotency-Key.
	s.dropFirstCharge("cd-ord_" + strings.TrimPrefix(cartID, "cart_"))

	w := doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/complete", "carbon.hanzo.app",
		`{"payment_method_id":"pm_card_visa"}`, ownerHdr)
	expectStatus(t, "attempt1-502", "POST complete uncertain", w, http.StatusBadGateway)
	if got := s.chargesCreated.Load(); got != 1 {
		t.Fatalf("expected 1 Stripe charge before drop, got %d", got)
	}

	// Retry with the same Idempotency-Key -> Stripe replays the cached succeeded PI
	// without charging again; Commerce confirms the exact order once!
	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/complete", "carbon.hanzo.app",
		`{"payment_method_id":"pm_card_visa"}`, ownerHdr)
	expectStatus(t, "attempt2-reconcile", "POST complete retry", w, http.StatusOK)
	var comp struct {
		Type  string `json:"type"`
		Order struct {
			ID            string `json:"id"`
			PaymentStatus string `json:"payment_status"`
		} `json:"order"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &comp)
	if comp.Type != "order" || comp.Order.ID == "" || comp.Order.PaymentStatus != "paid" {
		t.Fatalf("unexpected reconciled order: %+v", comp)
	}
	if got := s.chargesCreated.Load(); got != 1 {
		t.Fatalf("DOUBLE CHARGE DETECTED: Stripe charges = %d, want 1", got)
	}

	// Reusing the same Idempotency-Key on a DIFFERENT cart -> 409 Conflict.
	cartID2, cartTok2 := createReadyCheckoutCart(t, env, env.pubVar.Id(), env.freeShip.Id(), "other@carbon.ie")
	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID2+"/complete", "carbon.hanzo.app",
		`{"payment_method_id":"pm_card_visa"}`,
		map[string]string{"x-publishable-api-key": env.activePubTok, cartTokenHeader: cartTok2, "Idempotency-Key": "idem-http-crash-1"})
	expectStatus(t, "cross-cart-idem", "POST complete reused key", w, http.StatusConflict)

	// Signed Stripe webhook mode enforcement: livemode=true delivered to "test" org -> 400!
	liveBody := []byte(fmt.Sprintf(`{"id":"evt_live_bad","type":"payment_intent.succeeded","created":%d,"livemode":true,"data":{"object":{"id":"pi_live_bad","status":"succeeded","amount":49900,"currency":"eur","metadata":{"order_id":%q}}}}`, time.Now().Unix(), comp.Order.ID))
	w = doJSONReq(cl, http.MethodPost, "/store/webhooks/stripe", "carbon.hanzo.app", string(liveBody),
		map[string]string{"Stripe-Signature": s.signWebhook(liveBody, time.Now())})
	expectStatus(t, "wh-livemode", "POST /store/webhooks/stripe livemode mismatch", w, http.StatusBadRequest)
}

func TestStorefrontCheckout_RealStripeSandboxRejectsInvalidAndMismatchedPayments(t *testing.T) {
	env := setupCartTestEnv(t)
	s := newSandboxStripeHTTPServer(t, env)
	vari := makeSandboxVariant(t, env, "CD-NEG-HTTP", 34900, 1)
	cl := newCartClient(env.ctx, true)
	db := datastore.NewNamespaced(env.carbon.Namespaced(env.ctx))

	cartID, cartTok := createReadyCheckoutCart(t, env, vari.Id(), env.freeShip.Id(), "neg@carbon.ie")
	ownerHdr := map[string]string{"x-publishable-api-key": env.activePubTok, cartTokenHeader: cartTok}

	assertStockFree := func(t *testing.T, label string) {
		t.Helper()
		v := variant.New(db)
		_ = v.GetById(vari.Id())
		rem, _ := stockledger.Limit(v.StockLedger, v.Inventory, v.StockPolicy)
		if rem != 1 {
			t.Fatalf("%s: stock not released (remaining=%d, want 1)", label, rem)
		}
	}

	// 1. Declined card -> 402 + stock released.
	w := doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/complete", "carbon.hanzo.app",
		`{"payment_method_id":"pm_card_chargeDeclined"}`, ownerHdr)
	expectStatus(t, "declined", "POST complete", w, http.StatusPaymentRequired)
	assertStockFree(t, "declined")

	// 2. Amount mismatch PI -> 402 + stock released.
	s.addIntent(&sandboxStripeIntent{
		ID: "pi_bad_amt", Status: "succeeded", Amount: 100, AmountReceived: 100,
		Currency: "eur", Livemode: false, LatestCharge: "ch_bad_amt",
		Metadata: map[string]any{"cart_id": cartID, "org": "carbon"},
	})
	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/complete", "carbon.hanzo.app",
		`{"payment_intent_id":"pi_bad_amt"}`, ownerHdr)
	expectStatus(t, "bad-amount", "POST complete", w, http.StatusPaymentRequired)
	assertStockFree(t, "bad-amount")

	// 3. Currency mismatch PI -> 402 + stock released.
	s.addIntent(&sandboxStripeIntent{
		ID: "pi_bad_cur", Status: "succeeded", Amount: 34900, AmountReceived: 34900,
		Currency: "usd", Livemode: false, LatestCharge: "ch_bad_cur",
		Metadata: map[string]any{"cart_id": cartID, "org": "carbon"},
	})
	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/complete", "carbon.hanzo.app",
		`{"payment_intent_id":"pi_bad_cur"}`, ownerHdr)
	expectStatus(t, "bad-currency", "POST complete", w, http.StatusPaymentRequired)
	assertStockFree(t, "bad-currency")

	// 4. Cross-cart PI replay -> 402 + stock released.
	s.addIntent(&sandboxStripeIntent{
		ID: "pi_other_cart", Status: "succeeded", Amount: 34900, AmountReceived: 34900,
		Currency: "eur", Livemode: false, LatestCharge: "ch_other_cart",
		Metadata: map[string]any{"cart_id": "cart_another_shopper", "org": "carbon"},
	})
	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/complete", "carbon.hanzo.app",
		`{"payment_intent_id":"pi_other_cart"}`, ownerHdr)
	expectStatus(t, "cross-cart-pi", "POST complete", w, http.StatusPaymentRequired)
	assertStockFree(t, "cross-cart-pi")

	// 5. Livemode=true PI on test-mode org -> 402 + stock released.
	s.addIntent(&sandboxStripeIntent{
		ID: "pi_live_on_test", Status: "succeeded", Amount: 34900, AmountReceived: 34900,
		Currency: "eur", Livemode: true, LatestCharge: "ch_live_on_test",
		Metadata: map[string]any{"cart_id": cartID, "org": "carbon"},
	})
	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/complete", "carbon.hanzo.app",
		`{"payment_intent_id":"pi_live_on_test"}`, ownerHdr)
	expectStatus(t, "livemode-mismatch", "POST complete", w, http.StatusPaymentRequired)
	assertStockFree(t, "livemode-mismatch")

	// 6. Refunded charge on PI -> 402 + stock released.
	s.addIntent(&sandboxStripeIntent{
		ID: "pi_refunded", Status: "succeeded", Amount: 34900, AmountReceived: 34900,
		Currency: "eur", Livemode: false, LatestCharge: "ch_refunded", Refunded: true,
		Metadata: map[string]any{"cart_id": cartID, "org": "carbon"},
	})
	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/complete", "carbon.hanzo.app",
		`{"payment_intent_id":"pi_refunded"}`, ownerHdr)
	expectStatus(t, "refunded", "POST complete", w, http.StatusPaymentRequired)
	assertStockFree(t, "refunded")

	// 7. No confirmed orders were created for any refused payment; valid card now succeeds.
	var orders []*order.Order
	_, _ = order.Query(db).GetAll(&orders)
	for _, o := range orders {
		if stateOf(o) == stConfirmed {
			t.Fatalf("confirmed order %s created for refused payment", o.Id())
		}
	}
	w = doJSONReq(cl, http.MethodPost, "/store/carts/"+cartID+"/complete", "carbon.hanzo.app",
		`{"payment_method_id":"pm_card_visa"}`, ownerHdr)
	expectStatus(t, "valid-after-refusals", "POST complete", w, http.StatusOK)
}

func TestStorefrontCheckout_RealStripeSandboxConcurrentOversellRace(t *testing.T) {
	env := setupCartTestEnv(t)
	newSandboxStripeHTTPServer(t, env)
	const stock = 2
	const racers = 8
	// Only a live store takes stock, so the race is run on one.
	env.carbon.NativeCheckout = "live"
	if err := env.carbon.Update(); err != nil {
		t.Fatal(err)
	}
	pay := newFakePay()
	PaymentsFor = func(context.Context, *organization.Organization) (Payments, error) { return pay, nil }
	vari := makeSandboxVariant(t, env, "CD-RACE-HTTP", 34900, stock)
	cl := newCartClient(env.ctx, true)

	type shopper struct{ id, tok string }
	shoppers := make([]shopper, racers)
	for i := 0; i < racers; i++ {
		id, tok := createReadyCheckoutCart(t, env, vari.Id(), env.freeShip.Id(), fmt.Sprintf("racer%d@carbon.ie", i))
		shoppers[i] = shopper{id: id, tok: tok}
	}

	codes := make([]int, racers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			w := doJSONReq(cl, http.MethodPost, "/store/carts/"+shoppers[idx].id+"/complete", "carbon.hanzo.app",
				`{"payment_method_id":"pm_card_visa"}`,
				map[string]string{"x-publishable-api-key": env.activePubTok, cartTokenHeader: shoppers[idx].tok})
			codes[idx] = w.Code
		}(i)
	}
	close(start)
	wg.Wait()

	wins, conflicts := 0, 0
	for i, code := range codes {
		switch code {
		case http.StatusOK:
			wins++
		case http.StatusConflict:
			conflicts++
		default:
			t.Fatalf("racer %d unexpected status %d", i, code)
		}
	}
	if wins != stock || conflicts != racers-stock {
		t.Fatalf("race result: wins=%d conflicts=%d, want %d/%d", wins, conflicts, stock, racers-stock)
	}
	if pay.moved != stock {
		t.Fatalf("charges that took money = %d, want %d", pay.moved, stock)
	}
	db := datastore.NewNamespaced(env.carbon.Namespaced(env.ctx))
	v := variant.New(db)
	_ = v.GetById(vari.Id())
	if rem, managed := stockledger.Limit(v.StockLedger, v.Inventory, v.StockPolicy); !managed || rem != 0 {
		t.Fatalf("expected managed stock remaining=0, got managed=%v rem=%d", managed, rem)
	}
}
