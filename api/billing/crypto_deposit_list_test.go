package billing

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/billinginvoice"
	"github.com/hanzoai/commerce/models/cryptopaymentintent"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/util/test/ae"
)

func TestListCryptoDeposits_ScopedAndOrdered(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	org := organization.New(datastore.New(context.Background()))
	org.Name = "hanzo-list-test"
	org.Live = true
	if err := org.Create(); err != nil {
		t.Fatalf("create org: %v", err)
	}

	db := datastore.New(org.Namespaced(context.Background()))

	older := cryptopaymentintent.New(db)
	older.Currency = "usd"
	older.Chain = cryptopaymentintent.Base
	older.Token = "usdc"
	older.Amount = 25000
	older.DepositAddress = "0x1111111111111111111111111111111111111111"
	older.CustomerRef = "payer-a"
	older.Status = cryptopaymentintent.Pending
	older.ExpiresAt = time.Now().Add(24 * time.Hour)
	older.Defaults()
	if err := older.Create(); err != nil {
		t.Fatalf("create older: %v", err)
	}

	time.Sleep(5 * time.Millisecond)

	newer := cryptopaymentintent.New(db)
	newer.Currency = "usd"
	newer.Chain = cryptopaymentintent.Solana
	newer.Token = "usdc"
	newer.Amount = 9900
	newer.DepositAddress = "So11111111111111111111111111111111111111112"
	newer.CustomerRef = "payer-a"
	newer.Status = cryptopaymentintent.Confirming
	newer.Confirmations = 4
	newer.TxHash = "0xtxconfirming"
	newer.ExpiresAt = time.Now().Add(24 * time.Hour)
	newer.Defaults()
	if err := newer.Create(); err != nil {
		t.Fatalf("create newer: %v", err)
	}

	foreign := cryptopaymentintent.New(db)
	foreign.Currency = "usd"
	foreign.Chain = cryptopaymentintent.Base
	foreign.Token = "usdc"
	foreign.Amount = 50000
	foreign.DepositAddress = "0x2222222222222222222222222222222222222222"
	foreign.CustomerRef = "payer-b"
	foreign.Status = cryptopaymentintent.Pending
	foreign.ExpiresAt = time.Now().Add(24 * time.Hour)
	foreign.Defaults()
	if err := foreign.Create(); err != nil {
		t.Fatalf("create foreign: %v", err)
	}

	list, err := ListCryptoDeposits(context.Background(), org, "payer-a", 20)
	if err != nil {
		t.Fatalf("ListCryptoDeposits: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 deposits for payer-a, got %d", len(list))
	}
	if list[0].ID != newer.Id() || list[1].ID != older.Id() {
		t.Fatalf("expected newest-first order [%s, %s], got [%s, %s]", newer.Id(), older.Id(), list[0].ID, list[1].ID)
	}
	if list[0].Status != "confirming" || list[0].Confirmations != 4 || list[0].TxHash != "0xtxconfirming" {
		t.Fatalf("unexpected newer deposit fields: %+v", list[0])
	}
	if list[0].CreatedAt == "" || list[1].CreatedAt == "" {
		t.Fatalf("expected createdAt on deposits: %+v", list)
	}

	limited, err := ListCryptoDeposits(context.Background(), org, "payer-a", 1)
	if err != nil {
		t.Fatalf("ListCryptoDeposits limit=1: %v", err)
	}
	if len(limited) != 1 || limited[0].ID != newer.Id() {
		t.Fatalf("limit=1 returned %+v", limited)
	}
}

func TestInvoicePDF_RendersCryptoDepositReceipt(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	org := organization.New(datastore.New(context.Background()))
	org.Name = "hanzo-pdf-test"
	org.FullName = "Hanzo Test Org"
	org.Live = true
	if err := org.Create(); err != nil {
		t.Fatalf("create org: %v", err)
	}

	db := datastore.New(org.Namespaced(context.Background()))
	inv := billinginvoice.New(db)
	inv.Parent = nil
	if err := inv.SetKey(db.NewKey("billing-invoice", "cdepinv_0123456789abcdef0123456789abcdef", 0, nil)); err != nil {
		t.Fatalf("set key: %v", err)
	}
	inv.UserId = "payer-pdf"
	inv.Currency = currency.USD
	inv.ClientRef = "QkJu6VmAXYOT8"
	inv.LineItems = []billinginvoice.LineItem{{
		Id:          "li_cdep_QkJu6VmAXYOT8",
		Type:        billinginvoice.LineOneOff,
		Description: "Crypto deposit (USDC · Base)",
		Quantity:    1,
		UnitPrice:   25000,
		Amount:      25000,
		Currency:    currency.USD,
	}}
	inv.RecalculateSubtotal()
	inv.SetNumber(7)
	if err := inv.Finalize(); err != nil {
		t.Fatalf("finalize: %v", err)
	}
	if err := inv.MarkPaid("crypto", "QkJu6VmAXYOT8"); err != nil {
		t.Fatalf("mark paid: %v", err)
	}
	if err := inv.Create(); err != nil {
		t.Fatalf("create invoice: %v", err)
	}

	invs, err := ListInvoices(context.Background(), org, "payer-pdf", "", "", "", 20, 0)
	if err != nil {
		t.Fatalf("ListInvoices: %v", err)
	}
	if len(invs) != 1 || invs[0].ID != inv.Id() || invs[0].Status != billinginvoice.Paid {
		t.Fatalf("ListInvoices unexpected: %+v", invs)
	}

	doc, err := InvoicePDF(context.Background(), org, inv.Id(), "hanzo")
	if err != nil {
		t.Fatalf("InvoicePDF: %v", err)
	}
	if doc.Filename != "INV-0007" {
		t.Fatalf("filename = %q, want INV-0007", doc.Filename)
	}
	if !bytes.HasPrefix(doc.Body, []byte("%PDF-")) {
		t.Fatalf("PDF missing header")
	}
}
