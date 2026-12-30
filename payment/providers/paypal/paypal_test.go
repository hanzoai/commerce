package paypal

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hanzo.ai/money"

	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment/processor"
)

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func newTestProvider() *Provider {
	return &Provider{
		BaseProcessor: processor.NewBaseProcessor(processor.PayPal, supportedCurrencies()),
		httpClient:    &http.Client{Timeout: 5 * time.Second},
	}
}

// configuredProvider returns a provider pointed at the given mock server.
// It pre-injects a valid token so token fetch is skipped for most tests.
func configuredProvider(serverURL string) *Provider {
	p := newTestProvider()
	p.config = Config{
		ClientID:     "test-client-id",
		ClientSecret: "test-secret",
		WebhookID:    "webhook-id-123",
		Sandbox:      true,
	}
	p.accessToken = "mock-token"
	p.tokenExpiry = time.Now().Add(1 * time.Hour)
	// Override the HTTP client to point at our mock server by intercepting requests.
	p.httpClient = &http.Client{
		Timeout:   5 * time.Second,
		Transport: &rewriteTransport{base: http.DefaultTransport, targetURL: serverURL},
	}
	return p
}

// rewriteTransport redirects all HTTP requests to the mock server URL.
type rewriteTransport struct {
	base      http.RoundTripper
	targetURL string
}

func (t *rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Replace the scheme+host with the mock server, keep path and query.
	req.URL.Scheme = "http"
	req.URL.Host = strings.TrimPrefix(t.targetURL, "http://")
	return t.base.RoundTrip(req)
}

// ---------------------------------------------------------------------------
// Tests: Type, IsAvailable, SupportedCurrencies, Configure
// ---------------------------------------------------------------------------

func TestType(t *testing.T) {
	p := newTestProvider()
	if got := p.Type(); got != processor.PayPal {
		t.Errorf("Type() = %q, want %q", got, processor.PayPal)
	}
}

func TestIsAvailable_NotConfigured(t *testing.T) {
	p := newTestProvider()
	if p.IsAvailable(context.Background()) {
		t.Error("IsAvailable() = true for unconfigured provider, want false")
	}
}

func TestIsAvailable_EmptyCredentials(t *testing.T) {
	p := newTestProvider()
	p.Configure(Config{ClientID: "", ClientSecret: ""})
	if p.IsAvailable(context.Background()) {
		t.Error("IsAvailable() = true with empty credentials, want false")
	}
}

func TestIsAvailable_PartialCredentials(t *testing.T) {
	p := newTestProvider()
	p.Configure(Config{ClientID: "id", ClientSecret: ""})
	if p.IsAvailable(context.Background()) {
		t.Error("IsAvailable() = true with partial credentials, want false")
	}
}

func TestConfigure_Valid(t *testing.T) {
	p := newTestProvider()
	p.Configure(Config{ClientID: "client-id", ClientSecret: "client-secret"})
	if !p.IsAvailable(context.Background()) {
		t.Error("IsAvailable() = false after valid Configure(), want true")
	}
}

func TestConfigure_WithSandbox(t *testing.T) {
	p := newTestProvider()
	p.Configure(Config{
		ClientID:     "client-id",
		ClientSecret: "client-secret",
		Sandbox:      true,
	})
	if !p.IsAvailable(context.Background()) {
		t.Error("IsAvailable() = false after Configure() with sandbox, want true")
	}
}

func TestConfigure_Reconfigure(t *testing.T) {
	p := newTestProvider()
	p.Configure(Config{ClientID: "id1", ClientSecret: "secret1"})
	if !p.IsAvailable(context.Background()) {
		t.Error("expected available after first configure")
	}
	p.Configure(Config{ClientID: "", ClientSecret: ""})
	if p.IsAvailable(context.Background()) {
		t.Error("expected not available after reconfigure with empty credentials")
	}
}

func TestSupportedCurrencies(t *testing.T) {
	p := newTestProvider()
	currencies := p.SupportedCurrencies()
	if len(currencies) == 0 {
		t.Fatal("SupportedCurrencies() returned empty slice")
	}

	found := false
	for _, c := range currencies {
		if c == currency.USD {
			found = true
			break
		}
	}
	if !found {
		t.Error("SupportedCurrencies() does not include USD")
	}
}

func TestSupportedCurrencies_ContainsExpected(t *testing.T) {
	p := newTestProvider()
	currencies := p.SupportedCurrencies()

	expected := []currency.Type{currency.USD, currency.EUR, currency.GBP, currency.JPY}
	for _, want := range expected {
		found := false
		for _, got := range currencies {
			if got == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("SupportedCurrencies() missing %s", want)
		}
	}
}

func TestInterfaceCompliance(t *testing.T) {
	var _ processor.PaymentProcessor = newTestProvider()
}

// ---------------------------------------------------------------------------
// Tests: baseURL
// ---------------------------------------------------------------------------

func TestBaseURL_Sandbox(t *testing.T) {
	p := newTestProvider()
	p.config.Sandbox = true
	if got := p.baseURL(); got != sandboxBaseURL {
		t.Errorf("baseURL() = %q, want %q", got, sandboxBaseURL)
	}
}

func TestBaseURL_Live(t *testing.T) {
	p := newTestProvider()
	p.config.Sandbox = false
	if got := p.baseURL(); got != liveBaseURL {
		t.Errorf("baseURL() = %q, want %q", got, liveBaseURL)
	}
}

// ---------------------------------------------------------------------------
// Tests: checkAvailable
// ---------------------------------------------------------------------------

func TestCheckAvailable_NotConfigured(t *testing.T) {
	p := newTestProvider()
	if err := p.checkAvailable(); err == nil {
		t.Error("expected error for unconfigured provider")
	}
}

