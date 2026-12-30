// Package stripe implements the Stripe payment processor for Commerce.
// Uses the Stripe REST API directly (no SDK dependency), consistent with
// other provider implementations in this codebase.
package stripe

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"hanzo.ai/money"

	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment/processor"
)

const (
	baseURL        = "https://api.stripe.com/v1"
	defaultTimeout = 30 * time.Second
	apiVersion     = "2024-12-18.acacia"
)

// Config holds Stripe API credentials and optional transport overrides
// (used for sandbox/local HTTP servers).
type Config struct {
	SecretKey      string
	PublishableKey string
	WebhookSecret  string
	BaseURL        string
	HTTPClient     *http.Client
}

// Provider implements PaymentProcessor, SubscriptionProcessor, and CustomerProcessor.
type Provider struct {
	*processor.BaseProcessor
	crypto         cryptoCache
	keys           sync.RWMutex // guards the three below, which the policy's account changes
	secretKey      string
	publishableKey string
	webhookSecret  string
	baseURL        string
	client         *http.Client
}

// NewProvider creates a configured Stripe provider instance.
func NewProvider(cfg Config) *Provider {
	cl := cfg.HTTPClient
	if cl == nil {
		cl = &http.Client{Timeout: defaultTimeout}
	}
	p := &Provider{
		BaseProcessor:  processor.NewBaseProcessor(processor.Stripe, supportedCurrencies()),
		secretKey:      cfg.SecretKey,
		publishableKey: cfg.PublishableKey,
		webhookSecret:  cfg.WebhookSecret,
		baseURL:        strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/"),
		client:         cl,
	}
	if cfg.SecretKey != "" {
		p.SetConfigured(true)
	}
	return p
}

func (p *Provider) apiBase() string {
	if p.baseURL != "" {
		return p.baseURL
	}
	return baseURL
}

// init registers the deployment's Stripe provider unconfigured: its keys come from the
// routing policy's stripe account (Reconfigure), at runtime, never from the environment.
func init() {
	processor.Register(&Provider{
		BaseProcessor: processor.NewBaseProcessor(processor.Stripe, supportedCurrencies()),
		client:        &http.Client{Timeout: defaultTimeout},
	})
}

// Reconfigure reads the "live" stripe account: the secret key, the publishable key and the
// webhook secret. No account, or a key that is not a live key, leaves it unconfigured.
func (p *Provider) Reconfigure() {
	creds := Deployment(false)
	hook := strings.TrimSpace(processor.AccountOf(processor.Stripe, "live").Secret("webhook"))
	p.keys.Lock()
	p.secretKey, p.publishableKey, p.webhookSecret = creds.SecretKey, creds.PublishableKey, hook
	p.keys.Unlock()
	p.SetConfigured(creds.SecretKey != "")
}

// Presentment is the currencies this deployment's Stripe account can charge in, as
// Stripe states them for the account's country (GET /v1/country_specs/US,
// supported_payment_currencies; the list is documented at
// https://docs.stripe.com/currencies#presentment-currencies). Amounts follow
// https://docs.stripe.com/currencies#minor-units: zero-decimal currencies count whole
// units, three-decimal ones end in 0, ISK and UGX are stated in hundredths with the
// fraction 00. Stripe documents bhd, jod, kwd, omr and tnd for accounts elsewhere; a US
// account cannot present them, so they are not listed here.
var Presentment = []currency.Type{
	"aed", "afn", "all", "amd", "ang", "aoa", "ars", "aud", "awg", "azn", "bam", "bbd",
	"bdt", "bif", "bmd", "bnd", "bob", "brl", "bsd", "bwp", "byn", "bzd", "cad", "cdf",
	"chf", "clp", "cny", "cop", "crc", "cve", "czk", "djf", "dkk", "dop", "dzd", "egp",
	"etb", "eur", "fjd", "fkp", "gbp", "gel", "gip", "gmd", "gnf", "gtq", "gyd", "hkd",
	"hnl", "htg", "huf", "idr", "ils", "inr", "isk", "jmd", "jpy", "kes", "kgs", "khr",
	"kmf", "krw", "kyd", "kzt", "lak", "lbp", "lkr", "lrd", "lsl", "mad", "mdl", "mga",
	"mkd", "mmk", "mnt", "mop", "mur", "mvr", "mwk", "mxn", "myr", "mzn", "nad", "ngn",
	"nio", "nok", "npr", "nzd", "pab", "pen", "pgk", "php", "pkr", "pln", "pyg", "qar",
	"ron", "rsd", "rub", "rwf", "sar", "sbd", "scr", "sek", "sgd", "shp", "sle", "sos",
	"srd", "std", "szl", "thb", "tjs", "top", "try", "ttd", "twd", "tzs", "uah", "ugx",
	"usd", "uyu", "uzs", "vnd", "vuv", "wst", "xaf", "xcd", "xcg", "xof", "xpf", "yer",
	"zar", "zmw",
}

