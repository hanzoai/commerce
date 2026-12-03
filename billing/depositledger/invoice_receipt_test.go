package depositledger

import (
	"context"
	"testing"
	"time"

	"github.com/hanzoai/commerce/billing/depositwatch"
	"github.com/hanzoai/commerce/models/billinginvoice"
	"github.com/hanzoai/commerce/models/cryptopaymentintent"
	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/types"
	"github.com/hanzoai/commerce/util/test/ae"
)

func listAllInvoices(t *testing.T, org, userID string) []*billinginvoice.BillingInvoice {
	t.Helper()
	db := orgDB(org)
	out := make([]*billinginvoice.BillingInvoice, 0)
	if _, err := billinginvoice.Query(db).Filter("UserId=", userID).GetAll(&out); err != nil {
		t.Fatalf("query billinginvoice: %v", err)
	}
	return out
}

func TestCredit_EmitsPaidInvoiceIdempotently(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	seedOrg(t, "hanzo")
	db := orgDB("hanzo")
	in := cryptopaymentintent.New(db)
	in.Currency = "usd"
	in.Chain = cryptopaymentintent.Base
	in.Token = "usdc"
	in.Amount = 25000
	in.DepositAddress = testAddr
	in.CustomerRef = "payer-receipt-1"
	in.Status = cryptopaymentintent.Pending
	in.ExpiresAt = time.Now().Add(24 * time.Hour)
	in.Defaults()
	if err := in.Create(); err != nil {
		t.Fatalf("create intent: %v", err)
	}

	credit := depositwatch.Credit{
		Org:           "hanzo",
		Subject:       "payer-receipt-1",
		IntentID:      in.Id(),
		Chain:         "base",
		Token:         "usdc",
		AmountCents:   25000,
		Units:         "250.00",
		PegRate:       "1.00",
		TxHash:        "0xabc123receipt",
		Block:         100,
		Confirmations: 20,
		DedupKey:      "base:0xabc123receipt:0",
	}

	store := intentStore{}
	written, err := store.Credit(context.Background(), credit)
	if err != nil {
		t.Fatalf("first Credit: %v", err)
	}
	if !written {
		t.Fatalf("expected first Credit to write transaction")
	}

	invs := listAllInvoices(t, "hanzo", "payer-receipt-1")
	if len(invs) != 1 {
		t.Fatalf("expected 1 paid receipt invoice, got %d", len(invs))
	}
	inv := invs[0]
	if inv.Status != billinginvoice.Paid {
		t.Fatalf("status = %q, want paid", inv.Status)
	}
	if inv.AmountDue != 25000 || inv.AmountPaid != 25000 || inv.Subtotal != 25000 {
		t.Fatalf("amounts = due:%d paid:%d sub:%d, want 25000", inv.AmountDue, inv.AmountPaid, inv.Subtotal)
	}
	if inv.PaymentMethod != "crypto" {
		t.Fatalf("paymentMethod = %q, want crypto", inv.PaymentMethod)
	}
	if inv.PaymentRef != in.Id() {
		t.Fatalf("paymentRef = %q, want deposit ID %q", inv.PaymentRef, in.Id())
	}
	if inv.PaidAt.IsZero() {
		t.Fatal("expected non-zero PaidAt")
	}
	if inv.Number != 1 || inv.NumberStr != "INV-0001" {
		t.Fatalf("invoice number = %d / %q, want 1 / INV-0001", inv.Number, inv.NumberStr)
	}
	if len(inv.LineItems) != 1 {
		t.Fatalf("expected 1 line item, got %d", len(inv.LineItems))
	}
	if got, want := inv.LineItems[0].Description, "Crypto deposit (USDC · Base)"; got != want {
		t.Fatalf("line description = %q, want %q", got, want)
	}

	// Verify GetById resolves the deterministic string key (used by GET /v1/billing/invoices/:id/pdf).
	byID := billinginvoice.New(db)
	if err := byID.GetById(inv.Id()); err != nil {
		t.Fatalf("GetById(%q) failed: %v", inv.Id(), err)
	}
	if byID.PaymentRef != in.Id() {
		t.Fatalf("GetById paymentRef = %q, want %q", byID.PaymentRef, in.Id())
	}

	// Retry 1: exact same credit replay MUST NOT duplicate invoice.
	written2, err := store.Credit(context.Background(), credit)
	if err != nil {
		t.Fatalf("replay Credit: %v", err)
	}
	if written2 {
		t.Fatalf("expected replay Credit written=false")
	}

	// Retry 2: even a different DedupKey on the same IntentID MUST NOT duplicate invoice.
	creditRetry := credit
	creditRetry.DedupKey = "kraken:ref-retry-1"
	if _, err := store.Credit(context.Background(), creditRetry); err != nil {
		t.Fatalf("second-key Credit: %v", err)
	}

	invsAfter := listAllInvoices(t, "hanzo", "payer-receipt-1")
	if len(invsAfter) != 1 {
		t.Fatalf("expected idempotent 1 invoice after retries, got %d", len(invsAfter))
	}
	if invsAfter[0].Id() != inv.Id() || invsAfter[0].NumberStr != inv.NumberStr {
		t.Fatalf("invoice mutated across retries: got %q (%q), want %q (%q)",
			invsAfter[0].Id(), invsAfter[0].NumberStr, inv.Id(), inv.NumberStr)
	}
}