func TestCheckAvailable_Configured(t *testing.T) {
	p := newTestProvider()
	p.config = Config{ClientID: "id", ClientSecret: "secret"}
	if err := p.checkAvailable(); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Tests: amount rendering
//
// The value PayPal receives is whatever currency.Type renders, so these pin the
// rendering this provider depends on rather than a helper of its own.
// ---------------------------------------------------------------------------

func TestToStringNoSymbol_USD(t *testing.T) {
	got := currency.USD.ToStringNoSymbol(1099)
	if got != "10.99" {
		t.Errorf("USD.ToStringNoSymbol(1099) = %q, want %q", got, "10.99")
	}
}

func TestToStringNoSymbol_JPY(t *testing.T) {
	got := currency.JPY.ToStringNoSymbol(500)
	if got != "500" {
		t.Errorf("JPY.ToStringNoSymbol(500) = %q, want %q", got, "500")
	}
}

// ---------------------------------------------------------------------------
// Tests: captureIDFromOrder / authorizationIDFromOrder
// ---------------------------------------------------------------------------

func TestCaptureIDFromOrder_WithCaptures(t *testing.T) {
	order := &paypalOrder{
		ID: "order-1",
		PurchaseUnits: []paypalPurchaseUnit{
			{
				Payments: &paypalPayments{
					Captures: []paypalCapture{{ID: "cap-1", Status: "COMPLETED"}},
				},
			},
		},
	}
	if got := captureIDFromOrder(order); got != "cap-1" {
		t.Errorf("captureIDFromOrder = %q, want cap-1", got)
	}
}

func TestCaptureIDFromOrder_NoCaptures(t *testing.T) {
	order := &paypalOrder{ID: "order-1"}
	if got := captureIDFromOrder(order); got != "order-1" {
		t.Errorf("captureIDFromOrder = %q, want order-1", got)
	}
}

func TestAuthorizationIDFromOrder_WithAuthorizations(t *testing.T) {
	order := &paypalOrder{
		ID: "order-1",
		PurchaseUnits: []paypalPurchaseUnit{
			{
				Payments: &paypalPayments{
					Authorizations: []paypalAuthorization{{ID: "auth-1", Status: "CREATED"}},
				},
			},
		},
	}
	if got := authorizationIDFromOrder(order); got != "auth-1" {
		t.Errorf("authorizationIDFromOrder = %q, want auth-1", got)
	}
}

func TestAuthorizationIDFromOrder_NoAuthorizations(t *testing.T) {
	order := &paypalOrder{ID: "order-1"}
	if got := authorizationIDFromOrder(order); got != "order-1" {
		t.Errorf("authorizationIDFromOrder = %q, want order-1", got)
	}
}

// ---------------------------------------------------------------------------
// Tests: OAuth2 token management
// ---------------------------------------------------------------------------

func TestGetAccessToken_CachedValid(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("should not have made a request; token is cached")
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	// Token is pre-set and valid.
	tok, err := p.getAccessToken(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if tok != "mock-token" {
		t.Fatalf("expected cached token, got %q", tok)
	}
}

func TestRefreshToken_Success(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != tokenPath {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		if r.Method != http.MethodPost {
			t.Fatalf("expected POST, got %s", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"access_token": "new-token-abc",
			"token_type":   "Bearer",
			"expires_in":   3600,
		})
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	// Expire the cached token.
	p.accessToken = ""
	p.tokenExpiry = time.Time{}

	tok, err := p.refreshToken(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if tok != "new-token-abc" {
		t.Fatalf("expected new-token-abc, got %q", tok)
	}
}

func TestRefreshToken_APIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":"invalid_client"}`))
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	p.accessToken = ""
	p.tokenExpiry = time.Time{}

	_, err := p.refreshToken(context.Background())
	if err == nil {
		t.Fatal("expected error for 401 token response")
	}
}

func TestRefreshToken_EmptyToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"access_token": "",
			"token_type":   "Bearer",
			"expires_in":   3600,
		})
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	p.accessToken = ""
	p.tokenExpiry = time.Time{}

	_, err := p.refreshToken(context.Background())
	if err == nil {
		t.Fatal("expected error for empty access token")
	}
}

// ---------------------------------------------------------------------------
// Tests: Charge
// ---------------------------------------------------------------------------

func TestCharge_NotConfigured(t *testing.T) {
	p := newTestProvider()
	_, err := p.Charge(context.Background(), processor.PaymentRequest{
		Amount: 1000, Currency: currency.USD,
	})
	if err == nil {
		t.Fatal("expected error for unconfigured provider")
	}
}

func TestCharge_InvalidRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()
	p := configuredProvider(server.URL)

	_, err := p.Charge(context.Background(), processor.PaymentRequest{
		Amount: 0, Currency: currency.USD,
	})
	if err == nil {
		t.Fatal("expected error for zero amount")
	}
}