func supportedCurrencies() []currency.Type {
	return Presentment
}

// Type returns the processor type.
func (p *Provider) Type() processor.ProcessorType {
	return processor.Stripe
}

// IsAvailable checks if the processor is configured.
func (p *Provider) IsAvailable(ctx context.Context) bool {
	return p.key() != ""
}

// SupportedCurrencies returns currencies this processor supports.
func (p *Provider) SupportedCurrencies() []currency.Type {
	return supportedCurrencies()
}

// ---------------------------------------------------------------------------
// PaymentProcessor
// ---------------------------------------------------------------------------

// Charge creates a PaymentIntent and confirms it immediately, with redirects off.
//
// req.Token is a PaymentMethod ("pm_…", a card the browser's Stripe.js minted or
// one on file with req.CustomerID), or a PaymentIntent ("pi_…") the buyer already
// authenticated in the browser: the intent is then COMPLETED, not created — see
// completeIntent. req.Options["offSession"] marks a charge made without the buyer
// present (a renewal, an auto-reload).
//
// A card that needs its bank's authentication moves no money and is not a paid
// charge: the result is failed, with an *processor.ActionRequired carrying what
// the browser needs to run the step.
func (p *Provider) Charge(ctx context.Context, req processor.PaymentRequest) (*processor.PaymentResult, error) {
	if err := processor.ValidateRequest(req); err != nil {
		return nil, err
	}
	if strings.HasPrefix(req.Token, "pi_") {
		return p.completeIntent(ctx, req)
	}
	var pm stripePaymentMethod
	if strings.HasPrefix(req.Token, "pm_") {
		if err := p.get(ctx, "/payment_methods/"+url.PathEscape(req.Token), nil, &pm); err != nil {
			return &processor.PaymentResult{Success: false, ErrorMessage: err.Error(), Error: err}, err
		}
		card := pm.card()
		if processor.Sanctioned(card.Country) {
			return &processor.PaymentResult{Success: false, ErrorMessage: errSanctioned.Error(), Error: errSanctioned}, errSanctioned
		}
	}

	if isToken(req.Token) {
		return p.chargeToken(ctx, req)
	}

	params := url.Values{}
	params.Set("amount", strconv.FormatInt(int64(req.Amount), 10))
	params.Set("currency", strings.ToLower(string(req.Currency)))
	params.Set("confirm", "true")

	if req.Token != "" {
		params.Set("payment_method", req.Token)
	}
	if req.CustomerID != "" {
		params.Set("customer", req.CustomerID)
	}
	off, _ := req.Options["offSession"].(bool)
	save, _ := req.Options["saveForOffSession"].(bool)
	if pm.Type == "cashapp" || pm.Type == "us_bank_account" {
		params.Set("payment_method_types[0]", pm.Type)
		if off || (pm.Customer != "" && pm.Customer == req.CustomerID) {
			params.Set("off_session", "true")
		} else {
			params.Set("return_url", "https://hanzo.ai/pay/return")
			if save {
				params.Set("mandate_data[customer_acceptance][type]", "online")
				params.Set("mandate_data[customer_acceptance][online][ip_address]", "0.0.0.0")
				params.Set("mandate_data[customer_acceptance][online][user_agent]", "hanzo-pay")
			}
		}
	} else {
		params.Set("automatic_payment_methods[enabled]", "true")
		params.Set("automatic_payment_methods[allow_redirects]", "never")
		if off {
			params.Set("off_session", "true")
		}
	}
	if req.Description != "" {
		params.Set("description", req.Description)
	}
	if e := strings.TrimSpace(req.ReceiptEmail); e != "" {
		params.Set("receipt_email", e)
	}
	params.Set("statement_descriptor_suffix", processor.StatementSuffix)
	if save, _ := req.Options["saveForOffSession"].(bool); save {
		params.Set("setup_future_usage", "off_session")
	}
	if req.OrderID != "" {
		params.Set("metadata[order_id]", req.OrderID)
	}
	for k, v := range req.Metadata {
		params.Set("metadata["+k+"]", fmt.Sprintf("%v", v))
	}

	var pi paymentIntent
	post := func() error { return p.postKey(ctx, "/payment_intents", params, req.IdempotencyKey, &pi) }
	if q, _ := req.Options["quoteId"].(string); q != "" {
		// The charge is bound to the rate the buyer was quoted for it.
		params.Set("fx_quote", q)
		post = func() error {
			return p.postVersion(ctx, "/payment_intents", params, req.IdempotencyKey, fxVersion, &pi)
		}
	}
	if err := post(); err != nil {
		// A card Stripe refuses for authentication carries the intent that waits
		// for it; that is the buyer's step, not a decline.
		if pe := intentOf(err); pe != nil && pe.Status == "requires_action" {
			return actionRequired(pe)
		}
		return &processor.PaymentResult{
			Success:      false,
			ErrorMessage: err.Error(),
			Error:        err,
		}, err
	}
	return resultOf(&pi)
}

