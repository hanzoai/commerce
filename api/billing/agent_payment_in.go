package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/billing/engine"
	"hanzo.ai/commerce/checkout"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/checkoutsession"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/paymentmethod"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/payment/processor"
	types "hanzo.ai/commerce/types"
	jsonhttp "hanzo.ai/commerce/util/json/http"
)

// PaymentIn is how the agent pays: a shared payment token, or a stablecoin deposit.
type PaymentIn struct {
	Type    string `json:"type"` // "shared_payment_token" | "stablecoin"
	Token   string `json:"token,omitempty"`
	Network string `json:"network,omitempty"`
	// Quote, when set, is the checkout the caller verified before completing: the completion
	// charges that line at that total, or it is refused as checkout_changed. A checkout can be
	// changed by its buyer between the caller's check and the charge, and only a check made
	// where the checkout is taken for payment holds against that. The zero Quote checks
	// nothing. It is not part of the request body.
	Quote Quote `json:"-"`
}

// Quote is the one line of a checkout and its total, as a caller saw them.
type Quote struct {
	Kind       string // "credit" | "plan"
	UsdCents   int64  // the credit's amount; zero for a plan
	Plan       string // the plan's slug; empty for credit
	TotalCents int64
}

// holds says the session is the checkout the quote names. The zero Quote holds for any session.
func (q Quote) holds(s *checkoutsession.Session) bool {
	if q == (Quote{}) {
		return true
	}
	return strings.EqualFold(q.Kind, s.Line) && q.UsdCents == s.UsdCents && q.Plan == s.Plan && q.TotalCents == s.TotalCents
}

// CompleteOut is the result of a completion: the checkout, and the HTTP status to answer.
type CompleteOut struct {
	Status int
	View   *CheckoutView
}

