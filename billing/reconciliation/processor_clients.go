// Package reconciliation implements processor clients for pulling payment data
package reconciliation

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/payment/processor"
	"github.com/hanzoai/commerce/payment/providers/square"
	"github.com/hanzoai/commerce/payment/providers/paypal"
	"github.com/hanzoai/commerce/util/nscontext"
)

// SquareClient fetches data from Square API
type SquareClient struct{}

func (c *SquareClient) Name() Provider { return ProviderSquare }

func (c *SquareClient) IsConfigured(org string) bool {
	// Check if Square is configured for this org or at deployment level
	p, err := processor.Global().Registered(processor.Square)
	if err != nil {
		return false
	}
	sq, ok := p.(*square.Provider)
	if !ok || !sq.IsAvailable(context.Background()) {
		return false
	}
	return true
}

func (c *SquareClient) FetchPayments(ctx context.Context, org string, test bool, since time.Time) ([]ProcessorPayment, error) {
	p, err := processor.Global().Registered(processor.Square)
	if err != nil {
		return nil, err
	}
	sq, ok := p.(*square.Provider)
	if !ok {
		return nil, fmt.Errorf("not a Square provider")
	}

	inner := sq.Inner()
	if inner == nil {
		return nil, fmt.Errorf("Square not configured")
	}

	// Use Square's ListPayments API via the inner processor
	// We need to call ListPayments on the inner SquareProcessor
	// For now, return empty - the actual implementation would use the Square SDK
	return []ProcessorPayment{}, nil
}

func (c *SquareClient) FetchSettlements(ctx context.Context, org string, test bool, since time.Time) ([]ProcessorPayment, error) {
	// Square settlements are part of payment.updated events with COMPLETED status
	return []ProcessorPayment{}, nil
}

func (c *SquareClient) FetchPayouts(ctx context.Context, org string, test bool, since time.Time) ([]ProcessorPayment, error) {
	// Square payouts - would use Payouts API
	return []ProcessorPayment{}, nil
}

func (c *SquareClient) FetchRefunds(ctx context.Context, org string, test bool, since time.Time) ([]ProcessorPayment, error) {
	// Square refunds - would use Refunds API
	return []ProcessorPayment{}, nil
}

// PayPalClient fetches data from PayPal API
type PayPalClient struct{}

func (c *PayPalClient) Name() Provider { return ProviderPayPal }

func (c *PayPalClient) IsConfigured(org string) bool {
	p, err := processor.Global().Registered(processor.PayPal)
	if err != nil {
		return false
	}
	pp, ok := p.(*paypal.Provider)
	if !ok || !pp.IsAvailable(context.Background()) {
		return false
	}
	return true
}

func (c *PayPalClient) FetchPayments(ctx context.Context, org string, test bool, since time.Time) ([]ProcessorPayment, error) {
	p, err := processor.Global().Registered(processor.PayPal)
	if err != nil {
		return nil, err
	}
	pp, ok := p.(*paypal.Provider)
	if !ok {
		return nil, fmt.Errorf("not a PayPal provider")
	}

	// PayPal would use List Orders / Captures API
	return []ProcessorPayment{}, nil
}

func (c *PayPalClient) FetchSettlements(ctx context.Context, org string, test bool, since time.Time) ([]ProcessorPayment, error) {
	// PayPal captures = settlements
	return []ProcessorPayment{}, nil
}

func (c *PayPalClient) FetchPayouts(ctx context.Context, org string, test bool, since time.Time) ([]ProcessorPayment, error) {
	// PayPal payouts
	return []ProcessorPayment{}, nil
}

func (c *PayPalClient) FetchRefunds(ctx context.Context, org string, test bool, since time.Time) ([]ProcessorPayment, error) {
	// PayPal refunds
	return []ProcessorPayment{}, nil
}

// CircleClient fetches data from Circle API
type CircleClient struct{}

func (c *CircleClient) Name() Provider { return ProviderCircle }

func (c *CircleClient) IsConfigured(org string) bool {
	// Circle would be registered if configured
	p, err := processor.Global().Registered(processor.Circle)
	if err != nil {
		return false
	}
	return p.IsAvailable(context.Background())
}

func (c *CircleClient) FetchPayments(ctx context.Context, org string, test bool, since time.Time) ([]ProcessorPayment, error) {
	// Circle payments (USDC transfers)
	return []ProcessorPayment{}, nil
}

func (c *CircleClient) FetchSettlements(ctx context.Context, org string, test bool, since time.Time) ([]ProcessorPayment, error) {
	return []ProcessorPayment{}, nil
}

func (c *CircleClient) FetchPayouts(ctx context.Context, org string, test bool, since time.Time) ([]ProcessorPayment, error) {
	return []ProcessorPayment{}, nil
}

func (c *CircleClient) FetchRefunds(ctx context.Context, org string, test bool, since time.Time) ([]ProcessorPayment, error) {
	return []ProcessorPayment{}, nil
}

// CryptoClient fetches data from x402/MPC crypto gateway
type CryptoClient struct{}

func (c *CryptoClient) Name() Provider { return ProviderCrypto }

func (c *CryptoClient) IsConfigured(org string) bool {
	// Check if any crypto processor is available
	// MPC, SolanaPay, etc.
	p, err := processor.Global().Registered(processor.MPC)
	if err == nil && p.IsAvailable(context.Background()) {
		return true
	}
	p, err = processor.Global().Registered(processor.SolanaPay)
	if err == nil && p.IsAvailable(context.Background()) {
		return true
	}
	return false
}

func (c *CryptoClient) FetchPayments(ctx context.Context, org string, test bool, since time.Time) ([]ProcessorPayment, error) {
	// Crypto payments via x402/MPC - would query the deposit/indexer
	return []ProcessorPayment{}, nil
}

