// Package reconciliation implements the nightly reconciliation job and the
// SuperAdmin-only payments proxy endpoint. It pulls processor payments,
// settlements, and payouts from Square, PayPal, Circle, and crypto (x402/MPC)
// using the credentials commerce already uses for charges (KMS orgs/<org>/<provider>
// or deployment-env fallback) and reconciles them against the ledger.
//
// Idempotent on processor IDs: ingest and upsert keyed by provider + processor
// payment/settlement/payout ID. Re-pulling the same ID must not double-count.
//
// The 2026-07-12 $100,000 admin grant by z@hanzo.ai ("finance prepaid float —
// cutover") plus the smaller 2026-07 admin grants (~$505) that currently inflate
// books account 1010 "Square clearing" and liability 2000 "Customer wallet"
// are excluded from revenue, MRR, ARR, paid invoices, and top-ups. Books
// recognized usage revenue and customer card/crypto cash are distinct from
// that float.
package reconciliation

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/mintauth"
	"github.com/hanzoai/commerce/models/mixin"
	"github.com/hanzoai/commerce/models/transaction"
	"github.com/hanzoai/commerce/util/nscontext"
	"github.com/hanzoai/commerce/util/val"
	"github.com/hanzoai/orm"
)

func init() {
	orm.Register[PaymentRecord]("payment-record")
	orm.Register[ReconResultRecord]("recon-result")
}

// Provider is a payment processor identifier
type Provider string

const (
	ProviderSquare Provider = "square"
	ProviderPayPal Provider = "paypal"
	ProviderCircle Provider = "circle"
	ProviderCrypto Provider = "crypto"
)

// PaymentType classifies the processor record type
type PaymentType string

const (
	PaymentTypeCharge     PaymentType = "charge"
	PaymentTypeRefund     PaymentType = "refund"
	PaymentTypeSettlement PaymentType = "settlement"
	PaymentTypePayout     PaymentType = "payout"
)

// ProcessorPayment is a payment/settlement/payout record from a processor API
type ProcessorPayment struct {
	Provider    Provider               `json:"provider"`
	ProcessorID string                 `json:"processorId"` // unique within provider
	PaymentType PaymentType            `json:"paymentType"`
	AmountCents int64                  `json:"amountCents"`
	Currency    string                 `json:"currency"`
	Status      string                 `json:"status"`
	CreatedAt   time.Time              `json:"createdAt"`
	UpdatedAt   time.Time              `json:"updatedAt"`
	CustomerID  string                 `json:"customerId,omitempty"`
	Description string                 `json:"description,omitempty"`
	Metadata    map[string]interface{} `json:"metadata,omitempty"`
	Org         string                 `json:"org"` // org this belongs to
	Test        bool                   `json:"test"`
}

// ReconResult is the durable, replayable reconciliation result
type ReconResult struct {
	ID                 string        `json:"id"`
	RunAt              time.Time     `json:"runAt"`
	Provider           Provider      `json:"provider"`
	Matched            int           `json:"matched"`            // count matching to cent
	MissingOnLedger    int           `json:"missingOnLedger"`    // processor has, ledger doesn't
	MissingOnProcessor int           `json:"missingOnProcessor"` // ledger has, processor doesn't
	AmountMismatches   int           `json:"amountMismatches"`   // cents don't match
	Details            []ReconDetail `json:"details"`
	Status             string        `json:"status"` // completed, failed, partial
	Error              string        `json:"error,omitempty"`
}

// ReconDetail is one line in the reconciliation
type ReconDetail struct {
	ProcessorID     string      `json:"processorId"`
	PaymentType     PaymentType `json:"paymentType"`
	ProcessorAmount int64       `json:"processorAmountCents"`
	LedgerAmount    int64       `json:"ledgerAmountCents"`
	Currency        string      `json:"currency"`
	Match           string      `json:"match"` // matched, missing-ledger, missing-processor, amount-mismatch
	Org             string      `json:"org"`
	Test            bool        `json:"test"`
	Notes           string      `json:"notes,omitempty"`
}

// IngestResult tracks what was ingested
type IngestResult struct {
	Provider     Provider `json:"provider"`
	Processed    int      `json:"processed"`
	Upserted     int      `json:"upserted"`
	Skipped      int      `json:"skipped"` // already existed (idempotent)
	Errors       int      `json:"errors"`
	ErrorDetails []string `json:"errorDetails,omitempty"`
}