// CompleteCheckout pays a checkout. The charge is bound to the checkout, the buyer and the
// idempotency key it arrived with, so completing twice is one purchase.
func CompleteCheckout(ctx context.Context, org *organization.Organization, subject, host, id, key string, pay PaymentIn) CompleteOut {
	fail := func(status int, s *checkoutsession.Session, code, msg string) CompleteOut {
		if s != nil {
			_, _, _ = checkoutsession.Change(s.Id(), func(x *checkoutsession.Session) bool {
				if x.Status == checkoutsession.Complete || x.Status == checkoutsession.Pending {
					return false
				}
				x.Status, x.Reason = checkoutsession.Failed, code+": "+msg
				return true
			})
			s.Status, s.Reason = checkoutsession.Failed, code+": "+msg
		}
		v := &CheckoutView{ID: id, Status: checkoutsession.Failed, Currency: "usd", Error: &AgentError{Code: code, Message: msg}, Links: map[string]string{}}
		if s != nil {
			v = checkoutView(s)
			v.Error = &AgentError{Code: code, Message: msg}
		}
		return CompleteOut{Status: status, View: v}
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return fail(400, nil, "idempotency_key_required", "send an Idempotency-Key header: it binds the charge to this checkout")
	}
	s, f := loadSession(org, subject, id)
	if f != nil {
		return fail(f.Status, nil, "not_found", f.Message)
	}
	// A completed checkout answers the same order to the same key and refuses another.
	if s.Status == checkoutsession.Complete || s.Status == checkoutsession.Pending {
		if s.Key == key {
			v, _ := ReadCheckout(ctx, org, subject, id)
			if v != nil && v.Status == checkoutsession.Complete {
				return CompleteOut{Status: 200, View: v}
			}
			if v != nil {
				return CompleteOut{Status: 202, View: v}
			}
		}
		return fail(409, s, "already_completed", "this checkout was completed under another idempotency key")
	}

	// Take the checkout: one completion at a time wins it, and only if it is still the
	// checkout the caller quoted.
	var changed bool
	taken, won, err := checkoutsession.Change(id, func(x *checkoutsession.Session) bool {
		changed = false
		if x.Status != checkoutsession.Open && x.Status != checkoutsession.Failed {
			return false
		}
		if !pay.Quote.holds(x) {
			changed = true
			return false
		}
		x.Status, x.Key, x.Payment, x.Reason = checkoutsession.Pending, key, strings.ToLower(pay.Type), ""
		return true
	})
	if err != nil {
		return fail(503, nil, "unavailable", "billing is temporarily unavailable; please retry")
	}
	if changed {
		return fail(409, s, "checkout_changed", "this checkout is no longer the one that was quoted; read it again")
	}
	if !won {
		return fail(409, s, "in_progress", "this checkout is being completed")
	}
	s = taken
	release := func(status int, code, msg string) CompleteOut {
		_, _, _ = checkoutsession.Change(id, func(x *checkoutsession.Session) bool {
			x.Status, x.Reason = checkoutsession.Failed, code+": "+msg
			return true
		})
		s.Status, s.Reason = checkoutsession.Failed, code+": "+msg
		v := checkoutView(s)
		v.Error = &AgentError{Code: code, Message: msg}
		return CompleteOut{Status: status, View: v}
	}

	switch strings.ToLower(pay.Type) {
	case "stablecoin", "crypto":
		payType := strings.ToLower(pay.Type)
		// Use Stripe stablecoins only when explicitly enabled and selected as the stablecoin rail.
		useStripe := false
		if payType == "stablecoin" && strings.TrimSpace(pay.Token) == "" && !processor.DisabledByPolicy(processor.Stripe) {
			if pol, perr := ReadRouting(ctx, org.Name); perr == nil && pol.StripeCrypto() && stripeStablecoins(ctx, processorsForOrg(org)).On {
				useStripe = true
			}
		}
		if useStripe {
			if s.Line == checkoutsession.Plan {
				return completePlanByDeposit(ctx, org, subject, s, key, pay.Network, release)
			}
			out, f := OpenCryptoTopup(ctx, org, CryptoTopupIn{Subject: subject, AmountCents: s.UsdCents, Network: pay.Network, IdempotencyKey: "checkout:" + id + ":" + key})
			if f != nil {
				return release(f.Status, "stablecoin_unavailable", f.Message)
			}
			got, _, _ := checkoutsession.Change(id, func(x *checkoutsession.Session) bool { x.Intent = out.IntentID; return true })
			if got != nil {
				s = got
			}
			v := checkoutView(s)
			v.Next = &NextAction{Type: "send_deposit", IntentID: out.IntentID, Status: "awaiting_payment", Addresses: out.Addresses, Message: "send USD stablecoin to an address; the checkout completes when the deposit confirms"}
			return CompleteOut{Status: 202, View: v}
		}
		return completeByNativeCryptoDeposit(ctx, org, subject, s, payType, pay.Network, pay.Token, release)

	case "shared_payment_token":
		return completeWithToken(ctx, org, subject, s, key, pay.Token, release)
	}
	return release(400, "payment_type_unknown", "payment.type must be shared_payment_token or stablecoin")
}

// readGrant retrieves the token the buyer granted and validates it for a charge of cents:
// it must be this seller's, in this mode, live, in dollars, unexpired and within its limit.
// recurring additionally requires an interval, for a token that will renew a subscription.
func readGrant(ctx context.Context, org *organization.Organization, token string, cents int64, recurring bool) (*processor.Grant, *AgentError) {
	token = strings.TrimSpace(token)
	if !strings.HasPrefix(token, "spt_") {
		return nil, &AgentError{"token_invalid", "payment.token must be a shared payment token (spt_...)"}
	}
	sp, err := processorsForOrg(org).Existing(context.WithoutCancel(ctx), processor.Stripe)
	gr, ok := sp.(processor.GrantReader)
	if err != nil || !ok {
		return nil, &AgentError{"payments_unavailable", "shared payment tokens cannot be accepted right now"}
	}
	g, err := gr.Grant(ctx, token)
	if err != nil {
		// Stripe answers a token that is not granted to this seller as not found.
		return nil, &AgentError{"token_wrong_merchant", "this token was not granted to this seller"}
	}
	if g.Test != org.TestMode() {
		return nil, &AgentError{"token_wrong_mode", "this token is for the other mode (test or live)"}
	}
	if code, why := processor.GrantRefusal(g, cents, "usd", recurring, time.Now()); why != "" {
		return g, &AgentError{code, why}
	}
	return g, nil
}

