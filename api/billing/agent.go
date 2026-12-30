package billing

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/billing/engine"
	"hanzo.ai/commerce/checkout"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/checkoutsession"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/pendingintent"
	"hanzo.ai/commerce/payment/processor"
	orgpkg "hanzo.ai/commerce/pkg/org"
	jsonhttp "hanzo.ai/commerce/util/json/http"
)

// This file is the headless purchase surface: a machine-readable USD catalog, a checkout an
// agent creates, updates and completes in JSON, and the order it confirms. Payment arrives as
// a shared payment token the buyer granted the agent (charged through the same processor
// adapter, risk, refund and dispute paths as any card) or as a stablecoin deposit.

// agentVersion names the shape of this surface for clients.
const agentVersion = "1"

// creditPacks are the amounts of USD credit the catalog lists, in cents, within the top-up
// bounds.
var creditPacks = []int64{500, 1000, 2500, 5000, 10000, 25000, 50000}

// agentToken is the payment method type of a stored shared payment token.
const agentToken = "agent_token"

// CreditPack is an amount of USD credit for sale.
type CreditPack struct {
	ID       string `json:"id"`
	UsdCents int64  `json:"usdCents"`
}

// PaymentOption is a way the catalog says a checkout can be paid.
type PaymentOption struct {
	Type      string   `json:"type"`
	Processor string   `json:"processor"`
	Currency  string   `json:"currency"`
	Networks  []string `json:"networks,omitempty"`
	// Recurring says a token of this type may renew a subscription when it carries a
	// recurring interval.
	Recurring bool `json:"recurring,omitempty"`
}

// CatalogOut is the machine-readable USD catalog.
type CatalogOut struct {
	Version     string            `json:"version"`
	Currency    string            `json:"currency"`
	Plans       []PlanView        `json:"plans"`
	CreditPacks []CreditPack      `json:"creditPacks"`
	Payment     []PaymentOption   `json:"payment"`
	Links       map[string]string `json:"links"`
}

// ReadCatalog is what is for sale and how it can be paid for, in dollars.
func ReadCatalog(ctx context.Context, org *organization.Organization, host string) (*CatalogOut, error) {
	plans, err := ReadPlans(ctx, host, "", nil)
	if err != nil {
		return nil, err
	}
	paid := plans[:0:0]
	for _, p := range plans {
		if p.Price > 0 && !p.ContactSales {
			paid = append(paid, p)
		}
	}
	min, max := topupBounds()
	out := &CatalogOut{Version: agentVersion, Currency: "usd", Plans: paid, CreditPacks: []CreditPack{}, Payment: []PaymentOption{}, Links: agentLinks()}
	for _, c := range creditPacks {
		if c >= min && c <= max {
			out.CreditPacks = append(out.CreditPacks, CreditPack{ID: fmt.Sprintf("credit-%d", c), UsdCents: c})
		}
	}
	hasStablecoin := false
	if org != nil {
		reg := processorsForOrg(org)
		if p, e := reg.Registered(processor.Stripe); e == nil && p.IsAvailable(ctx) {
			if _, ok := p.(processor.GrantReader); ok {
				out.Payment = append(out.Payment, PaymentOption{Type: "shared_payment_token", Processor: "stripe", Currency: "usd", Recurring: true})
			}
		}
		if s := stripeStablecoins(ctx, reg); s.On {
			out.Payment = append(out.Payment, PaymentOption{Type: "stablecoin", Processor: "stripe", Currency: s.Currency, Networks: s.Networks})
			hasStablecoin = true
		}
	}
	for _, opt := range nativeCryptoPaymentOptions(ctx) {
		if opt.Type == "stablecoin" && hasStablecoin {
			continue
		}
		out.Payment = append(out.Payment, opt)
	}
	return out, nil
}

