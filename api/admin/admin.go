// Package admin implements the SuperAdmin-only admin endpoints for commerce.
package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/zap-proto/zip"

	"github.com/hanzoai/commerce/api/billing"
	"github.com/hanzoai/commerce/billing/reconciliation"
	"github.com/hanzoai/commerce/middleware"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/transaction"
	"github.com/hanzoai/commerce/payment/processor"
	"github.com/hanzoai/commerce/payment/providers/square"
	"github.com/hanzoai/commerce/payment/providers/paypal"
	"github.com/hanzoai/commerce/util/json/http"
	"github.com/hanzoai/commerce/util/permission"
	"github.com/hanzoai/commerce/util/nscontext"
)

// Route registers the SuperAdmin admin endpoints
func Route(r *zip.Group, args ...zip.Handler) {
	adminRequired := middleware.TokenRequired(permission.Admin)

	admin := r.Group("admin")
	admin.Use(adminRequired)

	// SuperAdmin-only payments proxy endpoint
	admin.Raw(http.MethodGet, "/payments", GetPayments)

	// Reconciliation endpoints
	admin.Raw(http.MethodGet, "/reconciliation", ListReconciliations)
	admin.Raw(http.MethodGet, "/reconciliation/:id", GetReconciliation)
	admin.Raw(http.MethodPost, "/reconciliation/run", RunReconciliation)
}

// GetPayments is the SuperAdmin-only, read-only endpoint that lists real processor
// payments, refunds, settlements and payouts by calling the processor APIs with the
// credentials commerce already uses for charges.
//
// GET /v1/admin/payments?provider=square|paypal|circle|crypto&org=<org>&test=true|false&since=2026-01-01&limit=100&page=1
func GetPayments(c *zip.Ctx) error {
	// Enforce SuperAdmin
	if !middleware.RequirePlatformAdmin(c) {
		return nil // 403 already sent
	}

	providerStr := strings.ToLower(strings.TrimSpace(c.Query("provider")))
	org := strings.TrimSpace(c.Query("org"))
	test := strings.EqualFold(c.Query("test"), "true")
	sinceStr := strings.TrimSpace(c.Query("since"))
	limit := parseLimit(c.Query("limit"), 100)
	page := parsePage(c.Query("page"), 1)

	var provider reconciliation.Provider
	switch providerStr {
	case "square":
		provider = reconciliation.ProviderSquare
	case "paypal":
		provider = reconciliation.ProviderPayPal
	case "circle":
		provider = reconciliation.ProviderCircle
	case "crypto":
		provider = reconciliation.ProviderCrypto
	case "":
		// No provider filter - return all
		provider = ""
	default:
		return http.Fail(c, 400, "invalid provider: must be square, paypal, circle, or crypto", nil)
	}

	since := time.Time{}
	if sinceStr != "" {
		if t, err := time.Parse("2006-01-02", sinceStr); err == nil {
			since = t
		} else if t, err := time.Parse(time.RFC3339, sinceStr); err == nil {
			since = t
		} else {
			return http.Fail(c, 400, "invalid since: use YYYY-MM-DD or RFC3339", nil)
		}
	}
	if since.IsZero() {
		since = time.Now().AddDate(0, -1, 0) // default to 1 month ago
	}

	// Get the org context
	ctx := c.Context()
	if org != "" {
		ctx = nscontext.WithNamespace(ctx, org)
	}

	// Fetch payments from processor(s)
	payments, gaps := fetchProcessorPayments(ctx, provider, org, test, since, limit, page)

	// Get reconciliation status
	reconStatus := getReconStatus(ctx, provider, org, test)

	// Get provider statuses
	providers := getProviderStatuses(ctx, org, test)

	response := reconciliation.AdminPaymentsResponse{
		Status: "ok",
		Data: reconciliation.AdminPaymentsData{
			Payments:    payments,
			Total:       len(payments), // In reality, we'd get total count from processor
			Providers:   providers,
			ReconStatus: reconStatus,
		},
		Gaps: gaps,
	}

	return c.JSON(200, response)
}