func completeWithToken(ctx context.Context, org *organization.Organization, subject string, s *checkoutsession.Session, key, token string,
	release func(int, string, string) CompleteOut) CompleteOut {
	id := s.Id()
	plan := s.Line == checkoutsession.Plan
	g, aerr := readGrant(ctx, org, token, s.TotalCents, plan)
	if aerr != nil && !(plan && aerr.Code == "token_not_recurring") {
		return release(402, aerr.Code, aerr.Message)
	}
	// A plan paid with a token that is not recurring is bought for its first period only: the
	// token is not kept, and the subscription announces the renewal action when it falls due.
	recurring := g != nil && g.RecurringInterval != ""
	bound := "checkout:" + id + ":" + key
	done := func(paymentID, subscriptionID string) CompleteOut {
		got, _, _ := checkoutsession.Change(id, func(x *checkoutsession.Session) bool {
			x.Status, x.PaymentID, x.SubscriptionID, x.CompletedAt, x.Reason = checkoutsession.Complete, paymentID, subscriptionID, time.Now(), ""
			return true
		})
		if got != nil {
			s = got
		}
		return CompleteOut{Status: 200, View: checkoutView(s)}
	}

	if !plan {
		out, f := TakePayment(ctx, org, TakePaymentIn{SourceID: token, AmountCents: s.UsdCents, Currency: "usd", Subject: subject, Provider: "stripe", IdempotencyKey: bound})
		if f != nil {
			return refusedPayment(release, f)
		}
		return done(out.TransactionID, "")
	}

	// A subscription: the token becomes the subscription's payment method, which the first
	// period and every renewal charge; a token without a recurring interval is dropped after
	// the first period.
	db := datastore.New(org.Namespaced(ctx))
	pm, err := tokenMethod(db, subject, token, g)
	if err != nil {
		return release(503, "unavailable", "billing is temporarily unavailable; please retry")
	}
	sale, err := Subscribe(ctx, org, SubscribeIn{
		MethodID: pm.Id(), PlanID: s.Plan, Subject: subject, Provider: string(processor.Stripe),
		IdempotencyKey: bound, Interval: types.Interval(""),
		// The first charge is the total the checkout quoted, or no charge.
		ExpectedCents: s.TotalCents,
	})
	if err != nil {
		_ = pm.Delete()
		return releaseSale(release, err)
	}
	if !recurring {
		dropToken(db, sale.SubscriptionID, pm)
	}
	return done(sale.InvoiceID, sale.SubscriptionID)
}

// tokenMethod stores a shared payment token as a payment method of its subject, with the
// limits it was read with.
func tokenMethod(db *datastore.Datastore, subject, token string, g *processor.Grant) (*paymentmethod.PaymentMethod, error) {
	pm := paymentmethod.New(db)
	pm.CustomerId, pm.UserId = subject, subject
	pm.Type, pm.ProviderRef, pm.ProviderType = agentToken, token, string(processor.Stripe)
	pm.Name = "Agent payment token"
	pm.Metadata = map[string]interface{}{"customerId": subject, "recurringInterval": g.RecurringInterval, "maxAmount": g.MaxAmount, "expiresAt": g.ExpiresAt}
	if g.Last4 != "" {
		pm.Card = &paymentmethod.CardDetails{Brand: g.Brand, Last4: g.Last4, Country: g.Country}
	}
	return pm, pm.Create()
}

// dropToken removes a one-time token from a subscription it paid the first period of, so it
// can never be offered for a renewal.
func dropToken(db *datastore.Datastore, subscriptionID string, pm *paymentmethod.PaymentMethod) {
	sub := subscription.New(db)
	if err := sub.GetById(subscriptionID); err == nil && sub.DefaultPaymentMethod == pm.Id() {
		sub.DefaultPaymentMethod = ""
		if err := sub.Update(); err != nil {
			log.Error("RECONCILE: subscription %s still holds a one-time token: %v", subscriptionID, err)
		}
	}
	if err := pm.Delete(); err != nil {
		log.Warn("a one-time token's payment method %s was not removed: %v", pm.Id(), err)
	}
}