func agentLinks() map[string]string {
	return map[string]string{
		"catalog":   "/v1/billing/catalog",
		"discovery": "/v1/billing/discovery",
		"checkouts": "/v1/billing/checkouts",
		"orders":    "/v1/billing/orders",
	}
}

// Discovery tells an agent where the purchase surface is and what it speaks.
type Discovery struct {
	Version  string            `json:"version"`
	Currency string            `json:"currency"`
	Links    map[string]string `json:"links"`
	// Lifecycle is the checkout's verbs, in order.
	Lifecycle []string `json:"lifecycle"`
	// Payment lists the payment types a checkout completes with.
	Payment []string `json:"payment"`
	// Renewal says how a subscription is renewed by an agent.
	Renewal string `json:"renewal"`
}

// GetBillingCatalog serves the catalog.
//
//	GET /v1/billing/catalog
func GetBillingCatalog(c *zip.Ctx) error {
	host := checkout.RequestHost(c)
	org, ok := middleware.GetOrganizationOK(c)
	if !ok || org == nil {
		// Anonymous: the catalog is the brand the host names.
		org, _ = orgpkg.Resolve(c.Context(), checkout.BrandSlugForHost(host))
	}
	out, err := ReadCatalog(c.Context(), org, host)
	if err != nil {
		return jsonhttp.Fail(c, 503, "the catalog is unavailable", err)
	}
	return c.JSON(200, out)
}

// nativeCryptoPaymentOptions builds agent-facing catalog PaymentOptions from the
// live native/exchange crypto deposit rail (e.g. Kraken) whenever GetCryptoOptions
// has active assets. Stablecoin networks put "base" first for deterministic defaults.
func nativeCryptoPaymentOptions(ctx context.Context) []PaymentOption {
	opts, err := GetCryptoOptions(ctx)
	if err != nil || len(opts.Assets) == 0 {
		return nil
	}
	procName := "crypto"
	if cp, cerr := cryptoProcessor(ctx, ""); cerr == nil && cp != nil {
		procName = string(cp.Type())
	}
	stableSet := make(map[string]bool)
	nonStableSet := make(map[string]bool)
	for _, a := range opts.Assets {
		ch := strings.ToLower(strings.TrimSpace(a.Chain))
		if ch == "" {
			continue
		}
		if a.Stablecoin || isStableCryptoToken(a.Token) {
			stableSet[ch] = true
		} else {
			nonStableSet[ch] = true
		}
	}
	orderNetworks := func(set map[string]bool, preferFirst string) []string {
		out := make([]string, 0, len(set))
		if preferFirst != "" && set[preferFirst] {
			out = append(out, preferFirst)
		}
		for _, ch := range sortedKeys(set) {
			if ch == preferFirst {
				continue
			}
			out = append(out, ch)
		}
		return out
	}

	var out []PaymentOption
	if len(stableSet) > 0 {
		out = append(out, PaymentOption{
			Type:      "stablecoin",
			Processor: procName,
			Currency:  "usdc",
			Networks:  orderNetworks(stableSet, "base"),
		})
	}
	if len(nonStableSet) > 0 {
		out = append(out, PaymentOption{
			Type:      "crypto",
			Processor: procName,
			Currency:  "usd",
			Networks:  orderNetworks(nonStableSet, "bitcoin"),
		})
	}
	return out
}