func TestCharge_Success_NewOrder(t *testing.T) {
	callCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.URL.Path == ordersPath && r.Method == http.MethodPost && callCount == 1:
			// Create order.
			json.NewEncoder(w).Encode(paypalOrder{
				ID:     "ORDER-123",
				Status: "CREATED",
			})
		case strings.HasSuffix(r.URL.Path, "/capture") && r.Method == http.MethodPost:
			// Capture order.
			json.NewEncoder(w).Encode(paypalOrder{
				ID:     "ORDER-123",
				Status: "COMPLETED",
				PurchaseUnits: []paypalPurchaseUnit{{
					Payments: &paypalPayments{
						Captures: []paypalCapture{{ID: "CAP-456", Status: "COMPLETED"}},
					},
				}},
			})
		default:
			t.Fatalf("unexpected request: %s %s (call #%d)", r.Method, r.URL.Path, callCount)
		}
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	result, err := p.Charge(context.Background(), processor.PaymentRequest{
		Amount:      2500,
		Currency:    currency.USD,
		OrderID:     "ord-1",
		CustomerID:  "cust-1",
		Description: "Test charge",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Success {
		t.Fatalf("expected success, got error: %s", result.ErrorMessage)
	}
	if result.TransactionID != "ORDER-123" {
		t.Errorf("TransactionID = %q, want ORDER-123", result.TransactionID)
	}
	if result.ProcessorRef != "CAP-456" {
		t.Errorf("ProcessorRef = %q, want CAP-456", result.ProcessorRef)
	}
}

func TestCharge_Success_ExistingToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// With a token, only capture is called.
		if strings.HasSuffix(r.URL.Path, "/capture") {
			json.NewEncoder(w).Encode(paypalOrder{
				ID:     "EXISTING-ORDER",
				Status: "COMPLETED",
				PurchaseUnits: []paypalPurchaseUnit{{
					Payments: &paypalPayments{
						Captures: []paypalCapture{{
							ID:     "CAP-EXISTING",
							Status: "COMPLETED",
						}},
					},
				}},
			})
		} else {
			t.Fatalf("unexpected: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	result, err := p.Charge(context.Background(), processor.PaymentRequest{
		Amount:   1000,
		Currency: currency.USD,
		Token:    "EXISTING-ORDER",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Success {
		t.Fatal("expected success")
	}
}

func TestCharge_NotCompleted(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(paypalOrder{
			ID:     "ORDER-PENDING",
			Status: "PENDING",
		})
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	result, err := p.Charge(context.Background(), processor.PaymentRequest{
		Amount:   1000,
		Currency: currency.USD,
		Token:    "ORDER-PENDING",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Success {
		t.Fatal("expected failure for PENDING status")
	}
}

func TestCharge_OrderCompletedWithUnsettledCapture(t *testing.T) {
	cases := []struct {
		name      string
		order     paypalOrder
		wantStat  string
		wantReason string
	}{
		{
			name: "pending_echeck_capture_under_completed_order",
			order: paypalOrder{
				ID:     "ORDER-ECHECK",
				Status: "COMPLETED",
				PurchaseUnits: []paypalPurchaseUnit{{
					Payments: &paypalPayments{
						Captures: []paypalCapture{{
							ID:            "2AM662419T161660U",
							Status:        "PENDING",
							StatusDetails: &paypalStatusDetails{Reason: "ECHECK"},
							Amount:        paypalAmount{CurrencyCode: "USD", Value: "100.00"},
						}},
					},
				}},
			},
			wantStat:   "PENDING",
			wantReason: "ECHECK",
		},
		{
			name: "declined_capture_under_completed_order",
			order: paypalOrder{
				ID:     "ORDER-DECLINED-CAP",
				Status: "COMPLETED",
				PurchaseUnits: []paypalPurchaseUnit{{
					Payments: &paypalPayments{
						Captures: []paypalCapture{{
							ID:     "CAP-DECLINED",
							Status: "DECLINED",
							Amount: paypalAmount{CurrencyCode: "USD", Value: "100.00"},
						}},
					},
				}},
			},
			wantStat: "DECLINED",
		},
		{
			name: "completed_order_without_captures",
			order: paypalOrder{
				ID:     "ORDER-NOCAP",
				Status: "COMPLETED",
			},
			wantStat:   "COMPLETED",
			wantReason: "missing capture",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(tc.order)
			}))
			defer server.Close()

			p := configuredProvider(server.URL)
			result, err := p.Charge(context.Background(), processor.PaymentRequest{
				Amount:   10000,
				Currency: currency.USD,
				Token:    tc.order.ID,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if result.Success {
				t.Fatalf("expected failure for %s, got Success=true (status=%q)", tc.name, result.Status)
			}
			if result.Error != processor.ErrPaymentFailed {
				t.Fatalf("Error = %v, want ErrPaymentFailed", result.Error)
			}
			if result.Status != tc.wantStat {
				t.Fatalf("Status = %q, want %q", result.Status, tc.wantStat)
			}
			if tc.wantReason != "" && !strings.Contains(result.ErrorMessage, tc.wantReason) {
				t.Fatalf("ErrorMessage = %q, want reason %q", result.ErrorMessage, tc.wantReason)
			}
		})
	}
}

func TestCharge_AmountMismatch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(paypalOrder{
			ID:     "ORDER-MISMATCH",
			Status: "COMPLETED",
			PurchaseUnits: []paypalPurchaseUnit{{
				Payments: &paypalPayments{
					Captures: []paypalCapture{{
						ID:     "CAP-1",
						Status: "COMPLETED",
						Amount: paypalAmount{CurrencyCode: "USD", Value: "5.00"},
					}},
				},
			}},
		})
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	// Request 2500 cents ($25.00) while PayPal order capture was only $5.00
	result, err := p.Charge(context.Background(), processor.PaymentRequest{
		Amount:   2500,
		Currency: currency.USD,
		Token:    "ORDER-MISMATCH",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Success {
		t.Fatal("expected failure when captured amount does not match requested amount")
	}
}

func TestCharge_APIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"name":    "UNPROCESSABLE_ENTITY",
			"message": "The requested action could not be performed.",
		})
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	_, err := p.Charge(context.Background(), processor.PaymentRequest{
		Amount: 1000, Currency: currency.USD,
	})
	if err == nil {
		t.Fatal("expected error for API failure")
	}
}

func TestCharge_NetworkError(t *testing.T) {
	// Server that's already closed.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	server.Close()

	p := configuredProvider(server.URL)
	_, err := p.Charge(context.Background(), processor.PaymentRequest{
		Amount: 1000, Currency: currency.USD,
	})
	if err == nil {
		t.Fatal("expected error for network failure")
	}
}

// ---------------------------------------------------------------------------
// Tests: Authorize
// ---------------------------------------------------------------------------

func TestAuthorize_NotConfigured(t *testing.T) {
	p := newTestProvider()
	_, err := p.Authorize(context.Background(), processor.PaymentRequest{
		Amount: 1000, Currency: currency.USD,
	})
	if err == nil {
		t.Fatal("expected error for unconfigured provider")
	}
}