// ProcessorClient interface for pulling data from processors
type ProcessorClient interface {
	FetchPayments(ctx context.Context, org string, test bool, since time.Time) ([]ProcessorPayment, error)
	FetchSettlements(ctx context.Context, org string, test bool, since time.Time) ([]ProcessorPayment, error)
	FetchPayouts(ctx context.Context, org string, test bool, since time.Time) ([]ProcessorPayment, error)
	FetchRefunds(ctx context.Context, org string, test bool, since time.Time) ([]ProcessorPayment, error)
	IsConfigured(org string) bool
	Name() Provider
}

// ReconStore is the persistence layer for reconciliation data
type ReconStore struct {
	mu sync.RWMutex
}

// PaymentRecord is a stored processor payment record
type PaymentRecord struct {
	mixin.Model[PaymentRecord]

	ID          string                 `json:"id"`
	Provider    Provider               `json:"provider"`
	ProcessorID string                 `json:"processorId"`
	PaymentType PaymentType            `json:"paymentType"`
	AmountCents int64                  `json:"amountCents"`
	Currency    string                 `json:"currency"`
	Status      string                 `json:"status"`
	CreatedAt   time.Time              `json:"createdAt"`
	UpdatedAt   time.Time              `json:"updatedAt"`
	CustomerID  string                 `json:"customerId,omitempty"`
	Description string                 `json:"description,omitempty"`
	Metadata    map[string]interface{} `json:"metadata,omitempty" datastore:"-"`
	Metadata_   string                 `json:"-" datastore:",noindex"`
	Org         string                 `json:"org"`
	Test        bool                   `json:"test"`
	IngestedAt  time.Time              `json:"ingestedAt"`
	ReconRunID  string                 `json:"reconRunId,omitempty"`
}

func (p *PaymentRecord) Kind() string { return "payment-record" }

func (p *PaymentRecord) Load(ps []datastore.Property) error {
	if err := datastore.LoadStruct(p, ps); err != nil {
		return err
	}
	if len(p.Metadata_) > 0 {
		return json.Unmarshal([]byte(p.Metadata_), &p.Metadata)
	}
	return nil
}

func (p *PaymentRecord) Save() ([]datastore.Property, error) {
	if p.Metadata != nil {
		b, err := json.Marshal(p.Metadata)
		if err != nil {
			return nil, err
		}
		p.Metadata_ = string(b)
	}
	return datastore.SaveStruct(p)
}

func (p *PaymentRecord) Validator() *val.Validator { return nil }

// MintRequiresAuthorization implements mintauth.Guarded. PaymentRecord is a
// processor reconciliation record, never a spendable balance mint.
func (p *PaymentRecord) MintRequiresAuthorization() bool { return false }

var (
	_ mintauth.Guarded = (*PaymentRecord)(nil)
)

// NewReconStore creates a new reconciliation store
func NewReconStore() *ReconStore {
	return &ReconStore{}
}

// IngestPayments ingests processor payments with idempotency on (provider, processorId)
func (s *ReconStore) IngestPayments(ctx context.Context, org string, payments []ProcessorPayment, runID string) (IngestResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(payments) == 0 {
		return IngestResult{}, nil
	}
	result := IngestResult{Provider: payments[0].Provider}

	for _, p := range payments {
		key := s.paymentKey(p.Provider, p.ProcessorID)
		db := datastore.New(nscontext.WithNamespace(ctx, "system"))

		var existing []*PaymentRecord
		_, err := db.Query("payment-record").
			Filter("ID=", key).
			Limit(1).
			GetAll(&existing)
		if err == nil && len(existing) > 0 && existing[0].ID == key {
			result.Skipped++
			continue
		}

		// Create new record
		record := &PaymentRecord{}
		record.Init(db)
		record.SetId(key)
		record.ID = key
		record.Provider = p.Provider
		record.ProcessorID = p.ProcessorID
		record.PaymentType = p.PaymentType
		record.AmountCents = p.AmountCents
		record.Currency = p.Currency
		record.Status = p.Status
		record.CreatedAt = p.CreatedAt
		record.UpdatedAt = p.UpdatedAt
		record.CustomerID = p.CustomerID
		record.Description = p.Description
		record.Metadata = p.Metadata
		record.Org = p.Org
		record.Test = p.Test
		record.IngestedAt = time.Now().UTC()
		record.ReconRunID = runID

		if err := record.Put(); err != nil {
			result.Errors++
			result.ErrorDetails = append(result.ErrorDetails, fmt.Sprintf("%s: %v", p.ProcessorID, err))
			continue
		}
		result.Upserted++
		result.Processed++
	}

	return result, nil
}

