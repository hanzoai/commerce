package checkout

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	square "github.com/square/square-go-sdk/v3"
	sqcheckout "github.com/square/square-go-sdk/v3/checkout"
	sqpaymentlinks "github.com/square/square-go-sdk/v3/checkout/paymentlinks"
	"github.com/square/square-go-sdk/v3/core"
	"github.com/square/square-go-sdk/v3/option"
	"zap-proto.io/zip"

	"hanzo.ai/commerce/billing/engine"
	hostedcheckout "hanzo.ai/commerce/checkout"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/events"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/coupon"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/store"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment"
	"hanzo.ai/commerce/payment/processor"
	squareprovider "hanzo.ai/commerce/payment/providers/square"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/util/json/http"
)

// checkoutLineItem is a provider-agnostic line item used by both Stripe and Square checkout flows.
type checkoutLineItem struct {
	Name     string
	Quantity int
	Amount   int64 // cents
}

type checkoutSessionCustomer struct {
	FullName string `json:"fullName"`
	Email    string `json:"email"`
	Address  string `json:"address"`
	City     string `json:"city"`
	Zip      string `json:"zip"`
}

type checkoutSessionHat struct {
	HatColor  string `json:"hatColor"`
	TextColor string `json:"textColor"`
	Text      string `json:"text"`
	BackText  string `json:"backText"`
	Font      string `json:"font"`
	TextStyle string `json:"textStyle"`
	FlagCode  string `json:"flagCode"`
	Size      string `json:"size"`
}

type checkoutSessionItem struct {
	ID        string  `json:"id"`
	Quantity  int     `json:"quantity"`
	UnitPrice float64 `json:"unitPrice"` // ignored; server computes price
	// Catalog references. When any is set, the server prices the item from the
	// org's real per-org store listing (never from client input) — this is the
	// generic per-org storefront path. The legacy custom-hat path (Hat below) is
	// used only when NO catalog reference resolves to a listing.
	ProductId   string             `json:"productId,omitempty"`
	ProductSlug string             `json:"productSlug,omitempty"`
	VariantSku  string             `json:"variantSku,omitempty"`
	Name        string             `json:"name,omitempty"`
	Hat         checkoutSessionHat `json:"hat"`
}

type checkoutSessionRequest struct {
	Company      string `json:"company"`
	ProviderHint string `json:"providerHint"`
	Currency     string `json:"currency"`
	// NOTE: there is deliberately NO org/tenant field. The org is SOLELY the
	// authenticated principal's (middleware.GetOrganization) — a client can only
	// ever mint checkout for its OWN tenant, never one it names in the body.
	Project     string                  `json:"project"`
	Customer    checkoutSessionCustomer `json:"customer"`
	Items       []checkoutSessionItem   `json:"items"`
	SuccessURL  string                  `json:"successUrl"`
	CancelURL   string                  `json:"cancelUrl"`
	CouponCode  string                  `json:"couponCode,omitempty"`
	ReferrerId  string                  `json:"referrerId,omitempty"`
	AffiliateId string                  `json:"affiliateId,omitempty"`
}

// couponDiscount holds the resolved discount for a checkout session.
type couponDiscount struct {
	Code          string `json:"code"`
	Type          string `json:"type"`
	Amount        int    `json:"amount"`
	DiscountCents int64  `json:"discountCents"`
}

type checkoutSessionResponse struct {
	CheckoutURL   string          `json:"checkoutUrl"`
	SessionID     string          `json:"sessionId"`
	Discount      *couponDiscount `json:"discount,omitempty"`
	OriginalTotal int64           `json:"originalTotal,omitempty"`
	FinalTotal    int64           `json:"finalTotal,omitempty"`
}

// resolveCoupon looks up a coupon by code in the datastore and returns it
// if valid. Returns nil (no error) when couponCode is empty.
func resolveCoupon(c *zip.Ctx, org *organization.Organization, couponCode string) (*coupon.Coupon, error) {
	if couponCode == "" {
		return nil, nil
	}
	// Per-org store (Red MED-1): coupons are per-org merchant entities, created in
	// the org's own store. datastore.New(c) binds the shared systemDB (and drops
	// the namespace), so with the resolver installed it would never find the
	// caller's coupon → every hosted-checkout coupon silently "not found".
	db := datastore.NewNamespaced(org.Namespaced(c.Context()))
	cpn := coupon.New(db)
	ok, err := cpn.Query().Filter("Code_=", strings.ToUpper(strings.TrimSpace(couponCode))).Get()
	if err != nil || !ok {
		return nil, errors.New("coupon not found")
	}
	if !cpn.ValidFor(time.Now()) || !cpn.Redeemable() {
		return nil, errors.New("coupon expired or fully redeemed")
	}
	return cpn, nil
}