type authRequiredBody struct {
	Code         string `json:"code"`
	ID           string `json:"id"`
	ClientSecret string `json:"clientSecret"`
	Message      string `json:"message"`
}

// refusedPayment maps a payment fault to a typed refusal: a bank's authentication step is
// authentication_required with what to do next, never a fake success.
func refusedPayment(release func(int, string, string) CompleteOut, f *PaymentFault) CompleteOut {
	var ar authRequiredBody
	if json.Unmarshal([]byte(f.Message), &ar) == nil && ar.Code == "authentication_required" {
		out := release(402, "authentication_required", firstNonEmpty(ar.Message, "the card's bank requires authentication"))
		out.View.Next = &NextAction{Type: "authenticate", IntentID: ar.ID, ClientSecret: ar.ClientSecret}
		return out
	}
	var pe *processor.PaymentError
	if errors.As(f.Err, &pe) && strings.HasPrefix(pe.Code, "token_") {
		return release(402, pe.Code, pe.Message)
	}
	switch f.Status {
	case 402:
		return release(402, "declined", f.Message)
	case 409:
		return release(409, "in_progress", f.Message)
	}
	return release(f.Status, "payment_failed", f.Message)
}

func releaseSale(release func(int, string, string) CompleteOut, err error) CompleteOut {
	var moved *Refusal
	if errors.As(err, &moved) && moved.Code == "price_changed" {
		// The catalog moved after the quote: nothing was charged, and updating the checkout
		// quotes the price now.
		return release(409, "price_changed", err.Error())
	}
	var pe *processor.PaymentError
	if errors.As(err, &pe) && strings.HasPrefix(pe.Code, "token_") {
		return release(402, pe.Code, pe.Message)
	}
	switch {
	case IsSaleDeclined(err):
		return release(402, "declined", err.Error())
	case IsSaleConflict(err):
		return release(409, "in_progress", err.Error())
	case IsSaleNotFound(err):
		return release(404, "not_found", err.Error())
	}
	return release(422, "sale_refused", err.Error())
}

// ---- renewal: the action that lets an agent keep a subscription ----

// announceTokenRenewal tells an agent a renewal on its token could not be taken, with a code
// to branch on and the path to supply a fresh token that covers it.
func announceTokenRenewal(ctx context.Context, sub *subscription.Subscription, inv invoiceRef, code, why string) {
	if _, err := engine.EmitBillingEvent(webhookGuardDB(ctx), "renewal.action_required", "subscription", sub.Id(), sub.UserId,
		map[string]interface{}{"invoiceId": inv.ID, "subscriptionId": sub.Id(), "code": code, "reason": why,
			"action": map[string]interface{}{"type": "supply_token", "method": "POST", "path": "/v1/billing/invoices/" + inv.ID + "/agent-token",
				"requires": map[string]interface{}{"recurringInterval": "month", "minMaxAmountCents": inv.Cents}}}, nil); err != nil {
		log.Error("renewal %s: the action required was not announced: %v", inv.ID, err)
	}
}

// invoiceRef is the invoice a renewal event names.
type invoiceRef struct {
	ID    string
	Cents int64
}

// tokenCode is the typed code of a charge refused for its token, "" for any other failure.
func tokenCode(res *processor.PaymentResult, err error) (code, why string) {
	var pe *processor.PaymentError
	if errors.As(err, &pe) && strings.HasPrefix(pe.Code, "token_") {
		return pe.Code, pe.Message
	}
	if res != nil && res.Error != nil && errors.As(res.Error, &pe) && strings.HasPrefix(pe.Code, "token_") {
		return pe.Code, pe.Message
	}
	return "", ""
}

type agentTokenRequest struct {
	Token string `json:"token"`
}