// completeIntent finishes a PaymentIntent the buyer authenticated in the browser
// (Stripe.js handleNextAction / confirmCardPayment). It takes nothing: it reads
// the intent and says whether it SUCCEEDED, for the amount, currency and buyer
// this request names — an intent is a bearer token for its own payment, so one
// made for another amount or another buyer is refused.
func (p *Provider) completeIntent(ctx context.Context, req processor.PaymentRequest) (*processor.PaymentResult, error) {
	var pi paymentIntent
	if err := p.get(ctx, "/payment_intents/"+url.PathEscape(req.Token), nil, &pi); err != nil {
		return &processor.PaymentResult{Success: false, ErrorMessage: err.Error(), Error: err}, err
	}
	if pi.PaymentMethod != "" {
		card, err := p.card(ctx, pi.PaymentMethod)
		if err != nil {
			return &processor.PaymentResult{Success: false, ErrorMessage: err.Error(), Error: err}, err
		}
		if processor.Sanctioned(card.Country) {
			return &processor.PaymentResult{Success: false, ErrorMessage: errSanctioned.Error(), Error: errSanctioned}, errSanctioned
		}
	}
	// A payment already refunded, in whole or part, is not money in hand.
	if pi.LatestCharge != "" {
		ok, err := p.ChargeSound(ctx, pi.LatestCharge, pi.Amount)
		if err != nil {
			return &processor.PaymentResult{Success: false, ErrorMessage: err.Error(), Error: err}, err
		}
		if !ok {
			return failed(&pi, "this payment was refunded, disputed or not received in full")
		}
	}
	switch {
	case pi.Amount != int64(req.Amount) || !strings.EqualFold(pi.Currency, string(req.Currency)):
		return failed(&pi, "this payment was made for a different amount")
	case pi.AmountReceived > 0 && pi.AmountReceived < int64(req.Amount):
		return failed(&pi, "this payment was not received in full")
	case req.Metadata != nil && fmt.Sprint(pi.Metadata["hanzo_subject"]) != fmt.Sprint(req.Metadata["hanzo_subject"]):
		return failed(&pi, "this payment was made for a different account")
	}
	if req.Metadata != nil {
		if wantCart, _ := req.Metadata["cart_id"].(string); wantCart != "" {
			gotCart, _ := pi.Metadata["cart_id"].(string)
			gotOrder, _ := pi.Metadata["order_id"].(string)
			if gotCart != wantCart && (req.OrderID == "" || gotOrder != req.OrderID) {
				return failed(&pi, "this payment was made for a different cart")
			}
		}
		if wantOrg, _ := req.Metadata["org"].(string); wantOrg != "" {
			if gotOrg, _ := pi.Metadata["org"].(string); gotOrg != "" && gotOrg != wantOrg {
				return failed(&pi, "this payment was made for a different store")
			}
		}
	}
	return resultOf(&pi)
}

