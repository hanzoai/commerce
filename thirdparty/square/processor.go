package square

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"hanzo.ai/money"

	"github.com/google/uuid"
	square "github.com/square/square-go-sdk/v3"
	"github.com/square/square-go-sdk/v3/cards"
	"github.com/square/square-go-sdk/v3/core"
	"github.com/square/square-go-sdk/v3/customers/client"
	"github.com/square/square-go-sdk/v3/option"
	"github.com/square/square-go-sdk/v3/payments"
	"github.com/square/square-go-sdk/v3/refunds"

	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/thirdparty/egress"
)

// SquareProcessor is the Square API client: payments, refunds, customers and
// cards. payment/providers/square is the processor the registries hold; it
// delegates every call here and verifies webhooks itself.
type SquareProcessor struct {
	*processor.BaseProcessor
	accessToken     string
	locationID      string
	environment     string // "sandbox" or "production"
	useEgress       bool
	paymentsClient  *payments.Client
	refundsClient   *refunds.Client
	customersClient *client.Client
	cardsClient     *cards.Client
}

// Config holds the Square API credentials.
type Config struct {
	AccessToken string
	LocationID  string
	Environment string // "sandbox" or "production"
	// UseEgress routes Square API requests through hanzo-egress
	// (/v1/route/square or /v1/route/square-sandbox) using a Hanzo IAM JWT
	// instead of a raw Square AccessToken.
	UseEgress bool
}

// NewProcessor creates a new Square processor
func NewProcessor(cfg Config) *SquareProcessor {
	useEgress := cfg.UseEgress || (strings.TrimSpace(cfg.AccessToken) == "" && egress.Enabled())
	sp := &SquareProcessor{
		BaseProcessor: processor.NewBaseProcessor(processor.Square, nil),
		accessToken:   cfg.AccessToken,
		locationID:    cfg.LocationID,
		environment:   cfg.Environment,
		useEgress:     useEgress,
	}

	if cfg.AccessToken != "" || useEgress {
		sp.initClient()
		sp.SetConfigured(true)
	}

	return sp
}

// initClient initializes the Square client
func (sp *SquareProcessor) initClient() {
	var opts []option.RequestOption
	if sp.useEgress {
		routeID := "square"
		if sp.environment == "sandbox" {
			routeID = "square-sandbox"
		}
		if baseURL, ok := egress.RouteBaseURL(routeID); ok {
			opts = append(opts,
				option.WithToken("egress"),
				option.WithBaseURL(baseURL),
				option.WithHTTPClient(egress.HTTPClient(30*time.Second)),
			)
		}
	}
	if len(opts) == 0 {
		opts = []option.RequestOption{
			option.WithToken(sp.accessToken),
		}
		if sp.environment == "sandbox" {
			opts = append(opts, option.WithBaseURL("https://connect.squareupsandbox.com"))
		}
	}

	reqOpts := core.NewRequestOptions(opts...)
	sp.paymentsClient = payments.NewClient(reqOpts)
	sp.refundsClient = refunds.NewClient(reqOpts)
	sp.customersClient = client.NewClient(reqOpts)
	sp.cardsClient = cards.NewClient(reqOpts)
}

// Type returns the processor type
func (sp *SquareProcessor) Type() processor.ProcessorType {
	return processor.Square
}

// Environment returns "sandbox" or "production" — the resolved Square API
// environment this processor talks to (it drives the API base URL). Non-secret.
func (sp *SquareProcessor) Environment() string { return sp.environment }

// LocationID returns the configured Square merchant location id. Non-secret
// (it is also returned by the public /v1/billing/settings endpoint).
func (sp *SquareProcessor) LocationID() string { return sp.locationID }

