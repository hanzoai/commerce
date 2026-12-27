package ledger

import (
	"context"
	"strconv"
	"testing"
)

func BenchmarkMemLedgerGetBalance(b *testing.B) {
	ctx := context.Background()
	l := NewMemLedger()
	acct, err := l.EnsureAccount(ctx, "hanzo", "customer_balance:alice", Liability, "usd")
	if err != nil {
		b.Fatal(err)
	}
	if _, err := l.RecordPayment(ctx, "hanzo", "pi_seed", 10000, "usd", "alice", 290); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := l.GetBalance(ctx, acct.ID, "usd"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkMemLedgerPostEntry(b *testing.B) {
	ctx := context.Background()
	l := NewMemLedger()
	cash, err := l.EnsureAccount(ctx, "hanzo", "platform:cash", Asset, "usd")
	if err != nil {
		b.Fatal(err)
	}
	cust, err := l.EnsureAccount(ctx, "hanzo", "customer_balance:alice", Liability, "usd")
	if err != nil {
		b.Fatal(err)
	}
	keys := make([]string, 1024)
	for i := range keys {
		keys[i] = "idem-" + strconv.Itoa(i)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		e := &Entry{
			TenantID:       "hanzo",
			IdempotencyKey: keys[i&1023] + "-" + strconv.Itoa(i),
			Description:    "usage debit",
			Postings: []Posting{
				{AccountID: cash.ID, Amount: 500, Currency: "usd"},
				{AccountID: cust.ID, Amount: -500, Currency: "usd"},
			},
		}
		if err := l.PostEntry(ctx, e); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkMemLedgerRecordPayment(b *testing.B) {
	ctx := context.Background()
	l := NewMemLedger()
	if _, err := l.RecordPayment(ctx, "hanzo", "pi_warmup", 5000, "usd", "alice", 145); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := l.RecordPayment(ctx, "hanzo", "pi_"+strconv.Itoa(i), 5000, "usd", "alice", 145); err != nil {
			b.Fatal(err)
		}
	}
}