// fetchProcessorPayments pulls payments from the specified processor(s)
func fetchProcessorPayments(ctx context.Context, provider reconciliation.Provider, org string, test bool, since time.Time, limit, page int) ([]reconciliation.AdminPaymentSummary, []string) {
	var allPayments []reconciliation.AdminPaymentSummary
	var gaps []string

	providers := []reconciliation.Provider{}
	if provider != "" {
		providers = []reconciliation.Provider{provider}
	} else {
		providers = []reconciliation.Provider{
			reconciliation.ProviderSquare,
			reconciliation.ProviderPayPal,
			reconciliation.ProviderCircle,
			reconciliation.ProviderCrypto,
		}
	}

	for _, p := range providers {
		client := getProcessorClient(p, org)
		if client == nil || !client.IsConfigured(org) {
			gaps = append(gaps, string(p)+" not configured in this deployment")
			continue
		}

		// Fetch all types of records
		payments, err := client.FetchPayments(ctx, org, test, since)
		if err != nil {
			gaps = append(gaps, string(p)+" payments: "+err.Error())
		} else {
			allPayments = append(allPayments, toAdminSummary(payments)...)
		}

		settlements, err := client.FetchSettlements(ctx, org, test, since)
		if err != nil {
			gaps = append(gaps, string(p)+" settlements: "+err.Error())
		} else {
			allPayments = append(allPayments, toAdminSummary(settlements)...)
		}

		payouts, err := client.FetchPayouts(ctx, org, test, since)
		if err != nil {
			gaps = append(gaps, string(p)+" payouts: "+err.Error())
		} else {
			allPayments = append(allPayments, toAdminSummary(payouts)...)
		}

		refunds, err := client.FetchRefunds(ctx, org, test, since)
		if err != nil {
			gaps = append(gaps, string(p)+" refunds: "+err.Error())
		} else {
			allPayments = append(allPayments, toAdminSummary(refunds)...)
		}
	}

	// Sort by createdAt desc
	sort.Slice(allPayments, func(i, j int) bool {
		return allPayments[i].CreatedAt.After(allPayments[j].CreatedAt)
	})

	// Paginate
	start := (page - 1) * limit
	if start >= len(allPayments) {
		return []reconciliation.AdminPaymentSummary{}, gaps
	}
	end := start + limit
	if end > len(allPayments) {
		end = len(allPayments)
	}

	return allPayments[start:end], gaps
}

// toAdminSummary converts processor payments to admin summary
func toAdminSummary(payments []reconciliation.ProcessorPayment) []reconciliation.AdminPaymentSummary {
	result := make([]reconciliation.AdminPaymentSummary, len(payments))
	for i, p := range payments {
		result[i] = reconciliation.AdminPaymentSummary{
			ID:           string(p.Provider) + ":" + p.ProcessorID,
			Provider:     p.Provider,
			ProcessorID:  p.ProcessorID,
			PaymentType:  p.PaymentType,
			AmountCents:  p.AmountCents,
			Currency:     p.Currency,
			Status:       p.Status,
			CreatedAt:    p.CreatedAt,
			Org:          p.Org,
			Test:         p.Test,
			ReconStatus:  "unknown", // Would be filled from recon results
		}
	}
	return result
}

// getProcessorClient returns a processor client for the given provider
func getProcessorClient(provider reconciliation.Provider, org string) reconciliation.ProcessorClient {
	return reconciliation.GetProcessorClient(provider, org)
}

// getProviderStatuses returns the status of each provider's credentials
func getProviderStatuses(ctx context.Context, org string, test bool) []reconciliation.ProviderStatus {
	providers := []reconciliation.Provider{
		reconciliation.ProviderSquare,
		reconciliation.ProviderPayPal,
		reconciliation.ProviderCircle,
		reconciliation.ProviderCrypto,
	}

	result := make([]reconciliation.ProviderStatus, 0, len(providers))
	for _, p := range providers {
		client := getProcessorClient(p, org)
		if client != nil && client.IsConfigured(org) {
			result = append(result, reconciliation.ProviderStatus{
				Provider:   p,
				Configured: true,
			})
		} else {
			result = append(result, reconciliation.ProviderStatus{
				Provider:   p,
				Configured: false,
				Error:      string(p) + " credentials not configured",
			})
		}
	}
	return result
}