// ReadDiscovery builds the live agent discovery document based on the enabled
// payment processors (Stripe shared payment tokens + Kraken/native stablecoin
// and non-stablecoin crypto rails).
func ReadDiscovery(ctx context.Context) Discovery {
	payments := make([]string, 0, 3)
	seen := make(map[string]bool, 3)
	addPayment := func(t string) {
		if !seen[t] {
			seen[t] = true
			payments = append(payments, t)
		}
	}

	stripeEnabled := !processor.DisabledByPolicy(processor.Stripe)
	renewal := ""
	if stripeEnabled {
		addPayment("shared_payment_token")
		addPayment("stablecoin")
		renewal = "A subscription renews on a shared payment token whose usage limits carry a recurring interval and a maximum at least the plan's renewal amount. A renewal the token cannot cover leaves the subscription past due and announces renewal.action_required with the path to supply a fresh token: POST /v1/billing/invoices/{id}/agent-token."
	}
	for _, opt := range nativeCryptoPaymentOptions(ctx) {
		addPayment(opt.Type)
	}

	return Discovery{
		Version:   agentVersion,
		Currency:  "usd",
		Links:     agentLinks(),
		Lifecycle: []string{"POST /v1/billing/checkouts", "PATCH /v1/billing/checkouts/{id}", "POST /v1/billing/checkouts/{id}/complete", "GET /v1/billing/orders/{id}"},
		Payment:   payments,
		Renewal:   renewal,
	}
}

// GetBillingDiscovery serves the discovery metadata.
//
//	GET /v1/billing/discovery
func GetBillingDiscovery(c *zip.Ctx) error {
	return c.JSON(200, ReadDiscovery(c.Context()))
}

// ---- crypto top-up: Stripe stablecoins, headless ----

// CryptoTopupIn opens a stablecoin payment for AmountCents of USD credit.
type CryptoTopupIn struct {
	Subject        string
	AmountCents    int64
	Network        string
	IdempotencyKey string
}

// CryptoTopupOut is where to send the stablecoin: per network the address and the tokens it
// takes. Nothing is credited until the deposit is confirmed on chain and Stripe reports the
// payment succeeded, once.
type CryptoTopupOut struct {
	IntentID    string                     `json:"intentId"`
	AmountCents int64                      `json:"amountCents"`
	Currency    string                     `json:"currency"`
	UsdOnly     bool                       `json:"usdOnly"`
	Addresses   []processor.DepositAddress `json:"addresses"`
	Status      string                     `json:"status"`
}

// stripeDeposit opens a Stripe stablecoin deposit of cents USD on a network, after checking
// the account can take stablecoins now. It records nothing: each caller registers the intent
// for what it pays.
func stripeDeposit(ctx context.Context, org *organization.Organization, subject string, cents int64, network, key, desc string) (*processor.StablecoinDeposit, string, *PaymentFault) {
	reg := processorsForOrg(org)
	ready := stripeStablecoins(ctx, reg)
	if !ready.On {
		return nil, "", fault(503, "stablecoin payments are not available right now: "+ready.Why, nil)
	}
	network = strings.ToLower(strings.TrimSpace(network))
	if network == "" {
		network = ready.Networks[0]
	}
	ok := false
	for _, n := range ready.Networks {
		ok = ok || n == network
	}
	if !ok {
		return nil, "", fault(400, "network must be one of "+strings.Join(ready.Networks, ", "), nil)
	}
	sp, err := reg.Existing(ctx, processor.Stripe)
	depositor, isDep := sp.(processor.StablecoinDepositor)
	if err != nil || !isDep {
		return nil, "", fault(503, "Stripe is not available right now", err)
	}
	dep, err := depositor.OpenStablecoinDeposit(ctx, processor.StablecoinDepositIn{
		Amount: cents, Currency: "usd", Network: network,
		Key:      gatewayKey("deposit", subject, fmt.Sprintf("%s:%d", key, cents)),
		Desc:     desc,
		Metadata: map[string]interface{}{"hanzo_subject": subject, "hanzo_usd_cents": cents, "hanzo_org": org.Name, "org": org.Name, "user": strings.ToLower(subject)},
	})
	if err != nil {
		return nil, "", fault(502, "the payment could not be opened", err)
	}
	return dep, network, nil
}

// cancelDeposit cancels a deposit that could not be recorded, so no address is handed out
// whose money nobody could place.
func cancelDeposit(ctx context.Context, org *organization.Organization, id string) {
	if sp, err := processorsForOrg(org).Existing(ctx, processor.Stripe); err == nil {
		if c, ok := sp.(interface {
			CancelIntent(context.Context, string) error
		}); ok {
			_ = c.CancelIntent(ctx, id)
		}
	}
}

