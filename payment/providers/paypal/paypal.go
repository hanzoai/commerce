package paypal

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"hanzo.ai/money"

	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment/processor"
)

const (
	liveBaseURL    = "https://api-m.paypal.com"
	sandboxBaseURL = "https://api-m.sandbox.paypal.com"
	tokenPath      = "/v1/oauth2/token"
	ordersPath     = "/v2/checkout/orders"
	authCapture    = "/v2/payments/authorizations"
	capturesPath   = "/v2/payments/captures"
	webhookVerify  = "/v1/notifications/verify-webhook-signature"
)

// Config holds PayPal API credentials.
type Config struct {
	ClientID            string
	ClientSecret        string
	WebhookID           string
	Sandbox             bool
	Org                 string
	SandboxClientID     string
	SandboxClientSecret string
	SandboxWebhookID    string
}

// Provider implements processor.PaymentProcessor and processor.WebhookReceiver
// for PayPal REST API v2.
type Provider struct {
	*processor.BaseProcessor

	mu                 sync.RWMutex
	config             Config
	httpClient         *http.Client
	accessToken        string
	tokenExpiry        time.Time
	sandboxAccessToken string
	sandboxTokenExpiry time.Time
}

func init() {
	p := &Provider{
		BaseProcessor: processor.NewBaseProcessor(processor.PayPal, supportedCurrencies()),
		httpClient:    &http.Client{Timeout: 30 * time.Second},
	}
	processor.Register(p)
}

// Reconfigure reads the deployment's PayPal accounts from the routing policy.
func (p *Provider) Reconfigure() { p.Configure(configFromAccounts()) }

func configFromAccounts() Config {
	sandbox := SandboxEnv()
	creds := Deployment(sandbox)
	sbCreds := Deployment(true)
	return Config{
		ClientID:            creds.ClientID,
		ClientSecret:        creds.ClientSecret,
		WebhookID:           creds.WebhookID,
		Sandbox:             sandbox,
		SandboxClientID:     sbCreds.ClientID,
		SandboxClientSecret: sbCreds.ClientSecret,
		SandboxWebhookID:    sbCreds.WebhookID,
	}
}

// NewProvider creates a configured PayPal provider instance.
func NewProvider(cfg Config) *Provider {
	p := &Provider{
		BaseProcessor: processor.NewBaseProcessor(processor.PayPal, supportedCurrencies()),
		httpClient:    &http.Client{Timeout: 30 * time.Second},
	}
	p.Configure(cfg)
	return p
}

// Configure sets PayPal credentials and marks the processor as available.
func (p *Provider) Configure(cfg Config) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.config = cfg
	p.accessToken = ""
	p.tokenExpiry = time.Time{}
	p.sandboxAccessToken = ""
	p.sandboxTokenExpiry = time.Time{}
	p.SetConfigured(cfg.ClientID != "" && cfg.ClientSecret != "")
}

// Type returns the processor type.
func (p *Provider) Type() processor.ProcessorType {
	return processor.PayPal
}

// IsAvailable reports whether the processor is configured.
func (p *Provider) IsAvailable(_ context.Context) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.config.ClientID != "" && p.config.ClientSecret != ""
}

// ReceivesWebhooks reports whether this account holds the credentials and
// webhook subscription ID needed to verify inbound PayPal webhook deliveries.
func (p *Provider) ReceivesWebhooks() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	primary := p.config.ClientID != "" && p.config.ClientSecret != "" && p.config.WebhookID != ""
	sandbox := p.config.SandboxClientID != "" && p.config.SandboxClientSecret != "" && p.config.SandboxWebhookID != ""
	return primary || sandbox
}

// SupportedCurrencies returns currencies supported by PayPal.
func (p *Provider) SupportedCurrencies() []currency.Type {
	return supportedCurrencies()
}

