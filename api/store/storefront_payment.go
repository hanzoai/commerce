// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	stdjson "encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/cart"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment"
	"hanzo.ai/commerce/payment/processor"
	stripeprovider "hanzo.ai/commerce/payment/providers/stripe"
	"hanzo.ai/commerce/util/json/http"
)

const (
	cartMetaPaymentCollection = "_payment_collection"

	paymentProviderSystemDefault = "pp_system_default"
	paymentProviderStripe        = "pp_stripe_stripe"
	paymentProviderHanzoDefault  = "pp_hanzo-payments_default"
)

// StorePaymentSessionDTO is a Medusa-compatible payment session inside a
// storefront payment collection. Monetary fields are in major currency units.
type StorePaymentSessionDTO struct {
	ID           string         `json:"id"`
	Amount       float64        `json:"amount"`
	CurrencyCode string         `json:"currency_code"`
	ProviderID   string         `json:"provider_id"`
	Data         map[string]any `json:"data"`
	Status       string         `json:"status"`
	AuthorizedAt string         `json:"authorized_at,omitempty"`
}

// StorePaymentCollectionDTO is a Medusa-compatible payment collection attached
// to a storefront cart. Monetary fields are in major currency units.
type StorePaymentCollectionDTO struct {
	ID               string                    `json:"id"`
	CurrencyCode     string                    `json:"currency_code"`
	Amount           float64                   `json:"amount"`
	AuthorizedAmount float64                   `json:"authorized_amount,omitempty"`
	CapturedAmount   float64                   `json:"captured_amount,omitempty"`
	RefundedAmount   float64                   `json:"refunded_amount,omitempty"`
	Status           string                    `json:"status"`
	PaymentProviders []StorePaymentProviderDTO `json:"payment_providers"`
	PaymentSessions  []StorePaymentSessionDTO  `json:"payment_sessions"`
	CompletedAt      string                    `json:"completed_at,omitempty"`
	CreatedAt        string                    `json:"created_at,omitempty"`
	UpdatedAt        string                    `json:"updated_at,omitempty"`
}

type storeCreatePaymentCollectionReq struct {
	CartID string `json:"cart_id"`
}

type storeCreatePaymentSessionReq struct {
	ProviderID string         `json:"provider_id"`
	Data       map[string]any `json:"data,omitempty"`
}

type storedPaymentSession struct {
	ID           string         `json:"id"`
	ProviderID   string         `json:"provider_id"`
	AmountCents  currency.Cents `json:"amount_cents"`
	CurrencyCode string         `json:"currency_code"`
	Status       string         `json:"status"`
	Data         map[string]any `json:"data,omitempty"`
	AuthorizedAt string         `json:"authorized_at,omitempty"`
	CreatedAt    string         `json:"created_at,omitempty"`
	UpdatedAt    string         `json:"updated_at,omitempty"`
}

type storedPaymentCollection struct {
	ID          string                 `json:"id"`
	CartID      string                 `json:"cart_id"`
	Status      string                 `json:"status"`
	Sessions    []storedPaymentSession `json:"sessions,omitempty"`
	CompletedAt string                 `json:"completed_at,omitempty"`
	CreatedAt   string                 `json:"created_at,omitempty"`
	UpdatedAt   string                 `json:"updated_at,omitempty"`
}

type stripeIntentCreator func(ctx context.Context, org *organization.Organization, keys stripeprovider.Credentials, in processor.LocalIntent) (*processor.LocalIntentOut, error)

var (
	stripeHooksMu  sync.RWMutex
	stripeCreateFn stripeIntentCreator = defaultStripeIntentCreator
)

func defaultStripeIntentCreator(ctx context.Context, _ *organization.Organization, keys stripeprovider.Credentials, in processor.LocalIntent) (*processor.LocalIntentOut, error) {
	p := stripeprovider.NewProvider(stripeprovider.Config{
		SecretKey:      keys.SecretKey,
		PublishableKey: keys.PublishableKey,
	})
	return p.CreateLocalIntent(ctx, in)
}

func getStripeCreateHook() stripeIntentCreator {
	stripeHooksMu.RLock()
	fn := stripeCreateFn
	stripeHooksMu.RUnlock()
	return fn
}

func setStripeCreateHook(create stripeIntentCreator) func() {
	stripeHooksMu.Lock()
	prev := stripeCreateFn
	if create != nil {
		stripeCreateFn = create
	}
	stripeHooksMu.Unlock()
	return func() {
		stripeHooksMu.Lock()
		stripeCreateFn = prev
		stripeHooksMu.Unlock()
	}
}

