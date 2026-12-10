package depositledger

import (
	"context"
	"testing"
	"time"

	"hanzo.ai/commerce/billing/depositwatch"
	"hanzo.ai/commerce/models/cryptopaymentintent"
	"hanzo.ai/commerce/util/test/ae"
)

func TestSyncOnce_ExpiresStalePendingIntents(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()

	now := time.Now().UTC().Truncate(time.Second)
	seedOrg(t, "exp-org-a")
	seedOrg(t, "exp-org-b")

	// 1. <24h pending intent -> MUST stay pending
	fresh := seedIntent(t, "exp-org-a", "exp-org-a/fresh", "0x1111111111111111111111111111111111111111")
	fresh.ExpiresAt = now.Add(2 * time.Hour)
	if err := fresh.Update(); err != nil {
		t.Fatalf("update fresh: %v", err)
	}

	// 2. >=24h pending intent (ExpiresAt passed) -> MUST be auto-expired on SyncOnce
	staleByExpires := seedIntent(t, "exp-org-a", "exp-org-a/stale1", "0x2222222222222222222222222222222222222222")
	staleByExpires.ExpiresAt = now.Add(-1 * time.Minute)
	if err := staleByExpires.Update(); err != nil {
		t.Fatalf("update staleByExpires: %v", err)
	}

	// 3. >=24h pending intent with zero ExpiresAt and CreatedAt + 24h <= now -> MUST be auto-expired on SyncOnce
	staleByCreated := seedIntent(t, "exp-org-b", "exp-org-b/stale2", "0x3333333333333333333333333333333333333333")
	staleByCreated.ExpiresAt = time.Time{}
	staleByCreated.CreatedAt = now.Add(-25 * time.Hour)
	if err := staleByCreated.Update(); err != nil {
		t.Fatalf("update staleByCreated: %v", err)
	}

	// 4. Already-credited / succeeded intent older than 24h -> MUST NEVER be touched
	credited := seedIntent(t, "exp-org-a", "exp-org-a/credited", "0x4444444444444444444444444444444444444444")
	credited.Status = cryptopaymentintent.Succeeded
	credited.TxHash = "0xdeadbeef"
	credited.SettlementAmount = 25000
	credited.ExpiresAt = now.Add(-48 * time.Hour)
	if err := credited.Update(); err != nil {
		t.Fatalf("update credited: %v", err)
	}

	// 5. Confirming (sighted) intent older than 24h -> MUST NEVER be touched
	confirming := seedIntent(t, "exp-org-b", "exp-org-b/confirming", "0x5555555555555555555555555555555555555555")
	confirming.Status = cryptopaymentintent.Confirming
	confirming.TxHash = "0xcafebabe"
	confirming.Confirmations = 3
	confirming.ExpiresAt = now.Add(-48 * time.Hour)
	if err := confirming.Update(); err != nil {
		t.Fatalf("update confirming: %v", err)
	}

	// Run SyncOnce with a controlled clock at `now`
	chain := &fakeChain{head: 1000}
	svc, err := New(
		accountsOf(testEnv()),
		WithReader(func(depositwatch.Asset) (depositwatch.Reader, error) { return chain, nil }),
		WithClock(func() time.Time { return now }),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := svc.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}

	// Reload and assert persisted datastore state for every intent
	reload := func(org, id string) *cryptopaymentintent.CryptoPaymentIntent {
		t.Helper()
		got := cryptopaymentintent.New(orgDB(org))
		if err := got.GetById(id); err != nil {
			t.Fatalf("reload %s/%s: %v", org, id, err)
		}
		return got
	}

	if got := reload("exp-org-a", fresh.Id()); got.Status != cryptopaymentintent.Pending {
		t.Fatalf("fresh intent status = %s, want pending", got.Status)
	}

	if got := reload("exp-org-a", staleByExpires.Id()); got.Status != cryptopaymentintent.Expired {
		t.Fatalf("staleByExpires status = %s, want expired", got.Status)
	} else if !got.CancelledAt.Equal(now) {
		t.Fatalf("staleByExpires cancelledAt = %v, want %v", got.CancelledAt, now)
	} else if got.UpdatedAt.IsZero() {
		t.Fatal("staleByExpires updatedAt must be persisted")
	}

	if got := reload("exp-org-b", staleByCreated.Id()); got.Status != cryptopaymentintent.Expired {
		t.Fatalf("staleByCreated status = %s, want expired", got.Status)
	} else if !got.CancelledAt.Equal(now) {
		t.Fatalf("staleByCreated cancelledAt = %v, want %v", got.CancelledAt, now)
	}

	if got := reload("exp-org-a", credited.Id()); got.Status != cryptopaymentintent.Succeeded || got.SettlementAmount != 25000 || !got.CancelledAt.IsZero() {
		t.Fatalf("credited intent was mutated: status=%s settlement=%d cancelledAt=%v", got.Status, got.SettlementAmount, got.CancelledAt)
	}

	if got := reload("exp-org-b", confirming.Id()); got.Status != cryptopaymentintent.Confirming || got.TxHash != "0xcafebabe" || !got.CancelledAt.IsZero() {
		t.Fatalf("confirming intent was mutated: status=%s txHash=%s cancelledAt=%v", got.Status, got.TxHash, got.CancelledAt)
	}

	// Second sweep at same timestamp is an idempotent no-op
	n, err := ExpireStalePending(context.Background(), now)
	if err != nil {
		t.Fatalf("second ExpireStalePending: %v", err)
	}
	if n != 0 {
		t.Fatalf("expected 0 newly expired on second pass, got %d", n)
	}
}

type countingExpiringStore struct {
	depositwatch.Store
	expireCalls int
}

func (s *countingExpiringStore) WatchedAll(ctx context.Context) (map[string][]depositwatch.Watched, error) {
	if aw, ok := s.Store.(depositwatch.AllWatchedStore); ok {
		return aw.WatchedAll(ctx)
	}
	return map[string][]depositwatch.Watched{}, nil
}

func (s *countingExpiringStore) ExpireStalePending(ctx context.Context, now time.Time) (int, error) {
	s.expireCalls++
	return 0, nil
}

func TestSyncOnce_ThrottlesExpireStalePending(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()

	now := time.Now().UTC().Truncate(time.Second)
	st := &countingExpiringStore{Store: intentStore{}}
	chain := &fakeChain{head: 1000}

	svc, err := New(
		accountsOf(testEnv()),
		WithStore(st),
		WithReader(func(depositwatch.Asset) (depositwatch.Reader, error) { return chain, nil }),
		WithClock(func() time.Time { return now }),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// First SyncOnce runs ExpireStalePending.
	if _, err := svc.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce #1: %v", err)
	}
	if st.expireCalls != 1 {
		t.Fatalf("expireCalls after #1 = %d, want 1", st.expireCalls)
	}

	// Second SyncOnce 30s later must skip ExpireStalePending.
	now = now.Add(30 * time.Second)
	if _, err := svc.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce #2: %v", err)
	}
	if st.expireCalls != 1 {
		t.Fatalf("expireCalls after #2 = %d, want 1 (throttled)", st.expireCalls)
	}

	// Third SyncOnce >=5m later runs ExpireStalePending again.
	now = now.Add(expireSyncInterval)
	if _, err := svc.SyncOnce(context.Background()); err != nil {
		t.Fatalf("SyncOnce #3: %v", err)
	}
	if st.expireCalls != 2 {
		t.Fatalf("expireCalls after #3 = %d, want 2", st.expireCalls)
	}
}