func supportedCurrencies() []currency.Type {
	return []currency.Type{
		currency.USD, currency.EUR, currency.GBP, currency.CAD,
		currency.AUD, currency.JPY, currency.CHF, currency.NZD,
		currency.SGD, currency.HKD, currency.NOK, currency.SEK,
		currency.DKK, currency.PLN, currency.BRL, currency.MXN,
		currency.CZK, currency.HUF, currency.ILS, currency.MYR,
		currency.PHP, currency.TWD, currency.THB, currency.RUB,
		currency.INR,
	}
}

// ---------------------------------------------------------------------------
// Order creation & PaymentProcessor interface
// ---------------------------------------------------------------------------

// CreateOrder creates a server-side PayPal REST v2 order (intent "CAPTURE" or
// "AUTHORIZE") so the PayPal JS SDK can approve a server-authoritative amount.
func (p *Provider) CreateOrder(ctx context.Context, req processor.PaymentRequest, intent string) (string, string, error) {
	if err := p.checkAvailable(); err != nil {
		return "", "", err
	}
	if err := processor.ValidateRequest(req); err != nil {
		return "", "", err
	}
	intent = strings.ToUpper(strings.TrimSpace(intent))
	if intent != "AUTHORIZE" {
		intent = "CAPTURE"
	}
	created, err := p.createOrder(ctx, req, intent)
	if err != nil {
		return "", "", err
	}
	return created.ID, created.Status, nil
}

// Charge creates a PayPal order with CAPTURE intent and captures it immediately.
// If req.Token is set, it is treated as an existing approved order ID to capture.
func (p *Provider) Charge(ctx context.Context, req processor.PaymentRequest) (*processor.PaymentResult, error) {
	if err := p.checkAvailable(); err != nil {
		return nil, err
	}
	if err := processor.ValidateRequest(req); err != nil {
		return nil, err
	}

	orderID := req.Token
	if orderID == "" {
		// Create a new order with CAPTURE intent.
		created, err := p.createOrder(ctx, req, "CAPTURE")
		if err != nil {
			return nil, err
		}
		orderID = created.ID
	}

	// Capture the order.
	capture, err := p.captureOrderWithKey(ctx, orderID, req.IdempotencyKey)
	if err != nil {
		return nil, err
	}

	card, wallet := paidWith(capture)
	settled, status, reason := orderCaptureOutcome(capture)
	meta := map[string]interface{}{"paypal_order_id": capture.ID}
	if reason != "" {
		meta["paypal_status_reason"] = reason
	}
	result := &processor.PaymentResult{
		Success:       settled,
		TransactionID: capture.ID,
		ProcessorRef:  captureIDFromOrder(capture),
		Status:        status,
		Card:          card,
		Wallet:        wallet,
		Metadata:      meta,
	}
	if !result.Success {
		result.ErrorMessage = formatCaptureFailure(status, reason)
		result.Error = processor.ErrPaymentFailed
		return result, nil
	}
	if req.Amount > 0 {
		if capCents, capCur := capturedOrderCents(capture); capCents > 0 {
			if capCents != int64(req.Amount) {
				result.Success = false
				result.Error = processor.ErrPaymentFailed
				result.ErrorMessage = fmt.Sprintf("paypal: captured amount %d cents does not match requested amount %d cents", capCents, req.Amount)
				return result, nil
			}
			if capCur != "" && !strings.EqualFold(capCur, req.Currency.Code()) {
				result.Success = false
				result.Error = processor.ErrPaymentFailed
				result.ErrorMessage = fmt.Sprintf("paypal: captured currency %s does not match requested currency %s", capCur, req.Currency.Code())
				return result, nil
			}
		}
	}
	return result, nil
}