func isStripePaymentProvider(providerID string) bool {
	return providerID == paymentProviderStripe || providerID == paymentProviderHanzoDefault
}

func resolveStripeKeysForSession(ctx context.Context, org *organization.Organization) stripeprovider.Credentials {
	if org == nil {
		return stripeprovider.Credentials{}
	}
	o := *org
	if org.NativeCheckout == "live" {
		o.Live = true
	} else if org.NativeCheckout == "test" {
		o.Live = false
	}
	payment.Hydrate(zip.WithCaller(ctx, zip.Caller{Org: org.Name}), &o, "stripe")
	// Merchant storefront sessions MUST use ONLY the merchant org's own
	// mode-matched Stripe keys — NEVER Hanzo's platform Stripe credentials.
	hook := o.Stripe.Test.WebhookSecret
	if o.Live {
		hook = o.Stripe.Live.WebhookSecret
	}
	if hook == "" {
		return stripeprovider.Credentials{}
	}
	return payment.OwnStripeKeys(&o)
}

func newPaymentCollectionID(cartID string) (string, error) {
	if !strings.HasPrefix(cartID, "cart_") {
		return "", fmt.Errorf("invalid cart id")
	}
	cartSuffix := strings.TrimPrefix(cartID, "cart_")
	if len(cartSuffix) != 32 {
		return "", fmt.Errorf("invalid cart id")
	}
	if _, err := hex.DecodeString(cartSuffix); err != nil {
		return "", fmt.Errorf("invalid cart id")
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "pay_col_" + cartSuffix + "_" + hex.EncodeToString(b), nil
}

func cartIDFromPaymentCollectionID(payColID string) (string, bool) {
	if !strings.HasPrefix(payColID, "pay_col_") {
		return "", false
	}
	rest := strings.TrimPrefix(payColID, "pay_col_")
	parts := strings.Split(rest, "_")
	if len(parts) != 2 || len(parts[0]) != 32 || len(parts[1]) != 32 {
		return "", false
	}
	for _, part := range parts {
		if _, err := hex.DecodeString(part); err != nil {
			return "", false
		}
	}
	return "cart_" + parts[0], true
}

func newPaymentSessionID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "payses_" + hex.EncodeToString(b), nil
}

func readStoredPaymentCollection(car *cart.Cart) *storedPaymentCollection {
	if car == nil || car.Metadata == nil {
		return nil
	}
	raw, ok := car.Metadata[cartMetaPaymentCollection]
	if !ok || raw == nil {
		return nil
	}
	b, err := stdjson.Marshal(raw)
	if err != nil {
		return nil
	}
	var out storedPaymentCollection
	if err := stdjson.Unmarshal(b, &out); err != nil || out.ID == "" {
		return nil
	}
	return &out
}

func writeStoredPaymentCollection(car *cart.Cart, pc *storedPaymentCollection) {
	ensureCartMeta(car)
	if pc == nil {
		delete(car.Metadata, cartMetaPaymentCollection)
		return
	}
	car.Metadata[cartMetaPaymentCollection] = pc
}

func activeStripeIntentID(car *cart.Cart) string {
	pc := readStoredPaymentCollection(car)
	if pc == nil {
		return ""
	}
	for _, s := range pc.Sessions {
		if (s.Status == "pending" || s.Status == "authorized") && isStripePaymentProvider(s.ProviderID) {
			if id, ok := s.Data["id"].(string); ok && strings.HasPrefix(strings.TrimSpace(id), "pi_") {
				return strings.TrimSpace(id)
			}
		}
	}
	return ""
}

func activeManualPaymentSessionID(car *cart.Cart) string {
	pc := readStoredPaymentCollection(car)
	if pc == nil {
		return ""
	}
	for _, s := range pc.Sessions {
		if (s.Status == "pending" || s.Status == "authorized") && s.ProviderID == paymentProviderSystemDefault {
			return s.ID
		}
	}
	return ""
}

func markPaymentCollectionCompleted(car *cart.Cart, now time.Time) {
	pc := readStoredPaymentCollection(car)
	if pc == nil {
		return
	}
	ts := now.UTC().Format(time.RFC3339)
	for i := range pc.Sessions {
		if pc.Sessions[i].Status == "pending" {
			pc.Sessions[i].Status = "authorized"
			pc.Sessions[i].AuthorizedAt = ts
			pc.Sessions[i].UpdatedAt = ts
		}
	}
	pc.Status = "completed"
	pc.CompletedAt = ts
	pc.UpdatedAt = ts
	writeStoredPaymentCollection(car, pc)
}