// Charge processes a payment
func (sp *SquareProcessor) Charge(ctx context.Context, req processor.PaymentRequest) (*processor.PaymentResult, error) {
	if sp.paymentsClient == nil {
		return nil, processor.ErrProcessorNotAvailable
	}
	if err := processor.ValidateRequest(req); err != nil {
		return nil, err
	}

	// Honor the caller's idempotency key so a retried/concurrent charge with the
	// same key is de-duplicated AT SQUARE (the definitive double-charge backstop);
	// fall back to a random key only when the caller supplies none.
	idempotencyKey := req.IdempotencyKey
	if idempotencyKey == "" {
		idempotencyKey = uuid.New().String()
	}

	paymentReq := &square.CreatePaymentRequest{
		SourceID:       req.Token,
		IdempotencyKey: fitKey(idempotencyKey),
		AmountMoney: &square.Money{
			Amount:   square.Int64(int64(req.Amount)),
			Currency: squareCurrency(req.Currency),
		},
		LocationID:   square.String(sp.locationID),
		Autocomplete: square.Bool(true), // Capture immediately
	}

	if req.CustomerID != "" {
		paymentReq.CustomerID = square.String(req.CustomerID)
	}

	if req.Description != "" {
		paymentReq.Note = square.String(req.Description)
	}

	if req.OrderID != "" {
		paymentReq.ReferenceID = square.String(req.OrderID)
	}

	resp, err := sp.paymentsClient.Create(ctx, paymentReq)
	if err != nil {
		err = said(err)
		return &processor.PaymentResult{
			Success:      false,
			Error:        err,
			ErrorMessage: err.Error(),
		}, err
	}

	payment := resp.Payment
	fee := currency.Cents(0)
	if len(payment.ProcessingFee) > 0 && payment.ProcessingFee[0].AmountMoney != nil {
		fee = currency.Cents(*payment.ProcessingFee[0].AmountMoney.Amount)
	}

	paymentStatus := ""
	if payment.Status != nil {
		paymentStatus = *payment.Status
	}

	// Only a CAPTURED payment is a real success. Autocomplete=true (above)
	// requests immediate capture, so a healthy charge settles; APPROVED
	// (authorized, not captured) or PENDING (risk hold / delayed capture) is a 200
	// with NO money captured. Treating those as success would confer a paid
	// subscription + mint included credits against an uncaptured charge — so the
	// collect/subscribe path must see them as a decline (Success=false).
	//
	// processor.Settled is the ONE definition, shared with the inbound webhook
	// settlement path so a charge and a callback can never disagree about what
	// counts as money.
	completed := processor.Settled(paymentStatus)
	errMsg := ""
	if !completed {
		errMsg = "payment not completed (status: " + paymentStatus + ")"
	}
	return &processor.PaymentResult{
		Success:       completed,
		TransactionID: *payment.ID,
		ProcessorRef:  *payment.ID,
		Fee:           fee,
		Status:        paymentStatus,
		ErrorMessage:  errMsg,
		Metadata: map[string]interface{}{
			"receipt_url": payment.ReceiptURL,
			"order_id":    payment.OrderID,
		},
	}, nil
}

// Authorize authorizes a payment without capturing it (Autocomplete=false), and
// says which card stands behind the token (`paidWith`): a wallet's payment carries
// its card's fingerprint, brand, last four and expiry, which is what a caller that
// must know the card before money moves reads. The caller's idempotency key is
// honoured, so Square de-duplicates a repeated authorization; a random key is the
// fallback for a caller that has none.
//
// Only an APPROVED payment is an authorization. Anything else is a 200 with no
// hold on the buyer's money, and reads as a decline.
func (sp *SquareProcessor) Authorize(ctx context.Context, req processor.PaymentRequest) (*processor.PaymentResult, error) {
	if sp.paymentsClient == nil {
		return nil, processor.ErrProcessorNotAvailable
	}
	if err := processor.ValidateRequest(req); err != nil {
		return nil, err
	}

	idempotencyKey := req.IdempotencyKey
	if idempotencyKey == "" {
		idempotencyKey = uuid.New().String()
	}

	paymentReq := &square.CreatePaymentRequest{
		SourceID:       req.Token,
		IdempotencyKey: fitKey(idempotencyKey),
		AmountMoney: &square.Money{
			Amount:   square.Int64(int64(req.Amount)),
			Currency: squareCurrency(req.Currency),
		},
		LocationID:   square.String(sp.locationID),
		Autocomplete: square.Bool(false), // Authorize only
	}

	if req.CustomerID != "" {
		paymentReq.CustomerID = square.String(req.CustomerID)
	}

	if req.Description != "" {
		paymentReq.Note = square.String(req.Description)
	}

	if req.OrderID != "" {
		paymentReq.ReferenceID = square.String(req.OrderID)
	}

	resp, err := sp.paymentsClient.Create(ctx, paymentReq)
	if err != nil {
		err = said(err)
		return &processor.PaymentResult{
			Success:      false,
			Error:        err,
			ErrorMessage: err.Error(),
		}, err
	}

	payment := resp.Payment
	status := ""
	if payment.Status != nil {
		status = *payment.Status
	}
	approved := strings.EqualFold(status, "APPROVED")
	errMsg := ""
	if !approved {
		errMsg = "payment not authorized (status: " + status + ")"
	}
	card, wallet := paidWith(payment)
	return &processor.PaymentResult{
		Success:       approved,
		TransactionID: *payment.ID,
		ProcessorRef:  *payment.ID,
		Status:        status,
		ErrorMessage:  errMsg,
		Card:          card,
		Wallet:        wallet,
		Metadata: map[string]interface{}{
			"order_id": payment.OrderID,
		},
	}, nil
}