// Authorize creates a PayPal order with AUTHORIZE intent and authorizes it.
// If req.Token is set, it is treated as an existing approved order ID to authorize.
func (p *Provider) Authorize(ctx context.Context, req processor.PaymentRequest) (*processor.PaymentResult, error) {
	if err := p.checkAvailable(); err != nil {
		return nil, err
	}
	if err := processor.ValidateRequest(req); err != nil {
		return nil, err
	}

	orderID := req.Token
	if orderID == "" {
		created, err := p.createOrder(ctx, req, "AUTHORIZE")
		if err != nil {
			return nil, err
		}
		orderID = created.ID
	}

	auth, err := p.authorizeOrderWithKey(ctx, orderID, req.IdempotencyKey)
	if err != nil {
		return nil, err
	}

	authID := authorizationIDFromOrder(auth)
	card, wallet := paidWith(auth)
	result := &processor.PaymentResult{
		Success:       auth.Status == "COMPLETED",
		TransactionID: auth.ID,
		ProcessorRef:  authID,
		Status:        auth.Status,
		Card:          card,
		Wallet:        wallet,
		Metadata: map[string]interface{}{
			"paypal_order_id":         auth.ID,
			"paypal_authorization_id": authID,
		},
	}
	if !result.Success {
		result.ErrorMessage = fmt.Sprintf("paypal: order authorize status %s", auth.Status)
		result.Error = processor.ErrPaymentFailed
		return result, nil
	}
	if req.Amount > 0 {
		if authCents, authCur := authorizedOrderCents(auth); authCents > 0 {
			if authCents != int64(req.Amount) {
				result.Success = false
				result.Error = processor.ErrPaymentFailed
				result.ErrorMessage = fmt.Sprintf("paypal: authorized amount %d cents does not match requested amount %d cents", authCents, req.Amount)
				return result, nil
			}
			if authCur != "" && !strings.EqualFold(authCur, req.Currency.Code()) {
				result.Success = false
				result.Error = processor.ErrPaymentFailed
				result.ErrorMessage = fmt.Sprintf("paypal: authorized currency %s does not match requested currency %s", authCur, req.Currency.Code())
				return result, nil
			}
		}
	}
	return result, nil
}

// CancelAuthorization voids an uncaptured PayPal authorization.
func (p *Provider) CancelAuthorization(ctx context.Context, authorizationID string) error {
	if err := p.checkAvailable(); err != nil {
		return err
	}
	authorizationID = strings.TrimSpace(authorizationID)
	if authorizationID == "" {
		return processor.ErrInvalidPaymentRequest
	}
	path := fmt.Sprintf("%s/%s/void", authCapture, authorizationID)
	_, status, err := p.doRequestDetailed(ctx, http.MethodPost, path, nil, "")
	// A 4xx with a PayPal error name (AUTHORIZATION_VOIDED, AUTHORIZATION_EXPIRED)
	// is PayPal's own answer: the void was not done. A 5xx, a timeout and a lost
	// connection are no answer.
	return said(status, err)
}

// Capture captures a previously authorized payment.
// transactionID is the PayPal authorization ID returned in Authorize metadata.
func (p *Provider) Capture(ctx context.Context, transactionID string, amount money.Amount) (*processor.PaymentResult, error) {
	if err := p.checkAvailable(); err != nil {
		return nil, err
	}
	if transactionID == "" {
		return nil, processor.ErrInvalidPaymentRequest
	}

	// The capture is the final one: nothing more will be captured against this
	// authorization. Its request id is derived from the authorization and the amount,
	// never random, so a retried capture is the same request to PayPal and is
	// answered once rather than captured twice.
	body := map[string]interface{}{"final_capture": true}
	requestID := "capture:" + transactionID + ":full"
	if amount.Sign() > 0 {
		body["amount"] = map[string]string{
			"value":         amount.MajorString(),
			"currency_code": amount.Currency().Code,
		}
		requestID = "capture:" + transactionID + ":" + amount.MinorString() + ":" + amount.Currency().Code
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, p.payErr("MARSHAL_ERROR", "failed to marshal capture body", err)
	}

	path := fmt.Sprintf("%s/%s/capture", authCapture, transactionID)
	resp, status, err := p.doRequestDetailed(ctx, http.MethodPost, path, payload, requestID)
	if err != nil {
		// 4xx with a PayPal error name is PayPal's refusal (an answer); anything else
		// is no answer.
		return nil, said(status, err)
	}

	var capture paypalCapture
	if err := json.Unmarshal(resp, &capture); err != nil {
		return nil, p.payErr("PARSE_ERROR", "failed to parse capture response", err)
	}

	var reason string
	if capture.StatusDetails != nil {
		reason = capture.StatusDetails.Reason
	}
	meta := map[string]interface{}{"paypal_capture_id": capture.ID}
	if reason != "" {
		meta["paypal_status_reason"] = reason
	}
	result := &processor.PaymentResult{
		Success:       capture.Status == "COMPLETED",
		TransactionID: capture.ID,
		ProcessorRef:  capture.ID,
		Status:        capture.Status,
		Metadata:      meta,
	}
	if !result.Success {
		result.ErrorMessage = formatCaptureFailure(capture.Status, reason)
		result.Error = processor.ErrPaymentFailed
		return result, nil
	}
	if amount.Sign() > 0 && capture.Amount.Value != "" {
		cur := currency.Type(strings.ToLower(capture.Amount.CurrencyCode))
		expCur := currency.Type(strings.ToLower(amount.Currency().Code))
		expCents, _ := expCur.Parse(amount.MajorString())
		if cents, err := cur.Parse(capture.Amount.Value); err == nil && expCents > 0 && cents != expCents {
			result.Success = false
			result.Error = processor.ErrPaymentFailed
			result.ErrorMessage = fmt.Sprintf("paypal: captured amount %d cents does not match expected amount %d cents", cents, expCents)
			return result, nil
		}
	}
	return result, nil
}