// applyDiscount computes the discount amount in cents given a subtotal and coupon.
// Returns the discount in cents (always >= 0).
func applyDiscount(subtotalCents int64, cpn *coupon.Coupon) int64 {
	if cpn == nil {
		return 0
	}
	switch cpn.Type {
	case coupon.Percent:
		// Amount field holds the percentage (e.g. 10 = 10%). Rounded, not floored by
		// integer division: this is the same coupon the order model applies, and the
		// number quoted at checkout has to be the number that ends up on the order.
		discount := int64(currency.Cents(subtotalCents).Percent(cpn.Amount))
		if discount > subtotalCents {
			discount = subtotalCents
		}
		return discount
	case coupon.Flat:
		// Amount field holds cents (e.g. 500 = $5.00)
		discount := int64(cpn.Amount)
		if discount > subtotalCents {
			discount = subtotalCents
		}
		return discount
	default:
		return 0
	}
}

func normalizeColor(color string) string {
	return strings.ToLower(strings.TrimSpace(color))
}

func isWhite(color string) bool {
	c := normalizeColor(color)
	return c == "#fff" || c == "#ffffff" || c == "white" || c == "rgb(255,255,255)"
}

func isBlack(color string) bool {
	c := normalizeColor(color)
	return c == "#000" || c == "#000000" || c == "black" || c == "rgb(0,0,0)"
}

func hatPriceCents(h checkoutSessionHat) int64 {
	// Match storefront pricing logic: $80 only for true white-on-white or black-on-black.
	whiteOnWhite := isWhite(h.HatColor) && isWhite(h.TextColor)
	blackOnBlack := isBlack(h.HatColor) && isBlack(h.TextColor)
	if whiteOnWhite || blackOnBlack {
		return 8000
	}
	return 5000
}

func safeName(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return "MEGA Hat"
	}
	// Square line item name max is limited; keep it tight.
	if len(s) > 60 {
		return s[:60]
	}
	return s
}

// hasCatalogRef reports whether a checkout item references a catalog listing
// (as opposed to a pure custom-hat item priced by configuration).
func hasCatalogRef(it checkoutSessionItem) bool {
	return strings.TrimSpace(it.ProductId) != "" ||
		strings.TrimSpace(it.ProductSlug) != "" ||
		strings.TrimSpace(it.VariantSku) != ""
}