// PayInvoiceWithToken supplies a fresh shared payment token for a past-due invoice: it
// becomes the subscription's payment method when it carries a recurring interval covering
// the renewal, and the invoice is charged on it now.
func PayInvoiceWithToken(ctx context.Context, org *organization.Organization, subject, invoiceID, token string) (*AgentPayment, *PaymentFault) {
	inv, db, f := loadInvoice(ctx, org, invoiceID)
	if f != nil {
		return nil, f
	}
	if !strings.EqualFold(inv.UserId, subject) {
		return nil, fault(404, "invoice not found", nil)
	}
	owed := inv.AmountDue
	g, aerr := readGrant(ctx, org, token, owed, true)
	if aerr != nil {
		return &AgentPayment{Status: "declined", Error: aerr}, nil
	}
	if inv.SubscriptionId == "" {
		return nil, fault(422, "this invoice has no subscription to renew", nil)
	}
	pm, err := tokenMethod(db, subject, token, g)
	if err != nil {
		return nil, fault(503, "billing is temporarily unavailable; please retry", err)
	}
	sub := subscription.New(db)
	if err := sub.GetById(inv.SubscriptionId); err != nil {
		_ = pm.Delete()
		return nil, fault(404, "subscription not found", err)
	}
	prev := sub.DefaultPaymentMethod
	sub.DefaultPaymentMethod = pm.Id()
	if err := sub.Update(); err != nil {
		_ = pm.Delete()
		return nil, fault(503, "billing is temporarily unavailable; please retry", err)
	}
	pay, pf := PayInvoiceNow(ctx, org, invoiceID, nil)
	if pf != nil {
		return nil, pf
	}
	if pay.Status != PayPaid {
		// The token did not pay: the subscription keeps the method it had.
		sub.DefaultPaymentMethod = prev
		_ = sub.Update()
		_ = pm.Delete()
		code, msg := "declined", pay.Reason
		if pay.Status == PayAuthentication {
			code, msg = "authentication_required", "the card's bank requires authentication"
		}
		return &AgentPayment{Status: pay.Status, Error: &AgentError{code, msg}, Invoice: pay.Invoice}, nil
	}
	return &AgentPayment{Status: PayPaid, Invoice: pay.Invoice}, nil
}

// AgentPayment is the result of paying an invoice with a token.
type AgentPayment struct {
	Status  string       `json:"status"`
	Error   *AgentError  `json:"error,omitempty"`
	Invoice *InvoiceView `json:"invoice,omitempty"`
}

// ---- handlers ----

func agentCaller(c *zip.Ctx) (*organization.Organization, string, bool) {
	org, ok := middleware.GetOrganizationOK(c)
	if !ok || org == nil {
		return nil, "", false
	}
	return org, userBillingKey(c), true
}

// CreateAgentCheckout opens a checkout.
//
//	POST /v1/billing/checkouts   { items: [{ kind, usdCents | plan }] }
func CreateAgentCheckout(c *zip.Ctx) error {
	org, subject, ok := agentCaller(c)
	if !ok {
		return jsonhttp.Fail(c, 401, "sign in to check out", nil)
	}
	var req checkoutRequest
	if err := c.Bind(&req); err != nil {
		return jsonhttp.Fail(c, 400, "invalid request body", err)
	}
	v, f := CreateCheckout(c.Context(), org, subject, checkout.RequestHost(c), req.Items)
	if f != nil {
		return jsonhttp.Fail(c, f.Status, f.Message, f.Err)
	}
	return c.JSON(http.StatusCreated, v)
}

// GetAgentCheckout reads a checkout.
//
//	GET /v1/billing/checkouts/:id
func GetAgentCheckout(c *zip.Ctx) error {
	org, subject, ok := agentCaller(c)
	if !ok {
		return jsonhttp.Fail(c, 401, "sign in to check out", nil)
	}
	v, f := ReadCheckout(c.Context(), org, subject, c.Param("id"))
	if f != nil {
		return jsonhttp.Fail(c, f.Status, f.Message, f.Err)
	}
	return c.JSON(200, v)
}