// OpenCryptoTopup opens a Stripe stablecoin deposit for a top-up. It is refused unless the
// Stripe account can take stablecoins now.
func OpenCryptoTopup(ctx context.Context, org *organization.Organization, in CryptoTopupIn) (*CryptoTopupOut, *PaymentFault) {
	if org == nil || in.Subject == "" {
		return nil, fault(401, "sign in to add funds", nil)
	}
	min, max := topupBounds()
	if in.AmountCents < min || in.AmountCents > max {
		return nil, fault(400, fmt.Sprintf("amountCents must be between %d and %d", min, max), nil)
	}
	if cerr := atCap(in.Subject); cerr != nil {
		return nil, fault(429, cerr.Error(), cerr)
	}
	key := in.IdempotencyKey
	if key == "" {
		key = windowKey(fmt.Sprintf("crypto:%d:%s", in.AmountCents, in.Network))
	}
	dep, network, f := stripeDeposit(ctx, org, in.Subject, in.AmountCents, in.Network, key, fmt.Sprintf("Top-up $%.2f USD for %s", float64(in.AmountCents)/100, in.Subject))
	if f != nil {
		return nil, f
	}
	_, polVersion, _ := ReadRoutingVersioned(ctx, org.Name)
	if perr := pendingintent.PutQuoted(dep.ID, org.Name, strings.ToLower(in.Subject), pendingintent.Topup, in.AmountCents, "usd", 0, "", polVersion, org.TestMode()); perr != nil {
		cancelDeposit(ctx, org, dep.ID)
		log.Error("RECONCILE: stablecoin intent %s could not be recorded: %v", dep.ID, perr)
		return nil, fault(503, "billing is temporarily unavailable; please retry", perr)
	}
	// A deposit confirms on chain, minutes to hours after the buyer sent it: the attempt waits.
	if berr := pendingintent.Bind(dep.ID, pendingintent.Terms{Delayed: true}); berr != nil {
		log.Warn("stablecoin intent %s: the terms were not bound: %v", dep.ID, berr)
	}
	if _, eerr := engine.EmitBillingEvent(webhookGuardDB(ctx), "topup.crypto.opened", "payment_intent", dep.ID, in.Subject,
		map[string]interface{}{"network": network, "usdCents": in.AmountCents, "org": org.Name, "policyVersion": polVersion}, nil); eerr != nil {
		log.Warn("stablecoin intent %s: the opening was not recorded: %v", dep.ID, eerr)
	}
	return &CryptoTopupOut{IntentID: dep.ID, AmountCents: in.AmountCents, Currency: "usd", UsdOnly: true, Addresses: dep.Addresses, Status: "awaiting_deposit"}, nil
}

type cryptoTopupRequest struct {
	AmountCents int64  `json:"amountCents"`
	Network     string `json:"network"`
}

// CreateCryptoTopup opens a Stripe stablecoin deposit.
//
//	POST /v1/billing/topup/crypto   { amountCents, network? }
func CreateCryptoTopup(c *zip.Ctx) error {
	org, ok := middleware.GetOrganizationOK(c)
	if !ok || org == nil {
		return jsonhttp.Fail(c, 401, "sign in to add funds", nil)
	}
	var req cryptoTopupRequest
	if err := c.Bind(&req); err != nil {
		return jsonhttp.Fail(c, 400, "invalid request body", err)
	}
	out, f := OpenCryptoTopup(c.Context(), org, CryptoTopupIn{
		Subject: userBillingKey(c), AmountCents: req.AmountCents, Network: req.Network,
		IdempotencyKey: strings.TrimSpace(c.Header("X-Idempotency-Key")),
	})
	if f != nil {
		return jsonhttp.Fail(c, f.Status, f.Message, f.Err)
	}
	return c.JSON(200, out)
}