func resolveCartCurrency(ctx context.Context, org *organization.Organization, car *cart.Cart) string {
	cur := strings.ToLower(strings.TrimSpace(string(car.Currency)))
	if cur != "" {
		return cur
	}
	regions, fallbackCur, _ := loadStoreRegionsForOrg(ctx, org)
	if regID := metaString(car.Metadata, cartMetaRegionID); regID != "" {
		for i := range regions {
			if regions[i].ID == regID && regions[i].CurrencyCode != "" {
				return regions[i].CurrencyCode
			}
		}
	}
	if len(regions) > 0 && regions[0].CurrencyCode != "" {
		return regions[0].CurrencyCode
	}
	if fallbackCur != "" {
		return fallbackCur
	}
	return "usd"
}

func projectPaymentCollection(ctx context.Context, org *organization.Organization, car *cart.Cart, pc *storedPaymentCollection) *StorePaymentCollectionDTO {
	if pc == nil {
		return nil
	}
	cur := resolveCartCurrency(ctx, org, car)
	providers, _ := StorefrontPaymentProviders(ctx, org)
	if providers == nil {
		providers = []StorePaymentProviderDTO{}
	}

	sessions := make([]StorePaymentSessionDTO, 0, len(pc.Sessions))
	var authorizedCents currency.Cents
	for _, s := range pc.Sessions {
		sCur := strings.ToLower(strings.TrimSpace(s.CurrencyCode))
		if sCur == "" {
			sCur = cur
		}
		data := s.Data
		if data == nil {
			data = map[string]any{}
		}
		sessions = append(sessions, StorePaymentSessionDTO{
			ID:           s.ID,
			Amount:       majorAmount(s.AmountCents, sCur),
			CurrencyCode: sCur,
			ProviderID:   s.ProviderID,
			Data:         data,
			Status:       s.Status,
			AuthorizedAt: s.AuthorizedAt,
		})
		if s.Status == "authorized" || s.Status == "captured" {
			authorizedCents += s.AmountCents
		}
	}

	status := pc.Status
	if status == "" {
		status = "not_paid"
	}

	dto := &StorePaymentCollectionDTO{
		ID:               pc.ID,
		CurrencyCode:     cur,
		Amount:           majorAmount(car.Total, cur),
		Status:           status,
		PaymentProviders: providers,
		PaymentSessions:  sessions,
		CompletedAt:      pc.CompletedAt,
		CreatedAt:        pc.CreatedAt,
		UpdatedAt:        pc.UpdatedAt,
	}
	if authorizedCents > 0 {
		dto.AuthorizedAmount = majorAmount(authorizedCents, cur)
	}
	return dto
}

func findOwnedCartByPaymentCollection(c *zip.Ctx, org *organization.Organization, payColID string) (*cart.Cart, *datastore.Datastore, *storedPaymentCollection, bool) {
	payColID = strings.TrimSpace(payColID)
	cartID, ok := cartIDFromPaymentCollectionID(payColID)
	if !ok {
		return nil, nil, nil, false
	}
	car, db, ok := findOwnedCart(c, org, cartID)
	if !ok {
		return nil, nil, nil, false
	}
	pc := readStoredPaymentCollection(car)
	if pc == nil || subtle.ConstantTimeCompare([]byte(pc.ID), []byte(payColID)) != 1 {
		return nil, nil, nil, false
	}
	return car, db, pc, true
}