// paymentKey generates the idempotency key for a payment
func (s *ReconStore) paymentKey(provider Provider, processorID string) string {
	return fmt.Sprintf("%s:%s", provider, processorID)
}

// Reconcile runs reconciliation between processor records and ledger
func (s *ReconStore) Reconcile(ctx context.Context, provider Provider, org string, test bool, since time.Time) (*ReconResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	db := datastore.New(nscontext.WithNamespace(ctx, "system"))
	runID := fmt.Sprintf("recon-%s-%s-%d", provider, org, time.Now().Unix())

	result := &ReconResult{
		ID:       runID,
		RunAt:    time.Now().UTC(),
		Provider: provider,
		Status:   "completed",
		Details:  []ReconDetail{},
	}

	// Get all processor records for this provider/org/test since the cutoff
	processorRecords := s.getProcessorRecords(db, provider, org, test, since)

	// Get all ledger transactions for this org/test since the cutoff
	ledgerRecords := s.getLedgerRecords(ctx, org, test, since)

	// Build lookup maps
	procByID := make(map[string]*PaymentRecord)
	for _, r := range processorRecords {
		procByID[r.ProcessorID] = r
	}

	ledgerByRef := make(map[string]*transaction.Transaction)
	for _, t := range ledgerRecords {
		if t.SourceId != "" {
			ledgerByRef[t.SourceId] = t
		}
	}

	// Track which ledger entries we've matched
	matchedLedger := make(map[string]bool)

	// Match processor records to ledger
	for _, proc := range processorRecords {
		ledger, ok := ledgerByRef[proc.ProcessorID]
		if !ok {
			// Processor has it, ledger doesn't
			result.MissingOnLedger++
			result.Details = append(result.Details, ReconDetail{
				ProcessorID:     proc.ProcessorID,
				PaymentType:     proc.PaymentType,
				ProcessorAmount: proc.AmountCents,
				LedgerAmount:    0,
				Currency:        proc.Currency,
				Match:           "missing-ledger",
				Org:             proc.Org,
				Test:            proc.Test,
				Notes:           "Processor record has no matching ledger entry",
			})
			continue
		}

		matchedLedger[proc.ProcessorID] = true

		// Compare amounts
		ledgerAmount := int64(ledger.Amount)
		if proc.AmountCents != ledgerAmount {
			result.AmountMismatches++
			result.Details = append(result.Details, ReconDetail{
				ProcessorID:     proc.ProcessorID,
				PaymentType:     proc.PaymentType,
				ProcessorAmount: proc.AmountCents,
				LedgerAmount:    ledgerAmount,
				Currency:        proc.Currency,
				Match:           "amount-mismatch",
				Org:             proc.Org,
				Test:            proc.Test,
				Notes:           fmt.Sprintf("Amount mismatch: processor=%d ledger=%d", proc.AmountCents, ledgerAmount),
			})
			continue
		}

		// Matched to the cent
		result.Matched++
		result.Details = append(result.Details, ReconDetail{
			ProcessorID:     proc.ProcessorID,
			PaymentType:     proc.PaymentType,
			ProcessorAmount: proc.AmountCents,
			LedgerAmount:    ledgerAmount,
			Currency:        proc.Currency,
			Match:           "matched",
			Org:             proc.Org,
			Test:            proc.Test,
		})
	}

	// Find ledger entries with no processor record
	for ref, ledger := range ledgerByRef {
		if !matchedLedger[ref] {
			result.MissingOnProcessor++
			result.Details = append(result.Details, ReconDetail{
				ProcessorID:     ref,
				PaymentType:     "ledger-only",
				ProcessorAmount: 0,
				LedgerAmount:    int64(ledger.Amount),
				Currency:        string(ledger.Currency),
				Match:           "missing-processor",
				Org:             org,
				Test:            test,
				Notes:           "Ledger entry has no matching processor record",
			})
		}
	}

	// Sort details for deterministic output
	sort.Slice(result.Details, func(i, j int) bool {
		return result.Details[i].ProcessorID < result.Details[j].ProcessorID
	})

	// Persist the reconciliation result
	if err := s.saveReconResult(db, result); err != nil {
		result.Status = "failed"
		result.Error = err.Error()
	}

	return result, nil
}