// resultOf is a PaymentIntent as a charge result: paid only when it SUCCEEDED.
func resultOf(pi *paymentIntent) (*processor.PaymentResult, error) {
	switch pi.Status {
	case "succeeded":
		return &processor.PaymentResult{
			Success:       true,
			TransactionID: pi.ID,
			ProcessorRef:  pi.LatestCharge,
			Status:        pi.Status,
			Metadata:      map[string]interface{}{"livemode": pi.Livemode},
		}, nil
	case "requires_action":
		return actionRequired(pi)
	case "requires_capture":
		err := &processor.AwaitingCapture{ID: pi.ID}
		return &processor.PaymentResult{TransactionID: pi.ID, ProcessorRef: pi.ID, Status: pi.Status, ErrorMessage: err.Error(), Error: err}, err
	default:
		// processing, requires_payment_method, canceled…: not money in hand. A
		// "processing" intent that settles later is reconciled by hand: its webhook
		// finds no receipt, so it credits nothing and raises the alarm.
		return failed(pi, "the payment did not complete: "+pi.Status)
	}
}

func actionRequired(pi *paymentIntent) (*processor.PaymentResult, error) {
	err := &processor.ActionRequired{ID: pi.ID, ClientSecret: pi.ClientSecret}
	return &processor.PaymentResult{
		Success:       false,
		TransactionID: pi.ID,
		ProcessorRef:  pi.ID,
		Status:        "requires_action",
		ErrorMessage:  err.Error(),
		Error:         err,
	}, err
}

func failed(pi *paymentIntent, why string) (*processor.PaymentResult, error) {
	err := processor.NewPaymentError(processor.Stripe, "payment_not_completed", why, nil)
	return &processor.PaymentResult{
		Success:       false,
		TransactionID: pi.ID,
		ProcessorRef:  pi.ID,
		Status:        pi.Status,
		ErrorMessage:  why,
		Error:         &processor.Answer{Err: err},
	}, &processor.Answer{Err: err}
}

// Authorize creates a PaymentIntent with capture_method=manual.
func (p *Provider) Authorize(ctx context.Context, req processor.PaymentRequest) (*processor.PaymentResult, error) {
	if err := processor.ValidateRequest(req); err != nil {
		return nil, err
	}

	params := url.Values{}
	params.Set("amount", strconv.FormatInt(int64(req.Amount), 10))
	params.Set("currency", strings.ToLower(string(req.Currency)))
	params.Set("capture_method", "manual")
	params.Set("confirm", "true")
	params.Set("automatic_payment_methods[enabled]", "true")
	params.Set("automatic_payment_methods[allow_redirects]", "never")

	if req.Token != "" {
		params.Set("payment_method", req.Token)
	}
	if req.CustomerID != "" {
		params.Set("customer", req.CustomerID)
	}
	if req.Description != "" {
		params.Set("description", req.Description)
	}
	if req.OrderID != "" {
		params.Set("metadata[order_id]", req.OrderID)
	}

	var pi paymentIntent
	if err := p.postKey(ctx, "/payment_intents", params, req.IdempotencyKey, &pi); err != nil {
		return &processor.PaymentResult{
			Success:      false,
			ErrorMessage: err.Error(),
			Error:        err,
		}, err
	}

	// An intent that is not authorized is reported as Stripe says it (requires_action
	// for 3DS, processing), so a caller can tell it from a decline.
	status := pi.Status
	if pi.Status == "requires_capture" {
		status = "authorized"
	}
	return &processor.PaymentResult{
		Success:       pi.Status == "requires_capture",
		TransactionID: pi.ID,
		ProcessorRef:  pi.ID,
		Status:        status,
	}, nil
}