// itemRef returns a human-readable reference for error messages.
func itemRef(it checkoutSessionItem) string {
	for _, s := range []string{it.ProductId, it.ProductSlug, it.VariantSku, it.ID} {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return "(unspecified)"
}

// orgCatalog is the org's default store as a hosted checkout reads it: the
// listings plus a probe of the product records they are keyed by. A listing is
// keyed by its product's id, which is how GET /store/:id/product/:key finds the
// record a listing overlays.
type orgCatalog struct {
	listings   store.Listings
	sortedKeys []string              // pre-sorted listing keys for deterministic fallback scans
	hidden     func(key string) bool // true when a product record keyed key is hidden
}

// recordHidden returns a per-request memoized probe for products in db. A key
// with no product record is a listing-only item and is never hidden by a record.
func recordHidden(db *datastore.Datastore) func(string) bool {
	seen := make(map[string]bool)
	return func(key string) bool {
		if h, ok := seen[key]; ok {
			return h
		}
		p := product.New(db)
		if err := p.GetById(key); err != nil {
			seen[key] = false
			return false
		}
		seen[key] = p.Hidden
		return p.Hidden
	}
}

// loadOrgCatalog loads the org's default (first) store listings from its own
// per-org datastore (Red MED-1: NewNamespaced, not the shared systemDB). Returns
// an empty catalog when the org has no store — callers then reject every
// catalog reference.
func loadOrgCatalog(c *zip.Ctx, org *organization.Organization) orgCatalog {
	db := datastore.NewNamespaced(org.Namespaced(c.Context()))
	s := store.New(db)
	var stores []store.Store
	if _, err := s.Query().All().Limit(1).GetAll(&stores); err != nil || len(stores) == 0 {
		return orgCatalog{}
	}
	listings := stores[0].Listings
	keys := make([]string, 0, len(listings))
	for k := range listings {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return orgCatalog{listings: listings, sortedKeys: keys, hidden: recordHidden(db)}
}

func listingDisplayName(key string, l store.Listing) string {
	name := key
	if l.Name != nil && strings.TrimSpace(*l.Name) != "" {
		name = strings.TrimSpace(*l.Name)
	}
	if len(name) > 60 {
		name = name[:60]
	}
	return name
}

// catalogPrice resolves a checkout item against the org's real catalog and
// returns its listing name and price in cents. The price is authoritative —
// server-side, from the stored listing — never the client's UnitPrice. Returns
// ok=false when no visible, priced listing matches (caller rejects the item).
//
// A listing is visible when neither it nor the product record it is keyed by is
// hidden. Candidates are tried in one fixed order — the listing keyed by the
// item's own id first, then the rest by key — so two listings that match always
// give the same price.
func catalogPrice(cat orgCatalog, it checkoutSessionItem) (string, int64, bool) {
	if cat.listings == nil {
		return "", 0, false
	}
	pid := strings.TrimSpace(it.ProductId)
	slug := strings.TrimSpace(it.ProductSlug)
	sku := strings.TrimSpace(it.VariantSku)
	id := strings.TrimSpace(it.ID)

	// Fast path: O(1) direct lookup by the item's product id (or id) avoids
	// allocating/sorting keys on the common path. Matches the exact priority of
	// GET /store/:id/product/:key.
	for _, ref := range [2]string{pid, id} {
		if ref == "" {
			continue
		}
		l, ok := cat.listings[ref]
		if !ok {
			continue
		}
		if (l.Hidden == nil || !*l.Hidden) && (cat.hidden == nil || !cat.hidden(ref)) {
			if l.Price == nil {
				return "", 0, false
			}
			return listingDisplayName(ref, l), int64(*l.Price), true
		}
		break
	}

	keys := cat.sortedKeys
	if len(keys) != len(cat.listings) {
		keys = make([]string, 0, len(cat.listings))
		for key := range cat.listings {
			keys = append(keys, key)
		}
		sort.Strings(keys)
	}

	for _, key := range keys {
		l := cat.listings[key]
		if l.Hidden != nil && *l.Hidden {
			continue
		}
		match := (pid != "" && (key == pid || l.ProductId == pid || l.VariantId == pid)) ||
			(slug != "" && l.Slug == slug) ||
			(sku != "" && l.SKU == sku) ||
			(id != "" && (key == id || l.ProductId == id || l.Slug == id || l.SKU == id))
		if !match {
			continue
		}
		if cat.hidden != nil && cat.hidden(key) {
			continue
		}
		if l.Price == nil {
			// Matched listing with no price cannot be sold.
			return "", 0, false
		}
		return listingDisplayName(key, l), int64(*l.Price), true
	}
	return "", 0, false
}

func isValidRedirect(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return false
	}
	if u.Host == "" {
		return false
	}
	return true
}

// websiteURLs returns the org's registered website URLs — its OWN domains — for
// the checkout redirect allowlist.
func websiteURLs(org *organization.Organization) []string {
	if org == nil || len(org.Websites) == 0 {
		return nil
	}
	out := make([]string, 0, len(org.Websites))
	for _, w := range org.Websites {
		if u := strings.TrimSpace(w.Url); u != "" {
			out = append(out, u)
		}
	}
	return out
}

// checkoutProcessors is the merchant's own processors a hosted checkout may
// charge: Square on the account squareCheckoutCredentials resolves, never the
// deployment's live account. Stripe is a processor of PaymentIntents only (the
// native intent flow, api/billing); it hosts no checkout page here.
func checkoutProcessors(org *organization.Organization) *processor.Registry {
	reg := processor.NewRegistry(processor.DefaultConfig())
	if token, locationID, err := squareCheckoutCredentials(org); err == nil {
		reg.Register(squareprovider.NewProvider(squareprovider.Config{
			AccessToken: token,
			LocationID:  locationID,
			Environment: org.SquareEnvironment(),
			Org:         org.Name,
		}))
	}
	return reg
}

// sanctionedOnly passes a buyer's country through only when it is sanctioned, so
// the rule refuses it, and otherwise says "unknown", which no processor refuses.
func sanctionedOnly(country string) string {
	if processor.Sanctioned(country) {
		return country
	}
	return ""
}

// currencyType is an ISO 4217 code in the form the processors name currencies.
func currencyType(code string) currency.Type {
	return currency.Type(strings.ToLower(strings.TrimSpace(code)))
}

// squareCheckoutClientForOrg creates a Square Payment Links client using ONLY
// the org's own credentials (payment.Hydrate). Both live and sandbox orgs with
// no Square credentials of their own are refused (fail closed — never falls
// back to the deployment's platform Square credentials).
func squareCheckoutClientForOrg(org *organization.Organization) (*sqpaymentlinks.Client, string, error) {
	token, locationID, err := squareCheckoutCredentials(org)
	if err != nil {
		return nil, "", err
	}

	baseURL := "https://connect.squareup.com"
	if org.TestMode() {
		baseURL = "https://connect.squareupsandbox.com"
	}

	client := sqpaymentlinks.NewClient(core.NewRequestOptions(
		option.WithToken(token),
		option.WithBaseURL(baseURL),
	))
	return client, locationID, nil
}

// squareCheckoutCredentials resolves ONLY the merchant org's own Square
// account for its mode (sandbox or production). It NEVER falls back to
// platform deployment credentials (SQUARE_ACCESS_TOKEN or
// SQUARE_SANDBOX_ACCESS_TOKEN) — a merchant org without its own credentials
// fails closed.
func squareCheckoutCredentials(org *organization.Organization) (token, locationID string, err error) {
	if processor.DisabledByEnv(processor.Square) {
		return "", "", errors.New("square is disabled")
	}
	token, locationID, _, _, _ = payment.OwnSquareCredentials(org)
	if token == "" || locationID == "" {
		return "", "", errors.New("square is not configured for this organization")
	}
	return token, locationID, nil
}

// Sessions creates a provider-agnostic hosted checkout session.
//
// Currently implemented using Square Payment Links (hosted checkout URL).
// When providerHint is "wire", returns wire transfer instructions instead.
func Sessions(c *zip.Ctx) error {
	// A store that sells on Shopify has one way to pay: Shopify's checkout.
	if HandOff != nil {
		if handled, err := HandOff(c); handled {
			return err
		}
	}
	if org, ok := middleware.GetOrganizationOK(c); ok {
		if sellers, err := hub.ShopifySellers(c.Context(), org.Name); err != nil || len(sellers) > 0 {
			return http.Fail(c, 503, "Checkout is not available", ErrSoldOnShopify)
		}
	}
	if middleware.IsPublicStorefrontCart(c) {
		return http.Fail(c, 401, "Authentication required", errors.New("a storefront key is required"))
	}
	var req checkoutSessionRequest
	if err := c.Bind(&req); err != nil {
		return http.Fail(c, 400, "Invalid request", err)
	}

	if len(req.Items) == 0 {
		return http.Fail(c, 400, "No items", errors.New("items is required"))
	}

	currency := strings.ToUpper(strings.TrimSpace(req.Currency))
	if currency == "" {
		currency = "USD"
	}
	if currency != "USD" {
		return http.Fail(c, 400, "Unsupported currency", errors.New("only USD is supported"))
	}

	// Wire transfer: return instructions URL instead of creating a payment link.
	if strings.ToLower(strings.TrimSpace(req.ProviderHint)) == "wire" {
		sessionID := uuid.New().String()
		baseURL := strings.TrimSpace(os.Getenv("BASE_URL"))
		if baseURL == "" {
			baseURL = "https://api.hanzo.ai"
		}
		wireURL := baseURL + "/v1/checkout/wire/instructions"

		return http.Render(c, 200, checkoutSessionResponse{
			CheckoutURL: wireURL,
			SessionID:   sessionID,
		})
	}

	// Org is SOLELY the authenticated principal's — the route's
	// TokenRequired(Admin, Published) branch (service token / Published
	// storefront token) or the IAM identity middleware set it. There is NO
	// request-body/header/env org override on the mint path: one org source, so
	// a caller can only ever mint checkout for its OWN tenant. Fail closed.
	org, ok := authedOrg(c)
	if !ok {
		return http.Fail(c, 401, "Authentication required",
			errors.New("no authenticated organization for checkout"))
	}

	// The minted payment link's post-payment redirect MUST target one of the
	// org's OWN domains — otherwise a link carrying the org's brand and a real
	// charge becomes an open-redirect / phishing pivot.
	sites := websiteURLs(org)
	if !hostedcheckout.AllowedCheckoutRedirect(req.SuccessURL, org.Name, sites, c.Fiber().Host()) {
		return http.Fail(c, 400, "Invalid successUrl",
			errors.New("successUrl must be one of the organization's own domains"))
	}
	if strings.TrimSpace(req.CancelURL) != "" &&
		!hostedcheckout.AllowedCheckoutRedirect(req.CancelURL, org.Name, sites, c.Fiber().Host()) {
		return http.Fail(c, 400, "Invalid cancelUrl",
			errors.New("cancelUrl must be one of the organization's own domains"))
	}

	// Resolve coupon before any external calls so we can fail fast.
	cpn, err := resolveCoupon(c, org, req.CouponCode)
	if err != nil {
		return http.Fail(c, 400, "Invalid coupon", err)
	}

	// Load the org's real per-org catalog once. Items that reference a catalog
	// listing (productId/slug/sku) are priced from the listing SERVER-SIDE — the
	// client-supplied UnitPrice is never trusted. Items with no catalog reference
	// fall back to the legacy custom-hat pricing. An item that DOES reference the
	// catalog but matches no listing is rejected (400) — never silently mispriced.
	catalog := loadOrgCatalog(c, org)

	// Compute subtotal and line items (provider-agnostic).
	items := make([]checkoutLineItem, 0, len(req.Items))
	var subtotalCents int64
	for _, it := range req.Items {
		if it.Quantity <= 0 {
			return http.Fail(c, 400, "Invalid quantity", fmt.Errorf("quantity must be > 0 for item '%s'", it.ID))
		}
		var name string
		var amount int64
		if hasCatalogRef(it) {
			n, a, ok := catalogPrice(catalog, it)
			if !ok {
				return http.Fail(c, 400, "Unknown product", fmt.Errorf("no priced listing for item '%s'", itemRef(it)))
			}
			name, amount = n, a
		} else {
			name = safeName(it.Hat.Text)
			amount = hatPriceCents(it.Hat)
		}
		subtotalCents += amount * int64(it.Quantity)
		items = append(items, checkoutLineItem{Name: name, Quantity: it.Quantity, Amount: amount})
	}

	// Apply coupon discount.
	discountCents := applyDiscount(subtotalCents, cpn)
	finalCents := subtotalCents - discountCents

	// A hosted checkout is a Square Payment Link on the merchant's own Square
	// account. A providerHint other than square or card is refused: Stripe takes
	// payments through the intent flow, not through a page it hosts.
	switch hint := strings.ToLower(strings.TrimSpace(req.ProviderHint)); hint {
	case "", "card", string(processor.Square):
	default:
		return http.Fail(c, 400, "Invalid providerHint", fmt.Errorf("providerHint %q is not square", hint))
	}
	if _, err := checkoutProcessors(org).Fiat(c.Context(), processor.Need{
		Currency: currencyType(currency),
		// Square's countries are where a Square SELLER can be; Payment Links take
		// any buyer's card. Only sanctioned jurisdictions are refused.
		Country: sanctionedOnly(hostedcheckout.RequestCountry(c)),
		Method:  "card",
		Want:    processor.Square,
	}); err != nil {
		return http.Fail(c, 422, "No payment processor takes this checkout", err)
	}
	sessionResp, err := createSquareCheckout(c, org, items, subtotalCents, discountCents, finalCents, cpn, currency, req)

	if err != nil {
		return http.Fail(c, 500, "Failed to create checkout session", err)
	}

	if cpn != nil {
		sessionResp.OriginalTotal = subtotalCents
		sessionResp.FinalTotal = finalCents
		sessionResp.Discount = &couponDiscount{
			Code:          cpn.Code(),
			Type:          string(cpn.Type),
			Amount:        cpn.Amount,
			DiscountCents: discountCents,
		}
	}
	// Publish checkout.started to NATS/JetStream (fire and forget)
	if pub := c.Locals("publisher"); pub != nil {
		if p, ok := pub.(*events.Publisher); ok {
			// Detach from the request (survive client disconnect) but keep trace
			// values — WithoutCancel, not Background. Captured before the goroutine
			// because fiber recycles the request context after the handler returns.
			ctx := context.WithoutCancel(c.Context())
			go func() {
				if pubErr := p.PublishCheckoutStarted(ctx, sessionResp.SessionID, org.Name, finalCents, currency); pubErr != nil {
					log.Error("PublishCheckoutStarted: %v", pubErr, c)
				}
			}()
		}
	}

	// Deliver checkout.started to subscribed billing webhook endpoints (fire and
	// forget, off the money path — same lifecycle point as the bus publisher).
	// Detach the request context (zip recycles c after the handler) before it
	// enters the goroutine, then namespace it to the org.
	engine.Emit(org.Namespaced(context.WithoutCancel(c.Context())), "checkout.started", "checkout_session", sessionResp.SessionID, "", map[string]interface{}{
		"sessionId": sessionResp.SessionID,
		"value":     float64(finalCents) / 100.0,
		"currency":  currency,
	})

	return http.Render(c, 200, sessionResp)
}

// createSquareCheckout creates a Square Payment Link using the org's Square credentials.
func createSquareCheckout(c *zip.Ctx, org *organization.Organization, items []checkoutLineItem, subtotalCents, discountCents, finalCents int64, cpn *coupon.Coupon, currency string, req checkoutSessionRequest) (checkoutSessionResponse, error) {
	client, locationID, err := squareCheckoutClientForOrg(org)
	if err != nil {
		return checkoutSessionResponse{}, err
	}

	lineItems := make([]*square.OrderLineItem, 0, len(items))
	for _, it := range items {
		name := it.Name
		qty := fmt.Sprintf("%d", it.Quantity)
		amount := it.Amount
		cur := square.CurrencyUsd

		lineItems = append(lineItems, &square.OrderLineItem{
			Name:     &name,
			Quantity: qty,
			BasePriceMoney: &square.Money{
				Amount:   &amount,
				Currency: &cur,
			},
		})
	}

	referenceID := uuid.New().String()
	order := &square.Order{
		LocationID:  locationID,
		LineItems:   lineItems,
		ReferenceID: &referenceID,
	}

	if discountCents > 0 && cpn != nil {
		discountUID := "coupon-discount"
		discountName := strings.ToUpper(cpn.Code())
		discountType := square.OrderLineItemDiscountTypeFixedAmount
		discountScope := square.OrderLineItemDiscountScopeOrder
		cur := square.CurrencyUsd
		order.Discounts = []*square.OrderLineItemDiscount{
			{
				UID:   &discountUID,
				Name:  &discountName,
				Type:  &discountType,
				Scope: &discountScope,
				AmountMoney: &square.Money{
					Amount:   &discountCents,
					Currency: &cur,
				},
			},
		}
	}

	redirectURL := req.SuccessURL
	askShipping := false
	checkoutOptions := &square.CheckoutOptions{
		RedirectURL:           &redirectURL,
		AskForShippingAddress: &askShipping,
	}

	buyerEmail := strings.TrimSpace(req.Customer.Email)
	buyerName := strings.TrimSpace(req.Customer.FullName)
	buyerAddressLine1 := strings.TrimSpace(req.Customer.Address)
	buyerCity := strings.TrimSpace(req.Customer.City)
	buyerZip := strings.TrimSpace(req.Customer.Zip)

	var prePop *square.PrePopulatedData
	if buyerEmail != "" || buyerAddressLine1 != "" {
		prePop = &square.PrePopulatedData{
			BuyerEmail: &buyerEmail,
			BuyerAddress: &square.Address{
				FirstName:    &buyerName,
				AddressLine1: &buyerAddressLine1,
				Locality:     &buyerCity,
				PostalCode:   &buyerZip,
			},
		}
	}

	desc := strings.TrimSpace(req.Company)
	if desc == "" {
		desc = "Checkout"
	}
	idempotency := uuid.New().String()

	createReq := &sqcheckout.CreatePaymentLinkRequest{
		IdempotencyKey:   &idempotency,
		Description:      &desc,
		Order:            order,
		CheckoutOptions:  checkoutOptions,
		PrePopulatedData: prePop,
	}

	sqResp, err := client.Create(c.Context(), createReq)
	if err != nil {
		return checkoutSessionResponse{}, fmt.Errorf("square API: %w", err)
	}
	if len(sqResp.Errors) > 0 {
		return checkoutSessionResponse{}, fmt.Errorf("square: %s", sqResp.Errors[0].String())
	}
	if sqResp.PaymentLink == nil || sqResp.PaymentLink.ID == nil || sqResp.PaymentLink.URL == nil {
		return checkoutSessionResponse{}, errors.New("square: missing payment link in response")
	}

	return checkoutSessionResponse{
		CheckoutURL: *sqResp.PaymentLink.URL,
		SessionID:   *sqResp.PaymentLink.ID,
	}, nil
}