// getReconStatus returns the reconciliation status summary
func getReconStatus(ctx context.Context, provider reconciliation.Provider, org string, test bool) reconciliation.ReconStatusSummary {
	store := reconciliation.NewReconStore()
	// Would fetch latest recon result
	return reconciliation.ReconStatusSummary{
		Status: "unknown",
	}
}

// parseLimit parses and clamps the limit parameter
func parseLimit(s string, defaultVal int) int {
	if s == "" {
		return defaultVal
	}
	var n int
	_, err := fmt.Sscanf(s, "%d", &n)
	if err != nil || n <= 0 {
		return defaultVal
	}
	if n > 500 {
		return 500
	}
	return n
}

// parsePage parses the page parameter
func parsePage(s string, defaultVal int) int {
	if s == "" {
		return defaultVal
	}
	var n int
	_, err := fmt.Sscanf(s, "%d", &n)
	if err != nil || n <= 0 {
		return defaultVal
	}
	return n
}

// ListReconciliations lists reconciliation runs
func ListReconciliations(c *zip.Ctx) error {
	if !middleware.RequirePlatformAdmin(c) {
		return nil
	}

	providerStr := strings.ToLower(strings.TrimSpace(c.Query("provider")))
	limit := parseLimit(c.Query("limit"), 50)

	var provider reconciliation.Provider
	if providerStr != "" {
		switch providerStr {
		case "square":
			provider = reconciliation.ProviderSquare
		case "paypal":
			provider = reconciliation.ProviderPayPal
		case "circle":
			provider = reconciliation.ProviderCircle
		case "crypto":
			provider = reconciliation.ProviderCrypto
		default:
			return http.Fail(c, 400, "invalid provider", nil)
		}
	}

	store := reconciliation.NewReconStore()
	results, err := store.ListReconResults(c.Context(), provider, limit)
	if err != nil {
		return http.Fail(c, 500, "failed to list reconciliations", err)
	}

	return c.JSON(200, map[string]any{
		"status": "ok",
		"data":   results,
	})
}

// GetReconciliation gets a specific reconciliation result
func GetReconciliation(c *zip.Ctx) error {
	if !middleware.RequirePlatformAdmin(c) {
		return nil
	}

	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		return http.Fail(c, 400, "reconciliation id required", nil)
	}

	store := reconciliation.NewReconStore()
	result, err := store.GetReconResult(c.Context(), id)
	if err != nil {
		return http.Fail(c, 404, "reconciliation not found", err)
	}

	return c.JSON(200, map[string]any{
		"status": "ok",
		"data":   result,
	})
}

// RunReconciliation triggers a manual reconciliation run
func RunReconciliation(c *zip.Ctx) error {
	if !middleware.RequirePlatformAdmin(c) {
		return nil
	}

	var req struct {
		Provider string `json:"provider"`
		Org      string `json:"org"`
		Test     bool   `json:"test"`
		Since    string `json:"since"`
	}

	if err := c.Bind(&req); err != nil {
		return http.Fail(c, 400, "invalid request", err)
	}

	provider := reconciliation.Provider(strings.ToLower(strings.TrimSpace(req.Provider)))
	org := strings.TrimSpace(req.Org)
	test := req.Test

	since := time.Time{}
	if req.Since != "" {
		if t, err := time.Parse("2006-01-02", req.Since); err == nil {
			since = t
		} else if t, err := time.Parse(time.RFC3339, req.Since); err == nil {
			since = t
		}
	}
	if since.IsZero() {
		since = time.Now().AddDate(0, -1, 0)
	}

	ctx := c.Context()
	if org != "" {
		ctx = nscontext.WithNamespace(ctx, org)
	}

	store := reconciliation.NewReconStore()
	result, err := store.Reconcile(ctx, provider, org, test, since)
	if err != nil {
		return http.Fail(c, 500, "reconciliation failed", err)
	}

	return c.JSON(200, map[string]any{
		"status": "ok",
		"data":   result,
	})
}