func TestAuthorize_Success(t *testing.T) {
	callCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.URL.Path == ordersPath && callCount == 1:
			json.NewEncoder(w).Encode(paypalOrder{ID: "ORDER-AUTH", Status: "CREATED"})
		case strings.HasSuffix(r.URL.Path, "/authorize"):
			json.NewEncoder(w).Encode(paypalOrder{
				ID:     "ORDER-AUTH",
				Status: "COMPLETED",
				PurchaseUnits: []paypalPurchaseUnit{{
					Payments: &paypalPayments{
						Authorizations: []paypalAuthorization{{ID: "AUTH-789", Status: "CREATED"}},
					},
				}},
			})
		default:
			t.Fatalf("unexpected: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	result, err := p.Authorize(context.Background(), processor.PaymentRequest{
		Amount: 5000, Currency: currency.USD,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Success {
		t.Fatal("expected success")
	}
	if result.ProcessorRef != "AUTH-789" {
		t.Errorf("ProcessorRef = %q, want AUTH-789", result.ProcessorRef)
	}
}

func TestAuthorize_WithExistingToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(paypalOrder{
			ID:     "TOKEN-ORDER",
			Status: "COMPLETED",
		})
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	result, err := p.Authorize(context.Background(), processor.PaymentRequest{
		Amount: 1000, Currency: currency.USD, Token: "TOKEN-ORDER",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Success {
		t.Fatal("expected success")
	}
}

func TestAuthorize_NotCompleted(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(paypalOrder{ID: "O-1", Status: "PAYER_ACTION_REQUIRED"})
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	result, err := p.Authorize(context.Background(), processor.PaymentRequest{
		Amount: 1000, Currency: currency.USD, Token: "O-1",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Success {
		t.Fatal("expected failure for non-COMPLETED status")
	}
}

// ---------------------------------------------------------------------------
// Tests: Capture
// ---------------------------------------------------------------------------

func TestCapture_NotConfigured(t *testing.T) {
	p := newTestProvider()
	_, err := p.Capture(context.Background(), "auth-id", money.FromMinor(1000, currency.USD.Money()))
	if err == nil {
		t.Fatal("expected error for unconfigured provider")
	}
}

func TestCapture_EmptyTransactionID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()
	p := configuredProvider(server.URL)

	_, err := p.Capture(context.Background(), "", money.FromMinor(1000, currency.USD.Money()))
	if err == nil {
		t.Fatal("expected error for empty transaction ID")
	}
}

func TestCapture_Success_WithAmount(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(paypalCapture{
			ID:     "CAP-100",
			Status: "COMPLETED",
		})
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	result, err := p.Capture(context.Background(), "AUTH-100", money.FromMinor(2500, currency.USD.Money()))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Success {
		t.Fatal("expected success")
	}
	if result.TransactionID != "CAP-100" {
		t.Errorf("TransactionID = %q, want CAP-100", result.TransactionID)
	}
}

func TestCapture_Success_FullAmount(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(paypalCapture{
			ID:     "CAP-200",
			Status: "COMPLETED",
		})
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	result, err := p.Capture(context.Background(), "AUTH-200", money.FromMinor(0, currency.USD.Money())) // 0 = full amount
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.TransactionID != "CAP-200" {
		t.Errorf("TransactionID = %q, want CAP-200", result.TransactionID)
	}
}

func TestCapture_APIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"name":    "RESOURCE_NOT_FOUND",
			"message": "The specified resource does not exist.",
		})
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	_, err := p.Capture(context.Background(), "NONEXISTENT", money.FromMinor(1000, currency.USD.Money()))
	if err == nil {
		t.Fatal("expected error for 404")
	}
}

// ---------------------------------------------------------------------------
// Tests: Refund
// ---------------------------------------------------------------------------

func TestRefund_NotConfigured(t *testing.T) {
	p := newTestProvider()
	_, err := p.Refund(context.Background(), processor.RefundRequest{
		TransactionID: "cap-1", Amount: money.FromMinor(1000, currency.USD.Money()),
	})
	if err == nil {
		t.Fatal("expected error for unconfigured provider")
	}
}

func TestRefund_EmptyTransactionID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()
	p := configuredProvider(server.URL)

	_, err := p.Refund(context.Background(), processor.RefundRequest{
		TransactionID: "", Amount: money.FromMinor(1000, currency.USD.Money()),
	})
	if err == nil {
		t.Fatal("expected error for empty transaction ID")
	}
}