// createStorePaymentCollection handles POST /store/payment-collections.
//
// Create or reuse the active payment collection for a storefront cart. Requires
// cart_id in the body, verifies cart ownership inside the caller org's namespace
// (404 otherwise), and refuses already-completed carts with 409. Idempotent:
// returns the existing non-canceled, non-completed collection on the cart when
// present, otherwise creates a new one in not_paid status.
func createStorePaymentCollection(c *zip.Ctx) error {
	setCartNoStoreHeaders(c)
	org := middleware.GetOrganization(c)
	if org == nil {
		return http.Fail(c, 401, "No organization in context", nil)
	}

	var req storeCreatePaymentCollectionReq
	if err := stdjson.Unmarshal(c.Body(), &req); err != nil {
		return http.Fail(c, 400, "Failed to decode request body", err)
	}
	cartID := strings.TrimSpace(req.CartID)
	if cartID == "" {
		return http.Fail(c, 400, "cart_id is required", nil)
	}

	car, db, ok := findOwnedCart(c, org, cartID)
	if !ok {
		return http.Fail(c, 404, fmt.Sprintf("Cart %q not found", cartID), nil)
	}
	if car.Status == cart.Ordered {
		return alreadyOrdered(c, db, car)
	}

	ctx := c.Context()
	now := time.Now().UTC().Format(time.RFC3339)

	// Idempotent: reuse active payment collection on the same cart.
	if existing := readStoredPaymentCollection(car); existing != nil &&
		existing.Status != "canceled" && existing.Status != "completed" {
		existing.UpdatedAt = now
		writeStoredPaymentCollection(car, existing)
		if err := car.Update(); err != nil {
			return http.Fail(c, 500, "Failed to update payment collection", err)
		}
		dto := projectPaymentCollection(ctx, org, car, existing)
		return http.Render(c, 200, map[string]any{"payment_collection": dto})
	}

	payColID, err := newPaymentCollectionID(car.Id())
	if err != nil {
		return http.Fail(c, 500, "Failed to create payment collection", err)
	}
	pc := &storedPaymentCollection{
		ID:        payColID,
		CartID:    car.Id(),
		Status:    "not_paid",
		Sessions:  []storedPaymentSession{},
		CreatedAt: now,
		UpdatedAt: now,
	}
	writeStoredPaymentCollection(car, pc)
	if err := car.Update(); err != nil {
		return http.Fail(c, 500, "Failed to save payment collection", err)
	}

	dto := projectPaymentCollection(ctx, org, car, pc)
	return http.Render(c, 200, map[string]any{"payment_collection": dto})
}