// Capture captures a previously authorized PaymentIntent.
func (p *Provider) Capture(ctx context.Context, transactionID string, amount money.Amount) (*processor.PaymentResult, error) {
	params := url.Values{}
	if amount.Sign() > 0 {
		params.Set("amount_to_capture", strconv.FormatInt(amount.Minor().Int64(), 10))
	}

	var pi paymentIntent
	if err := p.post(ctx, "/payment_intents/"+transactionID+"/capture", params, &pi); err != nil {
		return &processor.PaymentResult{
			Success:      false,
			ErrorMessage: err.Error(),
			Error:        err,
		}, err
	}

	return &processor.PaymentResult{
		Success:       pi.Status == "succeeded",
		TransactionID: pi.ID,
		ProcessorRef:  pi.LatestCharge,
		Status:        "captured",
	}, nil
}

// Refund creates a refund on a PaymentIntent's charge.
func (p *Provider) Refund(ctx context.Context, req processor.RefundRequest) (*processor.RefundResult, error) {
	params := url.Values{}
	params.Set("payment_intent", req.TransactionID)

	if req.Amount.Sign() > 0 {
		params.Set("amount", strconv.FormatInt(req.Amount.Minor().Int64(), 10))
	}
	if req.Reason != "" {
		params.Set("reason", mapRefundReason(req.Reason))
	}
	for k, v := range req.Metadata {
		params.Set("metadata["+k+"]", fmt.Sprintf("%v", v))
	}

	var ref refund
	if err := p.postKey(ctx, "/refunds", params, req.IdempotencyKey, &ref); err != nil {
		return &processor.RefundResult{
			Success:      false,
			ErrorMessage: err.Error(),
			Error:        err,
		}, err
	}

	return &processor.RefundResult{
		Success:      ref.Status == "succeeded" || ref.Status == "pending",
		RefundID:     ref.ID,
		ProcessorRef: ref.ID,
	}, nil
}

// GetTransaction retrieves a PaymentIntent by ID.
func (p *Provider) GetTransaction(ctx context.Context, txID string) (*processor.Transaction, error) {
	var pi paymentIntent
	if err := p.get(ctx, "/payment_intents/"+txID, nil, &pi); err != nil {
		return nil, err
	}

	return &processor.Transaction{
		ID:           pi.ID,
		ProcessorRef: pi.LatestCharge,
		Type:         "charge",
		Amount:       currency.Cents(pi.Amount),
		Currency:     currency.Type(pi.Currency),
		Status:       pi.Status,
		CustomerID:   pi.Customer,
		CreatedAt:    pi.Created,
		UpdatedAt:    pi.Created,
		Metadata:     withPaymentMethodTypes(withSecret(withPaymentMethod(pi.Metadata, pi.PaymentMethod), pi.ClientSecret), pi.PaymentMethodTypes),
	}, nil
}

// IdempotentAuthorize is processor.AuthorizeIdempotent: Authorize sends the request's
// key as Stripe's Idempotency-Key.
func (p *Provider) IdempotentAuthorize() bool { return true }