// UpdateAgentCheckout changes the item of an open checkout.
//
//	PATCH /v1/billing/checkouts/:id   { items: [...] }
func UpdateAgentCheckout(c *zip.Ctx) error {
	org, subject, ok := agentCaller(c)
	if !ok {
		return jsonhttp.Fail(c, 401, "sign in to check out", nil)
	}
	var req checkoutRequest
	if err := c.Bind(&req); err != nil {
		return jsonhttp.Fail(c, 400, "invalid request body", err)
	}
	v, f := UpdateCheckout(c.Context(), org, subject, checkout.RequestHost(c), c.Param("id"), req.Items)
	if f != nil {
		return jsonhttp.Fail(c, f.Status, f.Message, f.Err)
	}
	return c.JSON(200, v)
}

type completeRequest struct {
	Payment PaymentIn `json:"payment"`
}

// CompleteAgentCheckout pays a checkout.
//
//	POST /v1/billing/checkouts/:id/complete   { payment: { type, token | network } }   Idempotency-Key
func CompleteAgentCheckout(c *zip.Ctx) error {
	org, subject, ok := agentCaller(c)
	if !ok {
		return jsonhttp.Fail(c, 401, "sign in to check out", nil)
	}
	var req completeRequest
	if err := c.Bind(&req); err != nil {
		return jsonhttp.Fail(c, 400, "invalid request body", err)
	}
	key := firstNonEmpty(c.Header("Idempotency-Key"), c.Header("X-Idempotency-Key"))
	out := CompleteCheckout(c.Context(), org, subject, checkout.RequestHost(c), c.Param("id"), key, req.Payment)
	return c.JSON(out.Status, out.View)
}

// GetAgentOrder confirms a completed checkout.
//
//	GET /v1/billing/orders/:id
func GetAgentOrder(c *zip.Ctx) error {
	org, subject, ok := agentCaller(c)
	if !ok {
		return jsonhttp.Fail(c, 401, "sign in to check out", nil)
	}
	o, f := ReadOrder(c.Context(), org, subject, c.Param("id"))
	if f != nil {
		return jsonhttp.Fail(c, f.Status, f.Message, f.Err)
	}
	return c.JSON(200, o)
}

// SupplyAgentTokenAhead replaces the token a subscription renews on before a renewal is due.
//
//	POST /v1/billing/subscriptions/:id/agent-token   { token }
func SupplyAgentTokenAhead(c *zip.Ctx) error {
	org, subject, ok := agentCaller(c)
	if !ok {
		return jsonhttp.Fail(c, 401, "sign in to check out", nil)
	}
	var req agentTokenRequest
	if err := c.Bind(&req); err != nil {
		return jsonhttp.Fail(c, 400, "invalid request body", err)
	}
	room, aerr, f := SupplySubscriptionToken(c.Context(), org, subject, c.Param("id"), req.Token)
	switch {
	case f != nil:
		return jsonhttp.Fail(c, f.Status, f.Message, f.Err)
	case aerr != nil:
		return c.JSON(402, map[string]any{"status": "declined", "error": aerr})
	}
	return c.JSON(200, map[string]any{"status": "ok", "token": room})
}

// SupplyAgentToken pays a past-due renewal with a fresh token.
//
//	POST /v1/billing/invoices/:id/agent-token   { token }
func SupplyAgentToken(c *zip.Ctx) error {
	org, subject, ok := agentCaller(c)
	if !ok {
		return jsonhttp.Fail(c, 401, "sign in to check out", nil)
	}
	var req agentTokenRequest
	if err := c.Bind(&req); err != nil {
		return jsonhttp.Fail(c, 400, "invalid request body", err)
	}
	out, f := PayInvoiceWithToken(c.Context(), org, subject, c.Param("id"), req.Token)
	if f != nil {
		return jsonhttp.Fail(c, f.Status, f.Message, f.Err)
	}
	status := 200
	if out.Status != PayPaid {
		status = 402
	}
	return c.JSON(status, out)
}