func TestRefund_Success_PartialAmount(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(paypalRefund{
			ID:     "REF-100",
			Status: "COMPLETED",
		})
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	result, err := p.Refund(context.Background(), processor.RefundRequest{
		TransactionID: "CAP-100",
		Amount:        money.FromMinor(500, currency.USD.Money()),
		Reason:        "Customer request",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Success {
		t.Fatal("expected success")
	}
	if result.RefundID != "REF-100" {
		t.Errorf("RefundID = %q, want REF-100", result.RefundID)
	}
}

func TestRefund_Success_FullAmount(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(paypalRefund{ID: "REF-200", Status: "COMPLETED"})
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	result, err := p.Refund(context.Background(), processor.RefundRequest{
		TransactionID: "CAP-200",
		Amount:        money.FromMinor(0, currency.USD.Money()), // full
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Success {
		t.Fatal("expected success")
	}
}

func TestRefund_StatusNotCompleted(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(paypalRefund{ID: "REF-300", Status: "PENDING"})
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	result, err := p.Refund(context.Background(), processor.RefundRequest{
		TransactionID: "CAP-300",
		Amount:        money.FromMinor(500, currency.USD.Money()),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Success {
		t.Fatal("expected failure for PENDING status")
	}
}

func TestRefund_APIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"name":"CAPTURE_FULLY_REFUNDED","message":"already refunded"}`))
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	result, err := p.Refund(context.Background(), processor.RefundRequest{
		TransactionID: "CAP-DONE",
		Amount:        money.FromMinor(500, currency.USD.Money()),
	})
	if err == nil {
		t.Fatal("expected error for API failure")
	}
	// Refund returns both a result and error on API failure.
	if result == nil || result.Success {
		t.Fatal("expected non-nil unsuccessful result")
	}
}

// ---------------------------------------------------------------------------
// Tests: GetTransaction
// ---------------------------------------------------------------------------

func TestGetTransaction_NotConfigured(t *testing.T) {
	p := newTestProvider()
	_, err := p.GetTransaction(context.Background(), "ORDER-1")
	if err == nil {
		t.Fatal("expected error for unconfigured provider")
	}
}

func TestGetTransaction_EmptyID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()
	p := configuredProvider(server.URL)

	_, err := p.GetTransaction(context.Background(), "")
	if err == nil {
		t.Fatal("expected error for empty transaction ID")
	}
}

func TestGetTransaction_Success(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(paypalOrder{
			ID:     "ORDER-500",
			Intent: "CAPTURE",
			Status: "COMPLETED",
			PurchaseUnits: []paypalPurchaseUnit{{
				Amount: paypalAmount{CurrencyCode: "USD", Value: "25.00"},
			}},
			CreateTime: "2026-01-15T10:00:00Z",
			UpdateTime: "2026-01-15T10:05:00Z",
		})
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	tx, err := p.GetTransaction(context.Background(), "ORDER-500")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if tx.ID != "ORDER-500" {
		t.Errorf("ID = %q, want ORDER-500", tx.ID)
	}
	if tx.Status != "COMPLETED" {
		t.Errorf("Status = %q, want COMPLETED", tx.Status)
	}
	if tx.Type != "charge" {
		t.Errorf("Type = %q, want charge", tx.Type)
	}
	if tx.Currency != currency.USD {
		t.Errorf("Currency = %q, want usd", tx.Currency)
	}
	if tx.CreatedAt == 0 {
		t.Error("CreatedAt should be non-zero")
	}
}

func TestGetTransaction_AuthorizeIntent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(paypalOrder{
			ID:     "ORDER-600",
			Intent: "AUTHORIZE",
			Status: "COMPLETED",
		})
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	tx, err := p.GetTransaction(context.Background(), "ORDER-600")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if tx.Type != "authorize" {
		t.Errorf("Type = %q, want authorize", tx.Type)
	}
}

func TestGetTransaction_NoPurchaseUnits(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(paypalOrder{
			ID:     "ORDER-700",
			Status: "CREATED",
		})
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	tx, err := p.GetTransaction(context.Background(), "ORDER-700")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// No purchase units means zero amount, empty currency.
	if tx.Amount != 0 {
		t.Errorf("Amount = %d, want 0", tx.Amount)
	}
}

// ---------------------------------------------------------------------------
// Tests: ValidateWebhook
// ---------------------------------------------------------------------------

func TestValidateWebhook_NotConfigured(t *testing.T) {
	p := newTestProvider()
	_, err := p.ValidateWebhook(context.Background(), []byte("{}"), "{}")
	if err == nil {
		t.Fatal("expected error for unconfigured provider")
	}
}

func TestValidateWebhook_NoWebhookID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()

	p := configuredProvider(server.URL)
	p.config.WebhookID = ""

	_, err := p.ValidateWebhook(context.Background(), []byte("{}"), "{}")
	if err == nil {
		t.Fatal("expected error for missing webhook ID")
	}
}

func TestValidateWebhook_InvalidSignatureJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()

	p := configuredProvider(server.URL)
	_, err := p.ValidateWebhook(context.Background(), []byte("{}"), "not-json")
	if err == nil {
		t.Fatal("expected error for invalid signature JSON")
	}
}

func TestValidateWebhook_Success(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == webhookVerify {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]string{
				"verification_status": "SUCCESS",
			})
			return
		}
		t.Fatalf("unexpected: %s %s", r.Method, r.URL.Path)
	}))
	defer server.Close()

	p := configuredProvider(server.URL)

	sig, _ := json.Marshal(map[string]string{
		"transmission_id":   "t-1",
		"transmission_time": "2026-01-15T10:00:00Z",
		"cert_url":          "https://example.com/cert",
		"auth_algo":         "SHA256withRSA",
		"transmission_sig":  "abc123",
	})

	payload, _ := json.Marshal(map[string]interface{}{
		"id":          "WH-EVT-1",
		"event_type":  "PAYMENT.CAPTURE.COMPLETED",
		"resource":    map[string]string{"id": "CAP-1"},
		"create_time": "2026-01-15T10:00:00Z",
	})

	event, err := p.ValidateWebhook(context.Background(), payload, string(sig))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if event.ID != "WH-EVT-1" {
		t.Errorf("event ID = %q, want WH-EVT-1", event.ID)
	}
	if event.Type != "PAYMENT.CAPTURE.COMPLETED" {
		t.Errorf("event Type = %q, want PAYMENT.CAPTURE.COMPLETED", event.Type)
	}
	if event.Processor != processor.PayPal {
		t.Errorf("Processor = %q, want paypal", event.Processor)
	}
}

func TestValidateWebhook_VerificationFailed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"verification_status": "FAILURE",
		})
	}))
	defer server.Close()

	p := configuredProvider(server.URL)

	sig, _ := json.Marshal(map[string]string{
		"transmission_id":   "t-1",
		"transmission_time": "2026-01-15T10:00:00Z",
		"cert_url":          "https://example.com/cert",
		"auth_algo":         "SHA256withRSA",
		"transmission_sig":  "bad-sig",
	})

	_, err := p.ValidateWebhook(context.Background(), []byte(`{"id":"e1","event_type":"test"}`), string(sig))
	if err == nil {
		t.Fatal("expected error for verification FAILURE")
	}
}

// ---------------------------------------------------------------------------
// Tests: doRequest error paths
// ---------------------------------------------------------------------------

func TestDoRequest_NonPaypalAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte("internal error"))
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	_, err := p.doRequest(context.Background(), http.MethodGet, "/test", nil)
	if err == nil {
		t.Fatal("expected error for 500")
	}
	if pe, ok := err.(*processor.PaymentError); ok {
		if pe.Code != "API_ERROR" {
			t.Errorf("error code = %q, want API_ERROR", pe.Code)
		}
	}
}

func TestDoRequest_PaypalNamedError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(paypalAPIError{
			Name:    "INVALID_REQUEST",
			Message: "Request is not well-formed.",
		})
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	_, err := p.doRequest(context.Background(), http.MethodPost, "/test", []byte("{}"))
	if err == nil {
		t.Fatal("expected error")
	}
	if pe, ok := err.(*processor.PaymentError); ok {
		if pe.Code != "INVALID_REQUEST" {
			t.Errorf("error code = %q, want INVALID_REQUEST", pe.Code)
		}
	}
}

// ---------------------------------------------------------------------------
// Tests: payErr helper
// ---------------------------------------------------------------------------

func TestPayErr(t *testing.T) {
	p := newTestProvider()
	err := p.payErr("CODE", "message", fmt.Errorf("inner"))
	if err == nil {
		t.Fatal("expected non-nil error")
	}
	if err.Code != "CODE" {
		t.Errorf("code = %q, want CODE", err.Code)
	}
	if err.Processor != processor.PayPal {
		t.Errorf("processor = %q, want paypal", err.Processor)
	}
}

// ---------------------------------------------------------------------------
// Tests: Authorize error paths (coverage gaps)
// ---------------------------------------------------------------------------

func TestAuthorize_InvalidRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()
	p := configuredProvider(server.URL)

	_, err := p.Authorize(context.Background(), processor.PaymentRequest{
		Amount: 0, Currency: currency.USD,
	})
	if err == nil {
		t.Fatal("expected error for zero amount")
	}
}

func TestAuthorize_CreateOrderError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"name":"INVALID_REQUEST","message":"bad"}`))
	}))
	defer server.Close()
	p := configuredProvider(server.URL)

	_, err := p.Authorize(context.Background(), processor.PaymentRequest{
		Amount: 1000, Currency: currency.USD,
		// No Token => calls createOrder which will fail.
	})
	if err == nil {
		t.Fatal("expected error from createOrder failure")
	}
}

