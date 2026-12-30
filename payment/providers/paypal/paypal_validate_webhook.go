package paypal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment/processor"
)

// ValidateWebhook verifies a PayPal webhook notification.
// signature should contain the JSON-encoded transmission headers:
//
//	{"transmission_id":"...", "transmission_time":"...", "cert_url":"...",
//	 "auth_algo":"...", "transmission_sig":"..."}
//
// payload is the raw webhook event body.
func (p *Provider) ValidateWebhook(ctx context.Context, payload []byte, signature string) (*processor.WebhookEvent, error) {
	// Parse the transmission headers from the signature string first so a dual-configured
	// global singleton can select sandbox vs live verification based on cert_url.
	var headers struct {
		TransmissionID   string `json:"transmission_id"`
		TransmissionTime string `json:"transmission_time"`
		CertURL          string `json:"cert_url"`
		AuthAlgo         string `json:"auth_algo"`
		TransmissionSig  string `json:"transmission_sig"`
	}

	p.mu.RLock()
	cfg := p.config
	p.mu.RUnlock()

	useSandboxAlt := false
	webhookID := cfg.WebhookID

	if signature != "" {
		if err := json.Unmarshal([]byte(signature), &headers); err != nil {
			if cfg.ClientID == "" || cfg.ClientSecret == "" {
				return nil, processor.NewPaymentError(processor.PayPal, "NOT_CONFIGURED", "paypal processor not configured", nil)
			}
			if webhookID == "" {
				return nil, processor.ErrWebhookValidationFailed
			}
			return nil, p.payErr("WEBHOOK_PARSE", "failed to parse webhook signature headers", err)
		}
	}

	isSandboxCert := isPayPalSandboxCertURL(headers.CertURL)
	if !cfg.Sandbox && isSandboxCert && cfg.SandboxClientID != "" && cfg.SandboxClientSecret != "" && cfg.SandboxWebhookID != "" {
		useSandboxAlt = true
		webhookID = cfg.SandboxWebhookID
	} else {
		if cfg.ClientID == "" || cfg.ClientSecret == "" {
			return nil, processor.NewPaymentError(processor.PayPal, "NOT_CONFIGURED", "paypal processor not configured", nil)
		}
	}

	if webhookID == "" {
		return nil, processor.ErrWebhookValidationFailed
	}

	if headers.CertURL != "" {
		u, uerr := url.Parse(headers.CertURL)
		if uerr != nil || !strings.EqualFold(u.Scheme, "https") {
			return nil, processor.ErrWebhookValidationFailed
		}
	}

	// Parse the event body to include in verification request.
	var eventBody json.RawMessage
	if err := json.Unmarshal(payload, &eventBody); err != nil {
		return nil, p.payErr("WEBHOOK_PARSE", "failed to parse webhook payload", err)
	}

	verifyReq := map[string]interface{}{
		"auth_algo":         headers.AuthAlgo,
		"cert_url":          headers.CertURL,
		"transmission_id":   headers.TransmissionID,
		"transmission_sig":  headers.TransmissionSig,
		"transmission_time": headers.TransmissionTime,
		"webhook_id":        webhookID,
		"webhook_event":     eventBody,
	}

	reqBody, err := json.Marshal(verifyReq)
	if err != nil {
		return nil, p.payErr("MARSHAL_ERROR", "failed to marshal verify request", err)
	}

	var resp []byte
	if useSandboxAlt {
		resp, err = p.doSandboxWebhookVerify(ctx, reqBody)
	} else {
		resp, err = p.doRequest(ctx, http.MethodPost, webhookVerify, reqBody)
	}
	if err != nil {
		return nil, err
	}

	var verifyResp struct {
		VerificationStatus string `json:"verification_status"`
	}
	if err := json.Unmarshal(resp, &verifyResp); err != nil {
		return nil, p.payErr("PARSE_ERROR", "failed to parse verification response", err)
	}

	if verifyResp.VerificationStatus != "SUCCESS" {
		return nil, processor.ErrWebhookValidationFailed
	}

	// Parse the original event.
	var event struct {
		ID           string                 `json:"id"`
		EventType    string                 `json:"event_type"`
		Resource     map[string]interface{} `json:"resource"`
		CreateTime   string                 `json:"create_time"`
		ResourceType string                 `json:"resource_type"`
		Summary      string                 `json:"summary"`
	}
	if err := json.Unmarshal(payload, &event); err != nil {
		return nil, p.payErr("PARSE_ERROR", "failed to parse webhook event", err)
	}

	var ts int64
	if event.CreateTime != "" {
		if t, err := time.Parse(time.RFC3339, event.CreateTime); err == nil {
			ts = t.Unix()
		}
	}

	data := map[string]interface{}{
		"resource":      event.Resource,
		"resource_type": event.ResourceType,
		"summary":       event.Summary,
	}
	if useSandboxAlt || (cfg.Sandbox && isSandboxCert) {
		data["paypal_sandbox"] = true
	}

	return &processor.WebhookEvent{
		ID:        event.ID,
		Type:      event.EventType,
		Processor: processor.PayPal,
		Org:       cfg.Org,
		Data:      data,
		Timestamp: ts,
	}, nil
}

func isPayPalSandboxCertURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "api.sandbox.paypal.com" || h == "api-m.sandbox.paypal.com" || strings.HasSuffix(h, ".sandbox.paypal.com")
}

// ---------------------------------------------------------------------------
// OAuth2 token management
// ---------------------------------------------------------------------------

// getAccessToken returns a valid access token, refreshing if expired.
func (p *Provider) getAccessToken(ctx context.Context) (string, error) {
	p.mu.RLock()
	token := p.accessToken
	expiry := p.tokenExpiry
	p.mu.RUnlock()

	// Return cached token if still valid with 60s buffer.
	if token != "" && time.Now().Before(expiry.Add(-60*time.Second)) {
		return token, nil
	}

	return p.refreshToken(ctx)
}

// refreshToken fetches a new OAuth2 access token from PayPal.
func (p *Provider) refreshToken(ctx context.Context) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	// Double-check after acquiring write lock.
	if p.accessToken != "" && time.Now().Before(p.tokenExpiry.Add(-60*time.Second)) {
		return p.accessToken, nil
	}

	token, expiresIn, err := p.fetchOAuthToken(ctx, p.baseURL(), p.config.ClientID, p.config.ClientSecret)
	if err != nil {
		return "", err
	}

	p.accessToken = token
	p.tokenExpiry = time.Now().Add(time.Duration(expiresIn) * time.Second)

	return p.accessToken, nil
}