// Captured reports whether the PaymentIntent authorized for capture has been
// captured: it is "succeeded" (Stripe reports raw statuses, which is why
// processor.Settled does not apply) or money has been received on it.
func (p *Provider) Captured(ctx context.Context, authID string) (bool, error) {
	if authID == "" {
		return false, processor.ErrInvalidPaymentRequest
	}
	var pi paymentIntent
	if err := p.get(ctx, "/payment_intents/"+authID, nil, &pi); err != nil {
		return false, err
	}
	return pi.Status == "succeeded" || pi.AmountReceived > 0, nil
}

// Authorization is processor.AuthorizationReader, from the PaymentIntent's status:
// requires_capture is held (manual capture, authorized), succeeded is captured,
// canceled is over, and so is requires_payment_method, where a confirmed intent
// returns when its payment failed. Anything else (processing, requires_action,
// requires_confirmation, a status Stripe adds) is not decided.
func (p *Provider) Authorization(ctx context.Context, authID string) (processor.AuthState, error) {
	if authID == "" {
		return processor.AuthPending, processor.ErrInvalidPaymentRequest
	}
	var pi paymentIntent
	if err := p.get(ctx, "/payment_intents/"+authID, nil, &pi); err != nil {
		return processor.AuthPending, err
	}
	switch pi.Status {
	case "requires_capture":
		return processor.AuthHeld, nil
	case "succeeded":
		return processor.AuthCaptured, nil
	case "canceled", "requires_payment_method":
		return processor.AuthOver, nil
	}
	return processor.AuthPending, nil
}

// ValidateWebhook verifies a Stripe webhook signature and parses the event.
func (p *Provider) ValidateWebhook(ctx context.Context, payload []byte, signature string) (*processor.WebhookEvent, error) {
	if p.hook() == "" {
		return nil, processor.ErrWebhookValidationFailed
	}

	// Parse Stripe-Signature header: t=...,v1=...
	parts := parseSignatureHeader(signature)
	timestamp := parts["t"]
	if timestamp == "" || len(v1Sigs(signature)) == 0 {
		return nil, processor.ErrWebhookValidationFailed
	}

	// Verify signature: HMAC-SHA256(secret, "timestamp.payload")
	signedPayload := timestamp + "." + string(payload)
	mac := hmac.New(sha256.New, []byte(p.hook()))
	mac.Write([]byte(signedPayload))
	expectedSig := hex.EncodeToString(mac.Sum(nil))

	// Stripe signs with every secret it holds for the endpoint while one is being
	// rolled: any v1 that matches admits the delivery.
	matched := false
	for _, v1Sig := range v1Sigs(signature) {
		if hmac.Equal([]byte(v1Sig), []byte(expectedSig)) {
			matched = true
		}
	}
	if !matched {
		return nil, processor.ErrWebhookValidationFailed
	}

	// Check timestamp tolerance (5 minutes)
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return nil, processor.ErrWebhookValidationFailed
	}
	if time.Since(time.Unix(ts, 0)) > 5*time.Minute {
		return nil, processor.ErrWebhookValidationFailed
	}

	// Parse event
	var evt stripeEvent
	if err := json.Unmarshal(payload, &evt); err != nil {
		return nil, fmt.Errorf("failed to parse webhook event: %w", err)
	}

	// The event's own time orders reports of one object; the signature's guards
	// replay. The event says which kind of money it concerns, so a test-mode event
	// is booked as test money whatever deployment it reaches.
	at := evt.Created
	if at <= 0 {
		at = ts
	}
	if evt.Data.Object == nil {
		evt.Data.Object = map[string]interface{}{}
	}
	evt.Data.Object["stripe_livemode"] = evt.Livemode
	return &processor.WebhookEvent{
		ID:        evt.ID,
		Type:      mapEventType(evt.Type),
		Processor: processor.Stripe,
		Data:      evt.Data.Object,
		Timestamp: at,
	}, nil
}

// ---------------------------------------------------------------------------
// SubscriptionProcessor
// ---------------------------------------------------------------------------