// getProcessorRecords fetches stored processor records from the system namespace
func (s *ReconStore) getProcessorRecords(db *datastore.Datastore, provider Provider, org string, test bool, since time.Time) []*PaymentRecord {
	var records []*PaymentRecord
	q := db.Query("payment-record").
		Filter("Provider=", string(provider)).
		Filter("Org=", org).
		Filter("Test=", test).
		Filter("CreatedAt>=", since)

	_, _ = q.GetAll(&records)
	return records
}

// getLedgerRecords fetches ledger transactions from the org's namespace
func (s *ReconStore) getLedgerRecords(ctx context.Context, org string, test bool, since time.Time) []*transaction.Transaction {
	nsCtx := nscontext.WithNamespace(ctx, org)
	db := datastore.New(nsCtx)

	var records []*transaction.Transaction
	q := db.Query("transaction").
		Filter("CreatedAt>=", since).
		Filter("Test=", test)

	_, _ = q.GetAll(&records)
	return records
}

// ReconResultRecord persists a ReconResult in the system datastore namespace.
type ReconResultRecord struct {
	mixin.Model[ReconResultRecord]

	ResultID string    `json:"id"`
	Provider string    `json:"provider"`
	RunAt    time.Time `json:"runAt"`
	Payload  string    `json:"-" datastore:",noindex"`
}

func (r *ReconResultRecord) Kind() string                               { return "recon-result" }
func (r *ReconResultRecord) Load(ps []datastore.Property) error         { return datastore.LoadStruct(r, ps) }
func (r *ReconResultRecord) Save() (ps []datastore.Property, err error) { return datastore.SaveStruct(r) }
func (r *ReconResultRecord) Validator() *val.Validator                  { return nil }
func (r *ReconResultRecord) MintRequiresAuthorization() bool            { return false }

var _ mintauth.Guarded = (*ReconResultRecord)(nil)

// saveReconResult persists the reconciliation result in the system namespace.
func (s *ReconStore) saveReconResult(db *datastore.Datastore, result *ReconResult) error {
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	rec := &ReconResultRecord{}
	rec.Init(db)
	rec.SetId(result.ID)
	rec.ResultID = result.ID
	rec.Provider = string(result.Provider)
	rec.RunAt = result.RunAt
	rec.Payload = string(data)
	return rec.Put()
}