// createStorePaymentSession handles POST /store/payment-collections/:paycolid/payment-sessions.
//
// Initialize a payment session on a storefront payment collection for the chosen
// provider. Supports Stripe (creating a PaymentIntent and returning its id and
// client_secret) and the system-default manual provider in non-live stores,
// rejecting empty carts, zero-total Stripe carts, unconfigured providers, or
// unsupported provider_id values with 400 and upstream Stripe failures with 502.
// Owner-checked through the owning cart in the org's namespace (404 otherwise)
// and refuses completed carts with 409.
func createStorePaymentSession(c *zip.Ctx) error {
	setCartNoStoreHeaders(c)
	org := middleware.GetOrganization(c)
	if org == nil {
		return http.Fail(c, 401, "No organization in context", nil)
	}

	payColID := strings.TrimSpace(c.Param("paycolid"))
	car, db, pc, ok := findOwnedCartByPaymentCollection(c, org, payColID)
	if !ok {
		return http.Fail(c, 404, fmt.Sprintf("Payment collection %q not found", payColID), nil)
	}
	if car.Status == cart.Ordered {
		return alreadyOrdered(c, db, car)
	}

	var req storeCreatePaymentSessionReq
	if err := stdjson.Unmarshal(c.Body(), &req); err != nil {
		return http.Fail(c, 400, "Failed to decode request body", err)
	}
	providerID := strings.TrimSpace(req.ProviderID)
	if providerID == "" {
		return http.Fail(c, 400, "provider_id is required", nil)
	}
	if len(car.Items) == 0 {
		return http.Fail(c, 400, "Cart is empty", nil)
	}

	if !payable(c.Context(), org) {
		return failWith(c, &checkoutError{403, "native_checkout_disabled", "checkout for this store is not handled here"})
	}

	ctx := c.Context()
	cur := resolveCartCurrency(ctx, org, car)
	now := time.Now().UTC().Format(time.RFC3339)

	sessID, err := newPaymentSessionID()
	if err != nil {
		return http.Fail(c, 500, "Failed to create payment session", err)
	}

	sessData := map[string]any{}
	switch {
	case providerID == paymentProviderSystemDefault:
		if org.NativeCheckout == "live" || (!org.TestMode() && resolveStripeKeysForSession(ctx, org).SecretKey != "") {
			return http.Fail(c, 400, "Manual payment provider is not enabled for this live store", nil)
		}
		if resolveStripeKeysForSession(ctx, org).SecretKey == "" {
			return http.Fail(c, 503, "Stripe payment provider is not configured for this store", ErrPaymentsNotConfigured)
		}
	case isStripePaymentProvider(providerID):
		keys := resolveStripeKeysForSession(ctx, org)
		if keys.SecretKey == "" {
			return http.Fail(c, 503, "Stripe payment provider is not configured for this store", ErrPaymentsNotConfigured)
		}
		// Refused before any card is asked for: what cannot be sold is not paid.
		q, qerr := quoteCart(db, car)
		if qerr != nil {
			return failWith(c, qerr)
		}
		if q.total <= 0 {
			return http.Fail(c, 400, "Cart total must be greater than zero for Stripe payment", nil)
		}
		car.Items, car.Shipping = q.lines, q.shipping
		recalculateCartTotals(car)
		saveOffSession := false
		if req.Data != nil {
			if sfu, ok := req.Data["setup_future_usage"].(string); ok && sfu == "off_session" {
				saveOffSession = true
			}
		}
		// The same basket asked again is the same intent. Anything else gets a key
		// that counts the intents cancelled so far, so none of them comes back.
		basket := basketHash(q, car.Email, saveOffSession)
		key := fmt.Sprintf("storefront-pi:%s:%s:%d:%d:%s", car.Id(), pc.ID, cartAttempt(car), cancelledIntents(car), basket)
		if d := activeStripeData(car); d["basket"] == basket {
			if used, ok := d["key"].(string); ok && used != "" {
				key = used
			}
		}
		createFn := getStripeCreateHook()
		out, err := createFn(ctx, org, keys, processor.LocalIntent{
			Amount:            int64(q.total),
			Currency:          cur,
			Hold:              true,
			Key:               key,
			Desc:              fmt.Sprintf("Storefront cart %s", car.Id()),
			ReceiptEmail:      car.Email,
			SaveForOffSession: saveOffSession,
			Metadata: map[string]any{
				"cart_id":               car.Id(),
				"payment_collection_id": pc.ID,
				"order_id":              orderIDOf(car),
				"org":                   org.Name,
			},
		})
		if err != nil {
			return http.Fail(c, 502, "Failed to initialize Stripe payment session", err)
		}
		if out == nil || strings.TrimSpace(out.ID) == "" || strings.TrimSpace(out.ClientSecret) == "" {
			return http.Fail(c, 502, "Stripe payment session missing intent secret", nil)
		}
		sessData = map[string]any{
			"id":            out.ID,
			"client_secret": out.ClientSecret,
			"basket":        basket,
			"key":           key,
		}
	default:
		return http.Fail(c, 400, fmt.Sprintf("Unsupported payment provider %q", providerID), nil)
	}

	sess := storedPaymentSession{
		ID:           sessID,
		ProviderID:   providerID,
		AmountCents:  car.Total,
		CurrencyCode: cur,
		Status:       "pending",
		Data:         sessData,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	// The payment this replaces is given back, so no stray hold stays on a card.
	if old := activeStripeIntentID(car); old != "" && old != sessData["id"] {
		countCancelled(car)
		if pays, err := PaymentsFor(ctx, org); err != nil {
			log.Warn("replaced payment intent %s not cancelled: %v", old, err, ctx)
		} else if err := pays.CancelIntent(ctx, old); err != nil {
			log.Warn("replaced payment intent %s not cancelled: %v", old, err, ctx)
		}
	}
	// Keep the newly selected session first so storefront PaymentButton
	// (`payment_sessions[0]` / `.find(s => s.status === "pending")`) always reads it.
	pc.Sessions = []storedPaymentSession{sess}
	pc.Status = "awaiting"
	pc.UpdatedAt = now
	writeStoredPaymentCollection(car, pc)

	if err := car.Update(); err != nil {
		return http.Fail(c, 500, "Failed to save payment session", err)
	}

	dto := projectPaymentCollection(ctx, org, car, pc)
	return http.Render(c, 200, map[string]any{"payment_collection": dto})
}

// basketHash is what an intent was made for.
func basketHash(q *quote, email string, saveOffSession bool) string {
	h := sha256.New()
	for _, li := range q.lines {
		fmt.Fprintf(h, "%s|%d|%d\n", lineSource(li), li.Quantity, li.Price)
	}
	fmt.Fprintf(h, "%d|%d|%s|%s|%t", q.shipping, q.total, q.cur, email, saveOffSession)
	return hex.EncodeToString(h.Sum(nil)[:16])
}

const cartMetaCancelled = "_intents_cancelled"

func cancelledIntents(car *cart.Cart) int {
	switch v := car.Metadata[cartMetaCancelled].(type) {
	case int:
		return v
	case float64:
		return int(v)
	}
	return 0
}

func countCancelled(car *cart.Cart) {
	ensureCartMeta(car)
	car.Metadata[cartMetaCancelled] = cancelledIntents(car) + 1
}

// activeStripeData is what the cart's live payment session holds.
func activeStripeData(car *cart.Cart) map[string]any {
	if pc := readStoredPaymentCollection(car); pc != nil {
		for _, s := range pc.Sessions {
			if isStripePaymentProvider(s.ProviderID) {
				return s.Data
			}
		}
	}
	return nil
}