func TestAuthorize_AuthorizeOrderError(t *testing.T) {
	callCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.Header().Set("Content-Type", "application/json")
		if callCount == 1 {
			// Return authorize error.
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"name":"ORDER_NOT_APPROVED","message":"buyer has not approved"}`))
		}
	}))
	defer server.Close()
	p := configuredProvider(server.URL)

	_, err := p.Authorize(context.Background(), processor.PaymentRequest{
		Amount: 1000, Currency: currency.USD,
		Token: "ORDER-UNAPPROVED",
	})
	if err == nil {
		t.Fatal("expected error from authorizeOrder failure")
	}
}

// ---------------------------------------------------------------------------
// Tests: Capture error path - captureOrder parse error
// ---------------------------------------------------------------------------

func TestCapture_InvalidResponseJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("not json"))
	}))
	defer server.Close()
	p := configuredProvider(server.URL)

	_, err := p.Capture(context.Background(), "AUTH-100", money.FromMinor(1000, currency.USD.Money()))
	if err == nil {
		t.Fatal("expected error for invalid JSON response")
	}
}

// ---------------------------------------------------------------------------
// Tests: Refund error path - parse error
// ---------------------------------------------------------------------------

func TestRefund_InvalidResponseJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("not json"))
	}))
	defer server.Close()
	p := configuredProvider(server.URL)

	_, err := p.Refund(context.Background(), processor.RefundRequest{
		TransactionID: "CAP-100", Amount: money.FromMinor(500, currency.USD.Money()),
	})
	if err == nil {
		t.Fatal("expected error for invalid JSON response")
	}
}

// ---------------------------------------------------------------------------
// Tests: GetTransaction - parse error, API error
// ---------------------------------------------------------------------------

func TestGetTransaction_InvalidResponseJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("not json"))
	}))
	defer server.Close()
	p := configuredProvider(server.URL)

	_, err := p.GetTransaction(context.Background(), "ORDER-BAD")
	if err == nil {
		t.Fatal("expected error for invalid JSON response")
	}
}

func TestGetTransaction_APIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"name":"RESOURCE_NOT_FOUND","message":"not found"}`))
	}))
	defer server.Close()
	p := configuredProvider(server.URL)

	_, err := p.GetTransaction(context.Background(), "ORDER-MISSING")
	if err == nil {
		t.Fatal("expected error for 404")
	}
}

// ---------------------------------------------------------------------------
// Tests: ValidateWebhook - parse errors
// ---------------------------------------------------------------------------

func TestValidateWebhook_InvalidPayloadJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()
	p := configuredProvider(server.URL)

	sig, _ := json.Marshal(map[string]string{
		"transmission_id":   "t-1",
		"transmission_time": "2026-01-15T10:00:00Z",
		"cert_url":          "https://example.com/cert",
		"auth_algo":         "SHA256withRSA",
		"transmission_sig":  "abc",
	})
	_, err := p.ValidateWebhook(context.Background(), []byte("not-json"), string(sig))
	if err == nil {
		t.Fatal("expected error for invalid payload JSON")
	}
}

func TestValidateWebhook_VerifyAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte("internal error"))
	}))
	defer server.Close()
	p := configuredProvider(server.URL)

	sig, _ := json.Marshal(map[string]string{
		"transmission_id":   "t-1",
		"transmission_time": "2026-01-15T10:00:00Z",
		"cert_url":          "https://example.com/cert",
		"auth_algo":         "SHA256withRSA",
		"transmission_sig":  "abc",
	})
	_, err := p.ValidateWebhook(context.Background(), []byte(`{"id":"e1","event_type":"test"}`), string(sig))
	if err == nil {
		t.Fatal("expected error for verify API error")
	}
}

func TestValidateWebhook_VerifyResponseParseError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("not json"))
	}))
	defer server.Close()
	p := configuredProvider(server.URL)

	sig, _ := json.Marshal(map[string]string{
		"transmission_id":   "t-1",
		"transmission_time": "2026-01-15T10:00:00Z",
		"cert_url":          "https://example.com/cert",
		"auth_algo":         "SHA256withRSA",
		"transmission_sig":  "abc",
	})
	_, err := p.ValidateWebhook(context.Background(), []byte(`{"id":"e1","event_type":"test"}`), string(sig))
	if err == nil {
		t.Fatal("expected error for unparseable verification response")
	}
}

// ---------------------------------------------------------------------------
// Tests: getAccessToken - expired token triggers refresh
// ---------------------------------------------------------------------------