// Refund refunds a captured payment.
// req.TransactionID is the PayPal capture ID.
func (p *Provider) Refund(ctx context.Context, req processor.RefundRequest) (*processor.RefundResult, error) {
	if err := p.checkAvailable(); err != nil {
		return nil, err
	}
	if req.TransactionID == "" {
		return nil, processor.ErrInvalidPaymentRequest
	}

	body := make(map[string]interface{})
	if req.Amount.Sign() > 0 {
		body["amount"] = map[string]string{
			"value":         req.Amount.MajorString(),
			"currency_code": req.Amount.Currency().Code,
		}
	}
	if req.Reason != "" {
		body["note_to_payer"] = req.Reason
	}

	var payload []byte
	var err error
	if len(body) > 0 {
		payload, err = json.Marshal(body)
		if err != nil {
			return nil, p.payErr("MARSHAL_ERROR", "failed to marshal refund body", err)
		}
	}

	path := fmt.Sprintf("%s/%s/refund", capturesPath, req.TransactionID)
	resp, _, err := p.doRequestDetailed(ctx, http.MethodPost, path, payload, req.IdempotencyKey)
	if err != nil {
		return &processor.RefundResult{
			Success:      false,
			Error:        err,
			ErrorMessage: err.Error(),
		}, err
	}

	var refund paypalRefund
	if err := json.Unmarshal(resp, &refund); err != nil {
		return nil, p.payErr("PARSE_ERROR", "failed to parse refund response", err)
	}

	success := refund.Status == "COMPLETED"
	result := &processor.RefundResult{
		Success:      success,
		RefundID:     refund.ID,
		ProcessorRef: refund.ID,
	}
	if !success {
		result.ErrorMessage = fmt.Sprintf("paypal: refund status %s", refund.Status)
		result.Error = processor.ErrRefundFailed
	}
	return result, nil
}

// PayPal is deliberately NOT a processor.CaptureReader. Whether an authorization was
// captured, and under which capture id (the id a refund is made against), is not
// readable from the authorization itself by PayPal's documented API: the capture is
// found only through the order's payments, by a link the authorization is not
// documented to carry, and an authorization reads CAPTURED while its capture may
// still be PENDING. A caller that needs to reconcile a capture must not be given a
// reader that guesses; checkout/retail does not offer PayPal (ErrProcessorNotOffered).