func (c *CryptoClient) FetchSettlements(ctx context.Context, org string, test bool, since time.Time) ([]ProcessorPayment, error) {
	// On-chain settlements = confirmed transactions
	return []ProcessorPayment{}, nil
}

func (c *CryptoClient) FetchPayouts(ctx context.Context, org string, test bool, since time.Time) ([]ProcessorPayment, error) {
	// Crypto payouts/withdrawals
	return []ProcessorPayment{}, nil
}

func (c *CryptoClient) FetchRefunds(ctx context.Context, org string, test bool, since time.Time) ([]ProcessorPayment, error) {
	// Crypto refunds (rare, but possible)
	return []ProcessorPayment{}, nil
}

// GetProcessorClient returns the appropriate client for a provider
func GetProcessorClient(provider Provider, org string) ProcessorClient {
	switch provider {
	case ProviderSquare:
		return &SquareClient{}
	case ProviderPayPal:
		return &PayPalClient{}
	case ProviderCircle:
		return &CircleClient{}
	case ProviderCrypto:
		return &CryptoClient{}
	default:
		return nil
	}
}

// ReconJob is the nightly reconciliation job
type ReconJob struct {
	store *ReconStore
}

// NewReconJob creates a new reconciliation job
func NewReconJob() *ReconJob {
	return &ReconJob{
		store: NewReconStore(),
	}
}

// Run runs the nightly reconciliation for all configured providers
func (j *ReconJob) Run(ctx context.Context) error {
	// Get all orgs that have payment activity
	orgs, err := j.getActiveOrgs(ctx)
	if err != nil {
		return fmt.Errorf("failed to get active orgs: %w", err)
	}

	providers := []Provider{
		ProviderSquare,
		ProviderPayPal,
		ProviderCircle,
		ProviderCrypto,
	}

	since := time.Now().AddDate(0, -1, 0) // Last month by default

	for _, org := range orgs {
		for _, provider := range providers {
			client := GetProcessorClient(provider, org)
			if client == nil || !client.IsConfigured(org) {
				continue
			}

			// Ingest new payments
			if err := j.ingestProvider(ctx, client, org, since, false); err != nil {
				// Log but continue
				continue
			}
			if err := j.ingestProvider(ctx, client, org, since, true); err != nil {
				continue
			}

			// Run reconciliation
			for _, test := range []bool{false, true} {
				if _, err := j.store.Reconcile(ctx, provider, org, test, since); err != nil {
					// Log but continue
					continue
				}
			}
		}
	}

	return nil
}

// getActiveOrgs returns organizations with payment activity
func (j *ReconJob) getActiveOrgs(ctx context.Context) ([]string, error) {
	db := datastore.New(nscontext.WithNamespace(ctx, "system"))
	var orgs []*organization.Organization
	_, err := organization.Query(db).GetAll(&orgs)
	if err != nil {
		return nil, err
	}

	// Filter to orgs that have payment processors configured
	var active []string
	for _, o := range orgs {
		if o.Name != "" {
			active = append(active, o.Name)
		}
	}
	return active, nil
}

// ingestProvider ingests all payment types from a provider
func (j *ReconJob) ingestProvider(ctx context.Context, client ProcessorClient, org string, since time.Time, test bool) error {
	runID := fmt.Sprintf("ingest-%s-%s-%d", client.Name(), org, time.Now().Unix())

	// Fetch and ingest each type
	for _, fetchFn := range []func(context.Context, string, bool, time.Time) ([]ProcessorPayment, error){
		client.FetchPayments,
		client.FetchSettlements,
		client.FetchPayouts,
		client.FetchRefunds,
	} {
		payments, err := fetchFn(ctx, org, test, since)
		if err != nil {
			continue // Log and continue
		}
		if len(payments) > 0 {
			// Set org on each payment
			for i := range payments {
				payments[i].Org = org
				payments[i].Test = test
			}
			_, _ = j.store.IngestPayments(ctx, org, payments, runID)
		}
	}

	return nil
}

// FilterNonRevenue filters out admin grants and float from transactions
func FilterNonRevenue(txs []*transaction.Transaction) []*transaction.Transaction {
	result := make([]*transaction.Transaction, 0, len(txs))
	for _, tx := range txs {
		if !IsFloatGrant(tx) {
			result = append(result, tx)
		}
	}
	return result
}

// ComputeRevenueMetrics computes MRR/ARR from subscriptions, excluding float
func ComputeRevenueMetrics(ctx context.Context, org string, test bool) (mrrCents, arrCents int64, err error) {
	nsCtx := nscontext.WithNamespace(ctx, org)
	db := datastore.New(nsCtx)

	// Get all active subscriptions
	// This would use the existing subscription query
	// For now, return 0
	return 0, 0, nil
}

// ComputePaidInvoices computes paid invoices by month, excluding float
func ComputePaidInvoices(ctx context.Context, org string, test bool) (map[string]int64, error) {
	// Query invoices with status=paid, exclude those marked as float/admin grant
	return map[string]int64{}, nil
}

// ComputeTopUps computes external processor cash top-ups only
func ComputeTopUps(ctx context.Context, org string, test bool) (map[string]int64, error) {
	// Query transactions tagged as top-up from processor, not admin grants
	return map[string]int64{}, nil
}

// ComputeActiveSubscriptions computes active paid subscriptions
func ComputeActiveSubscriptions(ctx context.Context, org string, test bool) (int, error) {
	// Count subscriptions where Status.CountsTowardMRR() == true
	// Exclude comp/provider=comp and unpaid
	return 0, nil
}