func TestGetAccessToken_ExpiredTriggersRefresh(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == tokenPath {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]interface{}{
				"access_token": "refreshed-token",
				"token_type":   "Bearer",
				"expires_in":   3600,
			})
			return
		}
		t.Fatalf("unexpected: %s %s", r.Method, r.URL.Path)
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	// Set token as expired.
	p.accessToken = "old-token"
	p.tokenExpiry = time.Now().Add(-10 * time.Second) // expired

	tok, err := p.getAccessToken(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if tok != "refreshed-token" {
		t.Errorf("token = %q, want refreshed-token", tok)
	}
}

// ---------------------------------------------------------------------------
// Tests: doRequest - token refresh failure
// ---------------------------------------------------------------------------

func TestDoRequest_TokenRefreshFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		w.Write([]byte(`{"error":"invalid_client"}`))
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	p.accessToken = ""
	p.tokenExpiry = time.Time{}

	_, err := p.doRequest(context.Background(), http.MethodGet, "/test", nil)
	if err == nil {
		t.Fatal("expected error when token refresh fails")
	}
}

// ---------------------------------------------------------------------------
// Tests: createOrder - marshal error path (covered by body builder)
// ---------------------------------------------------------------------------

func TestCreateOrder_ParseError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("not json"))
	}))
	defer server.Close()
	p := configuredProvider(server.URL)

	_, err := p.createOrder(context.Background(), processor.PaymentRequest{
		Amount: 1000, Currency: currency.USD,
	}, "CAPTURE")
	if err == nil {
		t.Fatal("expected error for unparseable createOrder response")
	}
}

// ---------------------------------------------------------------------------
// Tests: captureOrder / authorizeOrder error paths
// ---------------------------------------------------------------------------

func TestCaptureOrder_ParseError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("not json"))
	}))
	defer server.Close()
	p := configuredProvider(server.URL)

	_, err := p.captureOrder(context.Background(), "ORDER-BAD")
	if err == nil {
		t.Fatal("expected error for unparseable captureOrder response")
	}
}

func TestAuthorizeOrder_ParseError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("not json"))
	}))
	defer server.Close()
	p := configuredProvider(server.URL)

	_, err := p.authorizeOrder(context.Background(), "ORDER-BAD")
	if err == nil {
		t.Fatal("expected error for unparseable authorizeOrder response")
	}
}

func TestCaptureOrder_APIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"name":"ORDER_NOT_APPROVED","message":"buyer did not approve"}`))
	}))
	defer server.Close()
	p := configuredProvider(server.URL)

	_, err := p.captureOrder(context.Background(), "ORDER-UNAPPROVED")
	if err == nil {
		t.Fatal("expected error for API error")
	}
}

func TestAuthorizeOrder_APIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"name":"ORDER_NOT_APPROVED","message":"buyer did not approve"}`))
	}))
	defer server.Close()
	p := configuredProvider(server.URL)

	_, err := p.authorizeOrder(context.Background(), "ORDER-UNAPPROVED")
	if err == nil {
		t.Fatal("expected error for API error")
	}
}

// ---------------------------------------------------------------------------
// Tests: Charge - createOrder error path (no token)
// ---------------------------------------------------------------------------

func TestCharge_CreateOrderAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(paypalAPIError{
			Name:    "INVALID_REQUEST",
			Message: "Missing required field",
		})
	}))
	defer server.Close()
	p := configuredProvider(server.URL)

	_, err := p.Charge(context.Background(), processor.PaymentRequest{
		Amount: 1000, Currency: currency.USD,
		// No Token => createOrder called, which fails.
	})
	if err == nil {
		t.Fatal("expected error from createOrder failure")
	}
}

func TestCharge_CaptureOrderError(t *testing.T) {
	callCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.Header().Set("Content-Type", "application/json")
		if callCount == 1 && r.URL.Path == ordersPath {
			// createOrder succeeds.
			json.NewEncoder(w).Encode(paypalOrder{ID: "ORDER-OK", Status: "CREATED"})
		} else {
			// captureOrder fails.
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(paypalAPIError{Name: "ORDER_NOT_APPROVED", Message: "not approved"})
		}
	}))
	defer server.Close()
	p := configuredProvider(server.URL)

	_, err := p.Charge(context.Background(), processor.PaymentRequest{
		Amount: 1000, Currency: currency.USD,
		// No Token => createOrder then captureOrder.
	})
	if err == nil {
		t.Fatal("expected error from captureOrder failure")
	}
}