func defaultNativeTokenForNetwork(network string) string {
	switch strings.ToLower(strings.TrimSpace(network)) {
	case "bitcoin":
		return "btc"
	case "ethereum", "base", "arbitrum", "optimism":
		return "eth"
	case "polygon":
		return "pol"
	case "avalanche":
		return "avax"
	case "solana":
		return "sol"
	case "xrpl":
		return "xrp"
	case "ton":
		return "ton"
	case "bsc":
		return "bnb"
	case "litecoin":
		return "ltc"
	case "dogecoin":
		return "doge"
	case "cardano":
		return "ada"
	case "sui":
		return "sui"
	case "polkadot":
		return "dot"
	case "cosmos":
		return "atom"
	case "stellar":
		return "xlm"
	case "bitcoincash":
		return "bch"
	case "tron":
		return "trx"
	case "hedera":
		return "hbar"
	default:
		return "usdc"
	}
}

func nativeDepositNextAction(dep CryptoDeposit, totalCents int64) *NextAction {
	expected := dep.ExpectedAmount
	if expected == "" && isStableCryptoToken(dep.Token) && totalCents > 0 {
		expected = fmt.Sprintf("%d.%02d", totalCents/100, totalCents%100)
	}
	msg := fmt.Sprintf("send %s on %s to %s; the checkout completes when the deposit confirms",
		strings.ToUpper(dep.Token), dep.Chain, dep.DepositAddress)
	if expected != "" {
		msg = fmt.Sprintf("send %s %s on %s to %s; the checkout completes when the deposit confirms",
			expected, strings.ToUpper(dep.Token), dep.Chain, dep.DepositAddress)
	}
	return &NextAction{
		Type:           "send_deposit",
		IntentID:       dep.ID,
		Status:         "awaiting_payment",
		DepositAddress: dep.DepositAddress,
		AddressTag:     dep.AddressTag,
		Network:        dep.Chain,
		Token:          dep.Token,
		ExpectedAmount: expected,
		SpotRate:       dep.SpotRate,
		SpreadBps:      dep.SpreadBps,
		Addresses: []processor.DepositAddress{{
			Network: dep.Chain,
			Address: dep.DepositAddress,
			Tokens:  []processor.DepositToken{{Currency: dep.Token}},
		}},
		Message: msg,
	}
}

func completeByNativeCryptoDeposit(
	ctx context.Context,
	org *organization.Organization,
	subject string,
	s *checkoutsession.Session,
	payType, network, token string,
	release func(int, string, string) CompleteOut,
) CompleteOut {
	if cerr := atCap(subject); cerr != nil {
		return release(429, "too_many_payments", cerr.Error())
	}
	network = strings.ToLower(strings.TrimSpace(network))
	token = strings.ToLower(strings.TrimSpace(token))
	if payType == "stablecoin" {
		if network == "" {
			network = "base"
		}
		if token == "" {
			token = "usdc"
		}
	} else {
		if network == "" {
			network = "bitcoin"
		}
		if token == "" {
			token = defaultNativeTokenForNetwork(network)
		}
	}

	var dep CryptoDeposit
	var err error
	if s.Line == checkoutsession.Plan {
		dep, err = CreateCryptoDepositForPlan(ctx, org, subject, network, token, s.TotalCents, CryptoPlanIn{
			PlanID:   s.Plan,
			Interval: types.Interval(s.Interval),
		})
	} else {
		dep, err = CreateCryptoDeposit(ctx, org, subject, network, token, s.UsdCents)
	}
	if err != nil {
		if IsDepositUnsupported(err) {
			return release(400, "unsupported_asset", err.Error())
		}
		code := "crypto_unavailable"
		if payType == "stablecoin" {
			code = "stablecoin_unavailable"
		}
		return release(503, code, err.Error())
	}

	got, _, _ := checkoutsession.Change(s.Id(), func(x *checkoutsession.Session) bool {
		x.Intent = dep.ID
		return true
	})
	if got != nil {
		s = got
	}
	v := checkoutView(s)
	v.Next = nativeDepositNextAction(dep, s.TotalCents)
	return CompleteOut{Status: 202, View: v}
}