// GetReconResult retrieves a reconciliation result by ID from the system namespace.
func (s *ReconStore) GetReconResult(ctx context.Context, id string) (*ReconResult, error) {
	if id == "" {
		return nil, fmt.Errorf("reconciliation result id required")
	}
	db := datastore.New(nscontext.WithNamespace(ctx, "system"))
	var rows []*ReconResultRecord
	if _, err := db.Query("recon-result").Filter("ResultID=", id).Limit(1).GetAll(&rows); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("reconciliation result %q not found", id)
	}
	var out ReconResult
	if err := json.Unmarshal([]byte(rows[0].Payload), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListReconResults lists reconciliation results (newest first), optionally filtered by provider.
func (s *ReconStore) ListReconResults(ctx context.Context, provider Provider, limit int) ([]*ReconResult, error) {
	db := datastore.New(nscontext.WithNamespace(ctx, "system"))
	q := db.Query("recon-result")
	if provider != "" {
		q = q.Filter("Provider=", string(provider))
	}
	var rows []*ReconResultRecord
	if _, err := q.GetAll(&rows); err != nil {
		return nil, err
	}
	sort.Slice(rows, func(i, j int) bool {
		return rows[i].RunAt.After(rows[j].RunAt)
	})
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	out := make([]*ReconResult, 0, len(rows))
	for _, r := range rows {
		var parsed ReconResult
		if err := json.Unmarshal([]byte(r.Payload), &parsed); err == nil {
			out = append(out, &parsed)
		}
	}
	return out, nil
}

// AdminPaymentsResponse is the response for the SuperAdmin payments endpoint
type AdminPaymentsResponse struct {
	Status string            `json:"status"`
	Data   AdminPaymentsData `json:"data"`
	Error  string            `json:"error,omitempty"`
	Gaps   []string          `json:"gaps,omitempty"`
}

// AdminPaymentsData contains the paginated payments data
type AdminPaymentsData struct {
	Payments    []AdminPaymentSummary `json:"payments"`
	Total       int                   `json:"total"`
	Providers   []ProviderStatus      `json:"providers"`
	ReconStatus ReconStatusSummary    `json:"reconStatus"`
}

// AdminPaymentSummary is a summary view of a processor payment
type AdminPaymentSummary struct {
	ID          string      `json:"id"`
	Provider    Provider    `json:"provider"`
	ProcessorID string      `json:"processorId"`
	PaymentType PaymentType `json:"paymentType"`
	AmountCents int64       `json:"amountCents"`
	Currency    string      `json:"currency"`
	Status      string      `json:"status"`
	CreatedAt   time.Time   `json:"createdAt"`
	Org         string      `json:"org"`
	Test        bool        `json:"test"`
	ReconStatus string      `json:"reconStatus"` // matched, missing-ledger, missing-processor, amount-mismatch, unknown
}

// ProviderStatus shows the status of a provider's credentials
type ProviderStatus struct {
	Provider     Provider   `json:"provider"`
	Configured   bool       `json:"configured"`
	Error        string     `json:"error,omitempty"`
	LastIngested *time.Time `json:"lastIngested,omitempty"`
	LastRecon    *time.Time `json:"lastRecon,omitempty"`
}

// ReconStatusSummary summarizes the reconciliation state
type ReconStatusSummary struct {
	LastRun       *time.Time `json:"lastRun,omitempty"`
	Matched       int        `json:"matched"`
	MissingLedger int        `json:"missingLedger"`
	MissingProc   int        `json:"missingProcessor"`
	Mismatches    int        `json:"mismatches"`
	Status        string     `json:"status"`
}

// IsFloatGrant checks if a transaction is an admin grant/float that should be excluded from revenue
func IsFloatGrant(tx *transaction.Transaction) bool {
	// The 2026-07-12 $100,000 admin grant by z@hanzo.ai ("finance prepaid float — cutover")
	// plus the smaller 2026-07 admin grants (~$505)
	// These inflate books account 1010 "Square clearing" and liability 2000 "Customer wallet"
	// Must be excluded from revenue, MRR, ARR, paid invoices, and top-ups

	if tx == nil || tx.Metadata == nil {
		return false
	}

	// Check for the specific admin grant metadata
	if notes, ok := tx.Metadata["notes"].(string); ok {
		lowerNotes := strings.ToLower(notes)
		if strings.Contains(lowerNotes, "finance prepaid float") ||
			strings.Contains(lowerNotes, "admin grant") ||
			strings.Contains(lowerNotes, "cutover") {
			return true
		}
	}

	// Check for the specific amount and date pattern: $100,000 on 2026-07-12
	if tx.Amount == 10000000 && // 100,000 USD cents
		tx.CreatedAt.Year() == 2026 && tx.CreatedAt.Month() == 7 && tx.CreatedAt.Day() == 12 {
		return true
	}

	// Check for the smaller admin grants around 2026-07 (~$505 = 50500 cents)
	if tx.Amount >= 50000 && tx.Amount <= 51000 &&
		tx.CreatedAt.Year() == 2026 && tx.CreatedAt.Month() == 7 {
		if source, ok := tx.Metadata["source"].(string); ok && source == "admin" {
			return true
		}
		if event, ok := tx.Metadata["event"].(string); ok && strings.Contains(event, "grant") {
			return true
		}
	}

	// Check for account 1010 "Square clearing" or liability 2000 "Customer wallet" patterns
	if tags := tx.Tags; strings.Contains(tags, "1010") || strings.Contains(tags, "square-clearing") {
		return true
	}
	if tags := tx.Tags; strings.Contains(tags, "2000") || strings.Contains(tags, "customer-wallet") {
		// Only if it's a deposit from admin grant, not actual customer payment
		if source, ok := tx.Metadata["source"].(string); ok && source == "admin" {
			return true
		}
	}

	return false
}

// FilterRevenueTransactions filters out float grants from a list of transactions
func FilterRevenueTransactions(txs []*transaction.Transaction) []*transaction.Transaction {
	result := make([]*transaction.Transaction, 0, len(txs))
	for _, tx := range txs {
		if !IsFloatGrant(tx) {
			result = append(result, tx)
		}
	}
	return result
}