func (p *Provider) getSandboxAccessToken(ctx context.Context) (string, error) {
	p.mu.RLock()
	token := p.sandboxAccessToken
	expiry := p.sandboxTokenExpiry
	p.mu.RUnlock()

	if token != "" && time.Now().Before(expiry.Add(-60*time.Second)) {
		return token, nil
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sandboxAccessToken != "" && time.Now().Before(p.sandboxTokenExpiry.Add(-60*time.Second)) {
		return p.sandboxAccessToken, nil
	}

	tok, expiresIn, err := p.fetchOAuthToken(ctx, sandboxBaseURL, p.config.SandboxClientID, p.config.SandboxClientSecret)
	if err != nil {
		return "", err
	}
	p.sandboxAccessToken = tok
	p.sandboxTokenExpiry = time.Now().Add(time.Duration(expiresIn) * time.Second)
	return p.sandboxAccessToken, nil
}

func (p *Provider) fetchOAuthToken(ctx context.Context, base, clientID, clientSecret string) (string, int, error) {
	body := strings.NewReader("grant_type=client_credentials")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+tokenPath, body)
	if err != nil {
		return "", 0, p.payErr("TOKEN_REQUEST", "failed to create token request", err)
	}
	req.SetBasicAuth(clientID, clientSecret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return "", 0, p.payErr("TOKEN_NETWORK", "failed to fetch access token", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", 0, p.payErr("TOKEN_READ", "failed to read token response", err)
	}

	if resp.StatusCode != http.StatusOK {
		return "", 0, p.payErr("TOKEN_ERROR",
			fmt.Sprintf("paypal token endpoint returned %d: %s", resp.StatusCode, string(respBody)), nil)
	}

	var tokenResp struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(respBody, &tokenResp); err != nil {
		return "", 0, p.payErr("TOKEN_PARSE", "failed to parse token response", err)
	}

	if tokenResp.AccessToken == "" {
		return "", 0, p.payErr("TOKEN_EMPTY", "paypal returned empty access token", nil)
	}

	return tokenResp.AccessToken, tokenResp.ExpiresIn, nil
}

func (p *Provider) doSandboxWebhookVerify(ctx context.Context, reqBody []byte) ([]byte, error) {
	token, err := p.getSandboxAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sandboxBaseURL+webhookVerify, bytes.NewReader(reqBody))
	if err != nil {
		return nil, p.payErr("REQUEST_BUILD", "failed to build request", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, p.payErr("NETWORK_ERROR", "paypal api request failed", err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, p.payErr("READ_ERROR", "failed to read paypal response", err)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return respBody, nil
	}
	return nil, p.payErr("API_ERROR",
		fmt.Sprintf("paypal POST %s returned %d: %s", webhookVerify, resp.StatusCode, string(respBody)), nil)
}

// ---------------------------------------------------------------------------
// HTTP helpers
// ---------------------------------------------------------------------------

func (p *Provider) baseURL() string {
	if p.config.Sandbox {
		return sandboxBaseURL
	}
	return liveBaseURL
}

// doRequest executes an authenticated request against the PayPal API.
func (p *Provider) doRequest(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	resp, _, err := p.doRequestDetailed(ctx, method, path, body, "")
	return resp, err
}

func (p *Provider) doRequestDetailed(ctx context.Context, method, path string, body []byte, idempotencyKey string) ([]byte, int, error) {
	token, err := p.getAccessToken(ctx)
	if err != nil {
		return nil, 0, err
	}

	base := p.baseURL()
	var reqBody io.Reader
	if body != nil {
		reqBody = bytes.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, method, base+path, reqBody)
	if err != nil {
		return nil, 0, p.payErr("REQUEST_BUILD", "failed to build request", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if idempotencyKey = strings.TrimSpace(idempotencyKey); idempotencyKey != "" && method == http.MethodPost {
		req.Header.Set("PayPal-Request-Id", fitKey(idempotencyKey))
	}

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, 0, p.payErr("NETWORK_ERROR", "paypal api request failed", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, p.payErr("READ_ERROR", "failed to read paypal response", err)
	}

	// PayPal returns 200, 201, or 204 for success.
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return respBody, resp.StatusCode, nil
	}

	// Parse PayPal error response for detail.
	var apiErr paypalAPIError
	if json.Unmarshal(respBody, &apiErr) == nil && apiErr.Name != "" {
		return nil, resp.StatusCode, p.payErr(apiErr.Name,
			fmt.Sprintf("paypal %s %s: %s - %s", method, path, apiErr.Name, apiErr.Message), nil)
	}

	return nil, resp.StatusCode, p.payErr("API_ERROR",
		fmt.Sprintf("paypal %s %s returned %d: %s", method, path, resp.StatusCode, string(respBody)), nil)
}

// said marks a definitive 4xx refusal from PayPal (other than 408 or an
// in-flight idempotency key collision) as a processor.Answer so callers such as
// walletSale know PayPal reached a "no" decision and holds no authorization.
func said(status int, err error) error {
	if err == nil {
		return nil
	}
	if status >= 400 && status < 500 && status != http.StatusRequestTimeout {
		msg := strings.ToUpper(err.Error())
		if !strings.Contains(msg, "IDEMPOTENCY_REQUEST_IN_PROGRESS") && !strings.Contains(msg, "DUPLICATE_REQUEST_ID") {
			return &processor.Answer{Err: err}
		}
	}
	return err
}

// ---------------------------------------------------------------------------
// PayPal order operations
// ---------------------------------------------------------------------------

// createOrder creates a new PayPal order.
func (p *Provider) createOrder(ctx context.Context, req processor.PaymentRequest, intent string) (*paypalOrder, error) {
	cur := req.Currency
	orderReq := map[string]interface{}{
		"intent": intent,
		"purchase_units": []map[string]interface{}{
			{
				"amount": map[string]string{
					"currency_code": cur.Code(),
					"value":         cur.ToStringNoSymbol(req.Amount),
				},
			},
		},
		"application_context": map[string]string{
			"shipping_preference": "NO_SHIPPING",
			"user_action":         "PAY_NOW",
		},
	}

	// Add description if present.
	if req.Description != "" {
		pu := orderReq["purchase_units"].([]map[string]interface{})
		pu[0]["description"] = req.Description
	}

	// Add order reference.
	if req.OrderID != "" {
		pu := orderReq["purchase_units"].([]map[string]interface{})
		pu[0]["reference_id"] = req.OrderID
		pu[0]["invoice_id"] = req.OrderID
	}

	// Add custom metadata.
	if req.CustomerID != "" {
		pu := orderReq["purchase_units"].([]map[string]interface{})
		pu[0]["custom_id"] = req.CustomerID
	}

	body, err := json.Marshal(orderReq)
	if err != nil {
		return nil, p.payErr("MARSHAL_ERROR", "failed to marshal order request", err)
	}

	resp, status, err := p.doRequestDetailed(ctx, http.MethodPost, ordersPath, body, req.IdempotencyKey)
	if err != nil {
		return nil, said(status, err)
	}

	var order paypalOrder
	if err := json.Unmarshal(resp, &order); err != nil {
		return nil, p.payErr("PARSE_ERROR", "failed to parse create order response", err)
	}

	return &order, nil
}

// captureOrder captures an approved order.
func (p *Provider) captureOrder(ctx context.Context, orderID string) (*paypalOrder, error) {
	return p.captureOrderWithKey(ctx, orderID, "")
}

func (p *Provider) captureOrderWithKey(ctx context.Context, orderID, idemKey string) (*paypalOrder, error) {
	path := fmt.Sprintf("%s/%s/capture", ordersPath, orderID)

	// PayPal expects an empty JSON body or no body for capture.
	resp, status, err := p.doRequestDetailed(ctx, http.MethodPost, path, []byte("{}"), idemKey)
	if err != nil {
		return nil, said(status, err)
	}

	var order paypalOrder
	if err := json.Unmarshal(resp, &order); err != nil {
		return nil, p.payErr("PARSE_ERROR", "failed to parse capture order response", err)
	}

	return &order, nil
}

// authorizeOrder authorizes an approved order.
func (p *Provider) authorizeOrder(ctx context.Context, orderID string) (*paypalOrder, error) {
	return p.authorizeOrderWithKey(ctx, orderID, "")
}

func (p *Provider) authorizeOrderWithKey(ctx context.Context, orderID, idemKey string) (*paypalOrder, error) {
	path := fmt.Sprintf("%s/%s/authorize", ordersPath, orderID)

	resp, status, err := p.doRequestDetailed(ctx, http.MethodPost, path, []byte("{}"), idemKey)
	if err != nil {
		return nil, said(status, err)
	}

	var order paypalOrder
	if err := json.Unmarshal(resp, &order); err != nil {
		return nil, p.payErr("PARSE_ERROR", "failed to parse authorize order response", err)
	}

	return &order, nil
}

// ---------------------------------------------------------------------------
// PayPal API response types (internal)
// ---------------------------------------------------------------------------

type paypalOrder struct {
	ID            string               `json:"id"`
	Intent        string               `json:"intent"`
	Status        string               `json:"status"`
	PurchaseUnits []paypalPurchaseUnit `json:"purchase_units"`
	PaymentSource *paypalPaymentSource `json:"payment_source,omitempty"`
	Payer         interface{}          `json:"payer"`
	Links         interface{}          `json:"links"`
	CreateTime    string               `json:"create_time"`
	UpdateTime    string               `json:"update_time"`
}

type paypalPaymentSource struct {
	Card   *paypalCardSource   `json:"card,omitempty"`
	PayPal *paypalWalletSource `json:"paypal,omitempty"`
}

type paypalCardSource struct {
	LastDigits string `json:"last_digits"`
	Brand      string `json:"brand"`
	Expiry     string `json:"expiry"` // "YYYY-MM"
}

type paypalWalletSource struct {
	AccountID    string `json:"account_id"`
	EmailAddress string `json:"email_address"`
}

type paypalPurchaseUnit struct {
	ReferenceID string          `json:"reference_id"`
	Amount      paypalAmount    `json:"amount"`
	Payments    *paypalPayments `json:"payments,omitempty"`
	Description string          `json:"description"`
	CustomID    string          `json:"custom_id"`
	InvoiceID   string          `json:"invoice_id"`
}

type paypalAmount struct {
	CurrencyCode string `json:"currency_code"`
	Value        string `json:"value"`
}

type paypalPayments struct {
	Captures       []paypalCapture       `json:"captures,omitempty"`
	Authorizations []paypalAuthorization `json:"authorizations,omitempty"`
	Refunds        []paypalRefund        `json:"refunds,omitempty"`
}

type paypalStatusDetails struct {
	Reason string `json:"reason,omitempty"`
}

type paypalCapture struct {
	ID            string               `json:"id"`
	Status        string               `json:"status"`
	StatusDetails *paypalStatusDetails `json:"status_details,omitempty"`
	Amount        paypalAmount         `json:"amount"`
}

type paypalAuthorization struct {
	ID     string       `json:"id"`
	Status string       `json:"status"`
	Amount paypalAmount `json:"amount"`
}

type paypalAuthorizationDetail struct {
	ID         string       `json:"id"`
	Status     string       `json:"status"`
	Amount     paypalAmount `json:"amount"`
	CreateTime string       `json:"create_time"`
	UpdateTime string       `json:"update_time"`
}

type paypalRefund struct {
	ID     string       `json:"id"`
	Status string       `json:"status"`
	Amount paypalAmount `json:"amount"`
}

type paypalAPIError struct {
	Name    string `json:"name"`
	Message string `json:"message"`
	DebugID string `json:"debug_id"`
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func formatCaptureFailure(status, reason string) string {
	if reason != "" {
		return fmt.Sprintf("paypal: capture status %s (%s)", status, reason)
	}
	return fmt.Sprintf("paypal: capture status %s", status)
}

// orderCaptureOutcome reports whether an order is COMPLETED and every capture in
// its purchase units has settled ("COMPLETED"), otherwise returning the blocking
// capture (or order) status and optional status_details.reason (e.g. "ECHECK").
func orderCaptureOutcome(order *paypalOrder) (bool, string, string) {
	if order == nil {
		return false, "", ""
	}
	if order.Status != "COMPLETED" {
		return false, order.Status, ""
	}
	seen := 0
	for _, pu := range order.PurchaseUnits {
		if pu.Payments == nil {
			continue
		}
		for _, cap := range pu.Payments.Captures {
			seen++
			if cap.Status != "COMPLETED" {
				var reason string
				if cap.StatusDetails != nil {
					reason = cap.StatusDetails.Reason
				}
				return false, cap.Status, reason
			}
		}
	}
	if seen == 0 {
		return false, order.Status, "missing capture"
	}
	return true, order.Status, ""
}

// paidWith extracts card/account details from a captured or authorized PayPal
// order so one-use-per-card/payer coupon rules (walletCard) can key on it.
func paidWith(order *paypalOrder) (*processor.Card, string) {
	if order == nil {
		return nil, ""
	}
	if ps := order.PaymentSource; ps != nil {
		if c := ps.Card; c != nil && (c.Brand != "" || c.LastDigits != "") {
			var expYear, expMonth int
			if yearStr, monthStr, ok := strings.Cut(strings.TrimSpace(c.Expiry), "-"); ok {
				expYear, _ = strconv.Atoi(yearStr)
				expMonth, _ = strconv.Atoi(monthStr)
			}
			return &processor.Card{
				Brand:    c.Brand,
				Last4:    c.LastDigits,
				ExpYear:  expYear,
				ExpMonth: expMonth,
			}, "PAYPAL"
		}
		if w := ps.PayPal; w != nil && strings.TrimSpace(w.AccountID) != "" {
			return &processor.Card{
				Fingerprint: "paypal:" + strings.TrimSpace(w.AccountID),
			}, "PAYPAL"
		}
	}
	if payerMap, ok := order.Payer.(map[string]interface{}); ok {
		if payerID, _ := payerMap["payer_id"].(string); strings.TrimSpace(payerID) != "" {
			return &processor.Card{
				Fingerprint: "paypal:" + strings.TrimSpace(payerID),
			}, "PAYPAL"
		}
	}
	return nil, "PAYPAL"
}

// captureIDFromOrder extracts the first capture ID from order purchase units.
func captureIDFromOrder(order *paypalOrder) string {
	for _, pu := range order.PurchaseUnits {
		if pu.Payments != nil && len(pu.Payments.Captures) > 0 {
			return pu.Payments.Captures[0].ID
		}
	}
	return order.ID
}

// authorizationIDFromOrder extracts the first authorization ID from order purchase units.
func authorizationIDFromOrder(order *paypalOrder) string {
	for _, pu := range order.PurchaseUnits {
		if pu.Payments != nil && len(pu.Payments.Authorizations) > 0 {
			return pu.Payments.Authorizations[0].ID
		}
	}
	return order.ID
}

// capturedOrderCents extracts the first capture amount in minor units and currency code.
func capturedOrderCents(order *paypalOrder) (int64, string) {
	if order == nil {
		return 0, ""
	}
	for _, pu := range order.PurchaseUnits {
		if pu.Payments != nil && len(pu.Payments.Captures) > 0 {
			c := pu.Payments.Captures[0]
			if c.Amount.Value != "" {
				cur := currency.Type(strings.ToLower(c.Amount.CurrencyCode))
				if cents, err := cur.Parse(c.Amount.Value); err == nil {
					return int64(cents), strings.ToUpper(c.Amount.CurrencyCode)
				}
			}
		}
		if pu.Amount.Value != "" {
			cur := currency.Type(strings.ToLower(pu.Amount.CurrencyCode))
			if cents, err := cur.Parse(pu.Amount.Value); err == nil {
				return int64(cents), strings.ToUpper(pu.Amount.CurrencyCode)
			}
		}
	}
	return 0, ""
}

// authorizedOrderCents extracts the first authorization amount in minor units and currency code.
func authorizedOrderCents(order *paypalOrder) (int64, string) {
	if order == nil {
		return 0, ""
	}
	for _, pu := range order.PurchaseUnits {
		if pu.Payments != nil && len(pu.Payments.Authorizations) > 0 {
			a := pu.Payments.Authorizations[0]
			if a.Amount.Value != "" {
				cur := currency.Type(strings.ToLower(a.Amount.CurrencyCode))
				if cents, err := cur.Parse(a.Amount.Value); err == nil {
					return int64(cents), strings.ToUpper(a.Amount.CurrencyCode)
				}
			}
		}
		if pu.Amount.Value != "" {
			cur := currency.Type(strings.ToLower(pu.Amount.CurrencyCode))
			if cents, err := cur.Parse(pu.Amount.Value); err == nil {
				return int64(cents), strings.ToUpper(pu.Amount.CurrencyCode)
			}
		}
	}
	return 0, ""
}

func (p *Provider) checkAvailable() error {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.config.ClientID == "" || p.config.ClientSecret == "" {
		return processor.NewPaymentError(processor.PayPal, "NOT_CONFIGURED", "paypal processor not configured", nil)
	}
	return nil
}

func (p *Provider) payErr(code, msg string, err error) *processor.PaymentError {
	return processor.NewPaymentError(processor.PayPal, code, msg, err)
}

// UnwrapPaymentError extracts the underlying *processor.PaymentError even when
// wrapped in *processor.Answer.
func UnwrapPaymentError(err error) (*processor.PaymentError, bool) {
	var pe *processor.PaymentError
	if errors.As(err, &pe) {
		return pe, true
	}
	return nil, false
}

// Compile-time interface checks.
var (
	_ processor.PaymentProcessor = (*Provider)(nil)
	_ processor.WebhookReceiver  = (*Provider)(nil)
)