// ---- checkout lifecycle ----

// ItemIn is the one thing a checkout sells: USD credit, or a plan's first period.
type ItemIn struct {
	Kind     string `json:"kind"` // "credit" | "plan"
	UsdCents int64  `json:"usdCents,omitempty"`
	Plan     string `json:"plan,omitempty"`
	Interval string `json:"interval,omitempty"`
}

// CheckoutView is a checkout as the agent reads it.
type CheckoutView struct {
	ID         string     `json:"id"`
	Status     string     `json:"status"`
	Currency   string     `json:"currency"`
	Items      []ItemIn   `json:"items"`
	TotalCents int64      `json:"totalCents"`
	Order      *OrderView `json:"order,omitempty"`
	// Next is what the agent does next when the status is not yet complete.
	Next *NextAction `json:"next,omitempty"`
	// Error is why the last completion was refused, with a code an agent can branch on.
	Error *AgentError       `json:"error,omitempty"`
	Links map[string]string `json:"links"`
}

// OrderView is the confirmation of a completed checkout.
type OrderView struct {
	ID             string `json:"id"`
	CheckoutID     string `json:"checkoutId"`
	Status         string `json:"status"` // "paid"
	Currency       string `json:"currency"`
	TotalCents     int64  `json:"totalCents"`
	CreditedCents  int64  `json:"creditedCents,omitempty"`
	PaymentID      string `json:"paymentId,omitempty"`
	SubscriptionID string `json:"subscriptionId,omitempty"`
	Plan           string `json:"plan,omitempty"`
	// Token is what is left on the shared payment token the subscription renews on.
	Token       *TokenRoom `json:"token,omitempty"`
	CompletedAt string     `json:"completedAt,omitempty"`
}

// NextAction is a step the agent must take for the checkout to go on.
type NextAction struct {
	Type string `json:"type"` // "authenticate" | "send_deposit"
	// authenticate: the bank's step.
	IntentID       string `json:"intentId,omitempty"`
	ClientSecret   string `json:"clientSecret,omitempty"`
	PublishableKey string `json:"publishableKey,omitempty"`
	// send_deposit: where to send the stablecoin or crypto deposit.
	Addresses      []processor.DepositAddress `json:"addresses,omitempty"`
	Message        string                     `json:"message,omitempty"`
	DepositAddress string                     `json:"depositAddress,omitempty"`
	AddressTag     string                     `json:"addressTag,omitempty"`
	Network        string                     `json:"network,omitempty"`
	Token          string                     `json:"token,omitempty"`
	ExpectedAmount string                     `json:"expectedAmount,omitempty"`
	SpotRate       string                     `json:"spotRate,omitempty"`
	SpreadBps      int                        `json:"spreadBps,omitempty"`
	Status         string                     `json:"status,omitempty"`
}

// AgentError is a refusal an agent can act on.
type AgentError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func checkoutView(s *checkoutsession.Session) *CheckoutView {
	v := &CheckoutView{ID: s.Id(), Status: s.Status, Currency: "usd", TotalCents: s.TotalCents, Links: map[string]string{
		"self": "/v1/billing/checkouts/" + s.Id(), "complete": "/v1/billing/checkouts/" + s.Id() + "/complete",
	}}
	v.Items = []ItemIn{{Kind: s.Line, UsdCents: s.UsdCents, Plan: s.Plan, Interval: s.Interval}}
	if s.Status == checkoutsession.Complete {
		v.Order = confirmationOf(s)
	}
	if s.Reason != "" && s.Status != checkoutsession.Complete {
		code, msg, _ := strings.Cut(s.Reason, ": ")
		v.Error = &AgentError{Code: code, Message: msg}
	}
	return v
}