// said marks an error that is Square's own answer, a 4xx other than a timeout,
// as a processor.Answer: Square was reached and did nothing. Anything else may be
// a call that never got an answer. IDEMPOTENCY_KEY_REUSED is not one: it names a
// key an earlier request already holds, whose payment may have been made, so it
// is answered as unknown and the caller reconciles it under the same key.
func said(err error) error {
	var api *core.APIError
	if errors.As(err, &api) && api.StatusCode >= 400 && api.StatusCode < 500 && api.StatusCode != 408 &&
		!strings.Contains(err.Error(), "IDEMPOTENCY_KEY_REUSED") {
		return &processor.Answer{Err: err}
	}
	return err
}

// paidWith is what a payment was made with, as far as Square says: the card for a
// card or a card-backed wallet (Apple Pay, Google Pay) — its fingerprint, brand,
// last four and expiry — and the wallet's brand for a wallet that names no card
// (Cash App Pay). Nil and "" where Square said nothing.
func paidWith(payment *square.Payment) (*processor.Card, string) {
	if payment == nil {
		return nil, ""
	}
	var card *processor.Card
	if d := payment.CardDetails; d != nil && d.Card != nil {
		c := cardOf(d.Card)
		card = &c
	}
	wallet := ""
	if w := payment.WalletDetails; w != nil && w.Brand != nil {
		wallet = *w.Brand
	}
	return card, wallet
}

// Capture completes a previously authorized payment. Only a payment Square says
// is COMPLETED is captured (processor.Settled); anything else is an answer that
// moved no money.
func (sp *SquareProcessor) Capture(ctx context.Context, transactionID string, amount money.Amount) (*processor.PaymentResult, error) {
	if sp.paymentsClient == nil {
		return nil, processor.ErrProcessorNotAvailable
	}
	resp, err := sp.paymentsClient.Complete(ctx, &square.CompletePaymentRequest{
		PaymentID: transactionID,
	})
	if err != nil {
		err = said(err)
		return &processor.PaymentResult{
			Success:      false,
			Error:        err,
			ErrorMessage: err.Error(),
		}, err
	}

	payment := resp.Payment
	fee := currency.Cents(0)
	if len(payment.ProcessingFee) > 0 && payment.ProcessingFee[0].AmountMoney != nil {
		fee = currency.Cents(*payment.ProcessingFee[0].AmountMoney.Amount)
	}
	status := ""
	if payment.Status != nil {
		status = *payment.Status
	}
	settled := processor.Settled(status)
	errMsg := ""
	if !settled {
		errMsg = "payment not captured (status: " + status + ")"
	}
	card, wallet := paidWith(payment)
	return &processor.PaymentResult{
		Success:       settled,
		TransactionID: *payment.ID,
		ProcessorRef:  *payment.ID,
		Fee:           fee,
		Status:        status,
		ErrorMessage:  errMsg,
		Card:          card,
		Wallet:        wallet,
	}, nil
}

// Refund processes a refund
func (sp *SquareProcessor) Refund(ctx context.Context, req processor.RefundRequest) (*processor.RefundResult, error) {
	if sp.refundsClient == nil {
		return nil, processor.ErrProcessorNotAvailable
	}
	// Prefer a caller-supplied DETERMINISTIC idempotency key so a retried refund
	// (same key) is de-duplicated by Square — the money move is idempotent even
	// across pods/mutexes. Fall back to a random key only for legacy callers that
	// don't supply one (non-idempotent — a retry would double-refund).
	idempotencyKey := req.IdempotencyKey
	if idempotencyKey == "" {
		idempotencyKey = uuid.New().String()
	}

	refundReq := &square.RefundPaymentRequest{
		IdempotencyKey: fitKey(idempotencyKey),
		PaymentID:      square.String(req.TransactionID),
		AmountMoney: &square.Money{
			Amount:   square.Int64(req.Amount.Minor().Int64()),
			Currency: squareCurrency(currency.Type(strings.ToLower(req.Amount.Currency().Code))), // the refund's own currency
		},
	}

	if req.Reason != "" {
		refundReq.Reason = square.String(req.Reason)
	}

	resp, err := sp.refundsClient.RefundPayment(ctx, refundReq)
	if err != nil {
		err = said(err)
		return &processor.RefundResult{
			Success:      false,
			Error:        err,
			ErrorMessage: err.Error(),
		}, err
	}

	return &processor.RefundResult{
		Success:      true,
		RefundID:     resp.Refund.ID,
		ProcessorRef: resp.Refund.ID,
	}, nil
}