// TestGetTransaction_AmountScalesByItsOwnCurrency pins that the scale comes
// from the currency PayPal reported, not a hardcoded two decimals.
//
// The value is a string, so the digits always survived — but money.ParseCents
// forces a USD scale, and the order carries its own currency_code right beside
// the value. A zero-decimal currency was read a hundred times too large: ¥500
// became 50000 minor units.
func TestGetTransaction_AmountScalesByItsOwnCurrency(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
		cur   string
		want  currency.Cents
	}{
		{"two-decimal currency is unchanged", "19.99", "USD", 1999},
		{"sub-dollar", "0.29", "USD", 29},
		{"zero-decimal currency", "500", "JPY", 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"id":"order-1","status":"COMPLETED","intent":"CAPTURE",
					"purchase_units":[{"amount":{"currency_code":%q,"value":%q}}]}`, tc.cur, tc.value)
			}))
			defer server.Close()

			tx, err := configuredProvider(server.URL).GetTransaction(context.Background(), "order-1")
			if err != nil {
				t.Fatalf("GetTransaction: %v", err)
			}
			if tx.Amount != tc.want {
				t.Errorf("amount %s %s = %d minor units, want %d", tc.value, tc.cur, tx.Amount, tc.want)
			}
		})
	}
}

func TestDeployment_StrictIsolation(t *testing.T) {
	t.Cleanup(processor.EnvSeed{"PAYPAL_CLIENT_ID": "live-cid", "PAYPAL_CLIENT_SECRET": "live-sec", "PAYPAL_WEBHOOK_ID": "live-wh", "PAYPAL_SANDBOX_CLIENT_ID": "sb-cid", "PAYPAL_SANDBOX_CLIENT_SECRET": "sb-sec", "PAYPAL_SANDBOX_WEBHOOK_ID": "sb-wh"}.Apply())

	live := Deployment(false)
	if live.ClientID != "live-cid" || live.ClientSecret != "live-sec" || live.WebhookID != "live-wh" {
		t.Fatalf("live Deployment = %+v", live)
	}
	sb := Deployment(true)
	if sb.ClientID != "sb-cid" || sb.ClientSecret != "sb-sec" || sb.WebhookID != "sb-wh" {
		t.Fatalf("sandbox Deployment = %+v", sb)
	}
}

func TestReceivesWebhooks(t *testing.T) {
	p := NewProvider(Config{ClientID: "id", ClientSecret: "sec"})
	if p.ReceivesWebhooks() {
		t.Fatal("expected ReceivesWebhooks=false without WebhookID")
	}
	p.Configure(Config{ClientID: "id", ClientSecret: "sec", WebhookID: "WH-1"})
	if !p.ReceivesWebhooks() {
		t.Fatal("expected ReceivesWebhooks=true when ClientID+ClientSecret+WebhookID set")
	}
}

func TestCreateOrderAndIdempotencyHeader(t *testing.T) {
	var gotIdem, gotIntent, gotShipping string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotIdem = r.Header.Get("PayPal-Request-Id")
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotIntent, _ = body["intent"].(string)
		if ac, ok := body["application_context"].(map[string]interface{}); ok {
			gotShipping, _ = ac["shipping_preference"].(string)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(paypalOrder{ID: "ORD-NEW-1", Status: "CREATED", Intent: gotIntent})
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	id, status, err := p.CreateOrder(context.Background(), processor.PaymentRequest{
		Amount:         2500,
		Currency:       currency.USD,
		IdempotencyKey: "idem-order-1",
	}, "AUTHORIZE")
	if err != nil {
		t.Fatalf("CreateOrder: %v", err)
	}
	if id != "ORD-NEW-1" || status != "CREATED" {
		t.Fatalf("got (%q, %q), want (ORD-NEW-1, CREATED)", id, status)
	}
	if gotIdem != "idem-order-1" {
		t.Errorf("PayPal-Request-Id = %q, want idem-order-1", gotIdem)
	}
	if gotIntent != "AUTHORIZE" || gotShipping != "NO_SHIPPING" {
		t.Errorf("intent=%q shipping=%q", gotIntent, gotShipping)
	}
}

func TestCancelAuthorization_Void(t *testing.T) {
	var gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	if err := p.CancelAuthorization(context.Background(), "AUTH-VOID-1"); err != nil {
		t.Fatalf("CancelAuthorization: %v", err)
	}
	if gotPath != "/v2/payments/authorizations/AUTH-VOID-1/void" {
		t.Errorf("path = %q", gotPath)
	}
}

func TestAuthorize_PaidWithCardAndAnsweredRefusal(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "ORD-DECLINE") {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(paypalAPIError{Name: "INSTRUMENT_DECLINED", Message: "declined"})
			return
		}
		_ = json.NewEncoder(w).Encode(paypalOrder{
			ID:     "ORD-CARD-1",
			Status: "COMPLETED",
			PaymentSource: &paypalPaymentSource{
				Card: &paypalCardSource{Brand: "VISA", LastDigits: "4242", Expiry: "2028-11"},
			},
			PurchaseUnits: []paypalPurchaseUnit{{
				Payments: &paypalPayments{Authorizations: []paypalAuthorization{{ID: "AUTH-CARD-1", Status: "CREATED"}}},
			}},
		})
	}))
	defer server.Close()

	p := configuredProvider(server.URL)
	res, err := p.Authorize(context.Background(), processor.PaymentRequest{
		Token: "ORD-CARD-1", Amount: 2000, Currency: currency.USD, IdempotencyKey: "idem-auth-1",
	})
	if err != nil {
		t.Fatalf("Authorize: %v", err)
	}
	if res.Card == nil || res.Card.Last4 != "4242" || res.Card.ExpYear != 2028 || res.Card.ExpMonth != 11 || res.Wallet != "PAYPAL" {
		t.Fatalf("unexpected Card/Wallet: %+v / %q", res.Card, res.Wallet)
	}

	_, err = p.Authorize(context.Background(), processor.PaymentRequest{
		Token: "ORD-DECLINE", Amount: 2000, Currency: currency.USD,
	})
	if err == nil {
		t.Fatal("expected error for declined authorization")
	}
	var ans interface{ Answered() bool }
	if !strings.Contains(err.Error(), "INSTRUMENT_DECLINED") {
		t.Errorf("error = %v, want INSTRUMENT_DECLINED", err)
	}
	if _, ok := UnwrapPaymentError(err); !ok {
		t.Errorf("expected PaymentError inside Answer: %T", err)
	}
	if a, ok := err.(interface{ Answered() bool }); !ok || !a.Answered() {
		_ = ans
		t.Errorf("expected processor.Answer for 422 refusal, got %T", err)
	}
}

func TestGetTransaction_FallbackToAuthorization(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v2/checkout/orders/AUTH-FALLBACK-1" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(paypalAPIError{Name: "RESOURCE_NOT_FOUND", Message: "not an order"})
			return
		}
		if r.URL.Path == "/v2/payments/authorizations/AUTH-FALLBACK-1" {
			_ = json.NewEncoder(w).Encode(paypalAuthorizationDetail{
				ID:     "AUTH-FALLBACK-1",
				Status: "CAPTURED",
				Amount: paypalAmount{CurrencyCode: "USD", Value: "29.00"},
			})
			return
		}
		t.Fatalf("unexpected path: %s", r.URL.Path)
	}))
	defer server.Close()

	tx, err := configuredProvider(server.URL).GetTransaction(context.Background(), "AUTH-FALLBACK-1")
	if err != nil {
		t.Fatalf("GetTransaction fallback: %v", err)
	}
	if tx.Status != "COMPLETED" || tx.Amount != 2900 {
		t.Fatalf("got status=%q amount=%d, want COMPLETED/2900", tx.Status, tx.Amount)
	}
}