func confirmationOf(s *checkoutsession.Session) *OrderView {
	o := &OrderView{ID: s.Id(), CheckoutID: s.Id(), Status: "paid", Currency: "usd", TotalCents: s.TotalCents,
		PaymentID: s.PaymentID, SubscriptionID: s.SubscriptionID, Plan: s.Plan, CompletedAt: s.CompletedAt.UTC().Format(time.RFC3339)}
	if s.Line == checkoutsession.Credit {
		o.CreditedCents = s.UsdCents
	}
	return o
}

// priceLine validates a line and prices it from the catalog, never from the request.
func priceLine(ctx context.Context, org *organization.Organization, host string, l ItemIn) (total int64, fail *PaymentFault) {
	switch strings.ToLower(l.Kind) {
	case checkoutsession.Credit:
		min, max := topupBounds()
		if l.UsdCents < min || l.UsdCents > max {
			return 0, fault(400, fmt.Sprintf("usdCents must be between %d and %d", min, max), nil)
		}
		return l.UsdCents, nil
	case checkoutsession.Plan:
		plans, err := ReadPlans(ctx, host, "", nil)
		if err != nil {
			return 0, fault(503, "the catalog is unavailable", err)
		}
		for _, p := range plans {
			if p.Slug != l.Plan {
				continue
			}
			if p.Price <= 0 || p.ContactSales {
				return 0, fault(422, "this plan is not sold here", nil)
			}
			if l.Interval != "" && l.Interval != "month" {
				return 0, fault(422, "agents buy the monthly price", nil)
			}
			return p.Price, nil
		}
		return 0, fault(404, "no such plan", nil)
	}
	return 0, fault(400, "kind must be credit or plan", nil)
}

type checkoutRequest struct {
	Items []ItemIn `json:"items"`
}

func newSessionID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "chk_" + hex.EncodeToString(b[:])
}

// CreateCheckout opens a checkout for one line.
func CreateCheckout(ctx context.Context, org *organization.Organization, subject, host string, items []ItemIn) (*CheckoutView, *PaymentFault) {
	if org == nil || subject == "" {
		return nil, fault(401, "sign in to check out", nil)
	}
	if len(items) != 1 {
		return nil, fault(400, "a checkout sells exactly one item", nil)
	}
	total, f := priceLine(ctx, org, host, items[0])
	if f != nil {
		return nil, f
	}
	s := new(checkoutsession.Session)
	s.SetId(newSessionID())
	s.Org, s.Subject, s.Test, s.Status = org.Name, strings.ToLower(subject), org.TestMode(), checkoutsession.Open
	s.Line, s.UsdCents, s.Plan, s.Interval, s.TotalCents = strings.ToLower(items[0].Kind), items[0].UsdCents, items[0].Plan, items[0].Interval, total
	if s.Line == checkoutsession.Plan {
		s.UsdCents = 0
	}
	if err := checkoutsession.Put(s); err != nil {
		return nil, fault(503, "billing is temporarily unavailable; please retry", err)
	}
	return checkoutView(s), nil
}

func loadSession(org *organization.Organization, subject, id string) (*checkoutsession.Session, *PaymentFault) {
	s, found, err := checkoutsession.Get(id)
	if err != nil {
		return nil, fault(503, "billing is temporarily unavailable; please retry", err)
	}
	if !found || !strings.EqualFold(s.Subject, subject) || !strings.EqualFold(s.Org, org.Name) {
		return nil, fault(404, "checkout not found", nil)
	}
	return s, nil
}