// GetTransaction retrieves order details by order ID, falling back to a payment
// authorization lookup when txID is a PayPal authorization ID (e.g. during
// walletSale settlement recovery).
func (p *Provider) GetTransaction(ctx context.Context, txID string) (*processor.Transaction, error) {
	if err := p.checkAvailable(); err != nil {
		return nil, err
	}
	if txID == "" {
		return nil, processor.ErrTransactionNotFound
	}

	path := fmt.Sprintf("%s/%s", ordersPath, txID)
	resp, status, err := p.doRequestDetailed(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		if status == http.StatusNotFound {
			if tx, authErr := p.getAuthorizationTransaction(ctx, txID); authErr == nil {
				return tx, nil
			}
		}
		return nil, err
	}

	var order paypalOrder
	if err := json.Unmarshal(resp, &order); err != nil {
		return nil, p.payErr("PARSE_ERROR", "failed to parse order response", err)
	}

	tx := &processor.Transaction{
		ID:           order.ID,
		ProcessorRef: order.ID,
		Status:       order.Status,
		Metadata: map[string]interface{}{
			"intent":    order.Intent,
			"payer":     order.Payer,
			"links":     order.Links,
			"raw_order": order,
		},
	}

	// Extract amount from first purchase unit.
	if len(order.PurchaseUnits) > 0 {
		pu := order.PurchaseUnits[0]
		// The order carries its own currency, and that currency's decimal
		// convention decides the scale — a zero-decimal currency (JPY) must not
		// gain two. commerce's currency table is the authority on that.
		tx.Currency = currency.Type(strings.ToLower(pu.Amount.CurrencyCode))
		amount, err := tx.Currency.Parse(pu.Amount.Value)
		if err != nil {
			return nil, fmt.Errorf("paypal order %s: %w", order.ID, err)
		}
		tx.Amount = amount
	}

	// Map PayPal status to transaction type.
	switch order.Intent {
	case "CAPTURE":
		tx.Type = "charge"
	case "AUTHORIZE":
		tx.Type = "authorize"
	default:
		tx.Type = "charge"
	}

	if order.CreateTime != "" {
		if t, err := time.Parse(time.RFC3339, order.CreateTime); err == nil {
			tx.CreatedAt = t.Unix()
		}
	}
	if order.UpdateTime != "" {
		if t, err := time.Parse(time.RFC3339, order.UpdateTime); err == nil {
			tx.UpdatedAt = t.Unix()
		}
	}

	return tx, nil
}

func (p *Provider) getAuthorizationTransaction(ctx context.Context, authID string) (*processor.Transaction, error) {
	path := fmt.Sprintf("%s/%s", authCapture, authID)
	resp, err := p.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}

	var auth paypalAuthorizationDetail
	if err := json.Unmarshal(resp, &auth); err != nil {
		return nil, p.payErr("PARSE_ERROR", "failed to parse authorization response", err)
	}

	mappedStatus := strings.ToUpper(strings.TrimSpace(auth.Status))
	switch mappedStatus {
	case "CAPTURED":
		mappedStatus = "COMPLETED"
	case "CREATED", "PENDING", "PARTIALLY_CAPTURED":
		mappedStatus = "APPROVED"
	case "VOIDED", "DENIED", "EXPIRED":
		mappedStatus = "CANCELED"
	}

	tx := &processor.Transaction{
		ID:           auth.ID,
		ProcessorRef: auth.ID,
		Type:         "authorize",
		Status:       mappedStatus,
		Metadata: map[string]interface{}{
			"paypal_authorization_status": auth.Status,
		},
	}
	if auth.Amount.CurrencyCode != "" && auth.Amount.Value != "" {
		tx.Currency = currency.Type(strings.ToLower(auth.Amount.CurrencyCode))
		if amt, err := tx.Currency.Parse(auth.Amount.Value); err == nil {
			tx.Amount = amt
		}
	}
	if auth.CreateTime != "" {
		if t, err := time.Parse(time.RFC3339, auth.CreateTime); err == nil {
			tx.CreatedAt = t.Unix()
		}
	}
	if auth.UpdateTime != "" {
		if t, err := time.Parse(time.RFC3339, auth.UpdateTime); err == nil {
			tx.UpdatedAt = t.Unix()
		}
	}
	return tx, nil
}