func TestCredit_EmitsPlanNamedInvoiceWhenPlanMetadataPresent(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	seedOrg(t, "hanzo")
	db := orgDB("hanzo")
	in := cryptopaymentintent.New(db)
	in.Currency = "usd"
	in.Chain = cryptopaymentintent.Base
	in.Token = "usdc"
	in.Amount = 25000
	in.DepositAddress = testAddr
	in.CustomerRef = "payer-founders-1"
	in.Status = cryptopaymentintent.Pending
	in.ExpiresAt = time.Now().Add(24 * time.Hour)
	in.Metadata = types.Map{"planId": "founders-edition"}
	in.Defaults()
	if err := in.Create(); err != nil {
		t.Fatalf("create intent: %v", err)
	}

	prev := planActivator
	planActivator = nil
	defer func() { planActivator = prev }()

	if _, err := (intentStore{}).Credit(context.Background(), depositwatch.Credit{
		Org:           "hanzo",
		Subject:       "payer-founders-1",
		IntentID:      in.Id(),
		Chain:         "base",
		Token:         "usdc",
		AmountCents:   25000,
		Units:         "250.00",
		PegRate:       "1.00",
		TxHash:        "0xfounders1",
		Block:         200,
		Confirmations: 20,
		DedupKey:      "base:0xfounders1:0",
	}); err != nil {
		t.Fatalf("Credit: %v", err)
	}

	invs := listAllInvoices(t, "hanzo", "payer-founders-1")
	if len(invs) != 1 {
		t.Fatalf("expected 1 invoice, got %d", len(invs))
	}
	if got, want := invs[0].LineItems[0].Description, "Founders Edition (USDC · Base)"; got != want {
		t.Fatalf("line description = %q, want %q", got, want)
	}
}

func TestCredit_DoesNotDuplicateWhenPlanActivatorInvoiced(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	seedOrg(t, "hanzo")
	db := orgDB("hanzo")
	in := cryptopaymentintent.New(db)
	in.Currency = "usd"
	in.Chain = cryptopaymentintent.Base
	in.Token = "usdc"
	in.Amount = 25000
	in.DepositAddress = testAddr
	in.CustomerRef = "payer-plan-dedup"
	in.Status = cryptopaymentintent.Pending
	in.ExpiresAt = time.Now().Add(24 * time.Hour)
	in.Metadata = types.Map{"planId": "founders-edition", "chargeCents": int64(25000)}
	in.Defaults()
	if err := in.Create(); err != nil {
		t.Fatalf("create intent: %v", err)
	}

	prev := planActivator
	planActivator = func(_ context.Context, orgName, subject string, intent *cryptopaymentintent.CryptoPaymentIntent, depositedCents int64, txHash string) (string, int64, error) {
		inv := billinginvoice.New(orgDB(orgName))
		inv.UserId = subject
		inv.SubscriptionId = "sub_founders_1"
		inv.Currency = currency.USD
		inv.LineItems = []billinginvoice.LineItem{{
			Id:          "li_plan_founders",
			Type:        billinginvoice.LineSubscription,
			Description: "Founders Edition subscription",
			Quantity:    1,
			UnitPrice:   25000,
			Amount:      25000,
			Currency:    currency.USD,
		}}
		inv.RecalculateSubtotal()
		inv.SetNumber(1)
		_ = inv.Finalize()
		_ = inv.MarkPaid("crypto", intent.Id())
		if err := inv.Create(); err != nil {
			return "", 0, err
		}
		return "sub_founders_1", 25000, nil
	}
	defer func() { planActivator = prev }()

	if _, err := (intentStore{}).Credit(context.Background(), depositwatch.Credit{
		Org:           "hanzo",
		Subject:       "payer-plan-dedup",
		IntentID:      in.Id(),
		Chain:         "base",
		Token:         "usdc",
		AmountCents:   25000,
		Units:         "250.00",
		PegRate:       "1.00",
		TxHash:        "0xplan1",
		Block:         201,
		Confirmations: 20,
		DedupKey:      "base:0xplan1:0",
	}); err != nil {
		t.Fatalf("Credit: %v", err)
	}

	invs := listAllInvoices(t, "hanzo", "payer-plan-dedup")
	if len(invs) != 1 {
		t.Fatalf("expected single subscription invoice without duplicate, got %d", len(invs))
	}
	if invs[0].SubscriptionId != "sub_founders_1" {
		t.Fatalf("unexpected subscriptionId = %q", invs[0].SubscriptionId)
	}
}