// UpdateCheckout replaces the item of a checkout that is still open.
func UpdateCheckout(ctx context.Context, org *organization.Organization, subject, host, id string, items []ItemIn) (*CheckoutView, *PaymentFault) {
	if len(items) != 1 {
		return nil, fault(400, "a checkout sells exactly one item", nil)
	}
	s, f := loadSession(org, subject, id)
	if f != nil {
		return nil, f
	}
	total, f := priceLine(ctx, org, host, items[0])
	if f != nil {
		return nil, f
	}
	got, changed, err := checkoutsession.Change(id, func(s *checkoutsession.Session) bool {
		if s.Status != checkoutsession.Open && s.Status != checkoutsession.Failed {
			return false
		}
		s.Status, s.Reason = checkoutsession.Open, ""
		s.Line, s.UsdCents, s.Plan, s.Interval, s.TotalCents = strings.ToLower(items[0].Kind), items[0].UsdCents, items[0].Plan, items[0].Interval, total
		if s.Line == checkoutsession.Plan {
			s.UsdCents = 0
		}
		return true
	})
	if err != nil {
		return nil, fault(503, "billing is temporarily unavailable; please retry", err)
	}
	if !changed {
		return nil, fault(409, "this checkout is "+s.Status+" and can no longer be changed", nil)
	}
	return checkoutView(got), nil
}

// ReadCheckout answers where a checkout is; one waiting on a deposit is settled from the
// credit when the deposit has been credited.
func ReadCheckout(ctx context.Context, org *organization.Organization, subject, id string) (*CheckoutView, *PaymentFault) {
	s, f := loadSession(org, subject, id)
	if f != nil {
		return nil, f
	}
	var nativeDep *CryptoDeposit
	if s.Status == checkoutsession.Pending && s.Intent != "" {
		if strings.HasPrefix(s.Intent, "pi_") {
			if ref, credited := creditedBy(ctx, org, s.Intent); credited {
				got, _, err := checkoutsession.Change(id, func(s *checkoutsession.Session) bool {
					if s.Status == checkoutsession.Complete {
						return false
					}
					s.Status, s.PaymentID, s.CompletedAt = checkoutsession.Complete, ref, time.Now()
					return true
				})
				if err == nil && got != nil {
					s = got
				}
			}
		} else if dep, derr := GetCryptoDeposit(ctx, org, subject, s.Intent); derr == nil {
			nativeDep = &dep
			if dep.Status == "succeeded" {
				got, _, err := checkoutsession.Change(id, func(x *checkoutsession.Session) bool {
					if x.Status == checkoutsession.Complete {
						return false
					}
					x.Status, x.PaymentID, x.SubscriptionID, x.CompletedAt = checkoutsession.Complete, dep.ID, dep.SubscriptionID, time.Now()
					return true
				})
				if err == nil && got != nil {
					s = got
				}
			}
		}
	}
	v := checkoutView(s)
	if v.Order != nil && v.Order.SubscriptionID != "" {
		v.Order.Token = subscriptionRoom(ctx, org, v.Order.SubscriptionID)
	}
	if s.Status == checkoutsession.Pending && (s.Payment == "stablecoin" || s.Payment == "crypto") {
		if nativeDep != nil {
			v.Next = nativeDepositNextAction(*nativeDep, s.TotalCents)
		} else {
			v.Next = &NextAction{Type: "send_deposit", IntentID: s.Intent, Status: "awaiting_payment", Message: "waiting for the deposit to confirm on chain"}
		}
	}
	return v, nil
}

// creditedBy says the payment intent's credit has been posted, and names the receipt.
func creditedBy(ctx context.Context, org *organization.Organization, intent string) (string, bool) {
	st, f := ReadTopupIntent(ctx, org, subjectOfIntent(intent), intent)
	if f != nil || st == nil || !st.Credited {
		return "", false
	}
	return st.PaymentID, true
}

func subjectOfIntent(intent string) string {
	p, found, _ := pendingintent.Get(intent)
	if !found {
		return ""
	}
	return p.Subject
}

// ReadOrder is the confirmation of a completed checkout.
func ReadOrder(ctx context.Context, org *organization.Organization, subject, id string) (*OrderView, *PaymentFault) {
	v, f := ReadCheckout(ctx, org, subject, id)
	if f != nil {
		return nil, f
	}
	if v.Order == nil {
		return nil, fault(404, "this checkout has no order yet", nil)
	}
	return v.Order, nil
}

// ---- completion ----