// GetTransaction retrieves transaction details
func (sp *SquareProcessor) GetTransaction(ctx context.Context, txID string) (*processor.Transaction, error) {
	resp, err := sp.paymentsClient.Get(ctx, &square.GetPaymentsRequest{
		PaymentID: txID,
	})
	if err != nil {
		return nil, err
	}

	payment := resp.Payment
	fee := currency.Cents(0)
	if len(payment.ProcessingFee) > 0 && payment.ProcessingFee[0].AmountMoney != nil {
		fee = currency.Cents(*payment.ProcessingFee[0].AmountMoney.Amount)
	}

	createdAt := int64(0)
	if payment.CreatedAt != nil {
		if t, err := time.Parse(time.RFC3339, *payment.CreatedAt); err == nil {
			createdAt = t.Unix()
		}
	}

	customerID := ""
	if payment.CustomerID != nil {
		customerID = *payment.CustomerID
	}

	paymentStatus := ""
	if payment.Status != nil {
		paymentStatus = *payment.Status
	}

	return &processor.Transaction{
		ID:           *payment.ID,
		ProcessorRef: *payment.ID,
		Type:         "charge",
		Amount:       currency.Cents(*payment.AmountMoney.Amount),
		Currency:     currency.Type(*payment.AmountMoney.Currency),
		Status:       paymentStatus,
		Fee:          fee,
		CustomerID:   customerID,
		CreatedAt:    createdAt,
		UpdatedAt:    createdAt,
	}, nil
}

// IdempotentAuthorize is processor.AuthorizeIdempotent: Authorize sends the request's
// key as Square's idempotency_key.
func (sp *SquareProcessor) IdempotentAuthorize() bool { return true }

// Captured is processor.CaptureReader: the amount of a payment Square says is
// COMPLETED. An APPROVED payment is an authorization only, and a CANCELED or
// FAILED one holds nothing.
func (sp *SquareProcessor) Captured(ctx context.Context, paymentID string) (currency.Cents, currency.Type, error) {
	resp, err := sp.paymentsClient.Get(ctx, &square.GetPaymentsRequest{PaymentID: paymentID})
	if err != nil {
		return 0, "", err
	}
	if resp == nil || resp.Payment == nil || resp.Payment.Status == nil {
		return 0, "", fmt.Errorf("payment %s: no status", paymentID)
	}
	if !processor.Settled(*resp.Payment.Status) {
		return 0, "", nil
	}
	m := resp.Payment.AmountMoney
	if m == nil || m.Amount == nil || m.Currency == nil {
		return 0, "", fmt.Errorf("payment %s: no amount", paymentID)
	}
	return currency.Cents(*m.Amount), currency.Type(strings.ToLower(string(*m.Currency))), nil
}

// Authorization is processor.AuthorizationReader, from the payment's status:
// APPROVED is an authorization held, COMPLETED is captured, CANCELED and FAILED are
// over, and PENDING (or a status Square adds) is not decided.
func (sp *SquareProcessor) Authorization(ctx context.Context, paymentID string) (processor.AuthState, error) {
	resp, err := sp.paymentsClient.Get(ctx, &square.GetPaymentsRequest{PaymentID: paymentID})
	if err != nil {
		return processor.AuthPending, err
	}
	if resp == nil || resp.Payment == nil || resp.Payment.Status == nil {
		return processor.AuthPending, fmt.Errorf("payment %s: no status", paymentID)
	}
	switch status := strings.ToUpper(*resp.Payment.Status); {
	case status == "APPROVED":
		return processor.AuthHeld, nil
	case processor.Settled(status):
		return processor.AuthCaptured, nil
	case status == "CANCELED" || status == "FAILED":
		return processor.AuthOver, nil
	}
	return processor.AuthPending, nil
}

// CancelAuthorization voids a previously authorized (uncaptured) payment.
// Call this immediately after a successful pre-auth to release the hold.
func (sp *SquareProcessor) CancelAuthorization(ctx context.Context, paymentID string) error {
	_, err := sp.paymentsClient.Cancel(ctx, &square.CancelPaymentsRequest{
		PaymentID: paymentID,
	})
	if err != nil {
		// Square's refusal is an answer (processor.Answer): the void was not done.
		return fmt.Errorf("cancel authorization %s: %w", paymentID, said(err))
	}
	return nil
}

// IsAvailable checks if the processor is configured and available
func (sp *SquareProcessor) IsAvailable(ctx context.Context) bool {
	return (sp.accessToken != "" || sp.useEgress) && sp.locationID != "" && sp.paymentsClient != nil
}

// squareCurrency converts currency.Type to Square currency pointer.
// Square requires uppercase ISO 4217 codes (e.g. "USD" not "usd").
func squareCurrency(c currency.Type) *square.Currency {
	curr := square.Currency(strings.ToUpper(string(c)))
	return &curr
}
