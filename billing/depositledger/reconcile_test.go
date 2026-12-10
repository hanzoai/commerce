package depositledger

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hanzo.ai/commerce/billing/depositwatch"
	"hanzo.ai/commerce/models/cryptopaymentintent"
	"hanzo.ai/commerce/payment/routing"
	"hanzo.ai/commerce/util/test/ae"
)

// countingChain is a thread-safe fake chain reader that tracks RPC invocations,
// concurrent concurrency peaks, optional artificial latency, and injectable errors.
type countingChain struct {
	mu           sync.Mutex
	head         uint64
	transfers    []depositwatch.Transfer
	err          error
	delay        time.Duration
	symbol       string
	decimals     int
	blockCalls   atomic.Int64
	transferCall atomic.Int64
	active       atomic.Int64
	peak         atomic.Int64
	onCall       func()
}

func newCountingChain(head uint64) *countingChain {
	return &countingChain{head: head, symbol: "USDC", decimals: 6}
}

func (c *countingChain) enter() func() {
	cur := c.active.Add(1)
	for {
		p := c.peak.Load()
		if cur <= p || c.peak.CompareAndSwap(p, cur) {
			break
		}
	}
	return func() { c.active.Add(-1) }
}

func (c *countingChain) BlockNumber(ctx context.Context) (uint64, error) {
	leave := c.enter()
	defer leave()
	c.blockCalls.Add(1)
	if c.onCall != nil {
		c.onCall()
	}
	c.mu.Lock()
	delay, err, head := c.delay, c.err, c.head
	c.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	if err != nil {
		return 0, err
	}
	return head, nil
}

func (c *countingChain) Decimals(context.Context) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.decimals == 0 {
		return 6, nil
	}
	return c.decimals, nil
}

func (c *countingChain) Symbol(context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.symbol == "" {
		return "USDC", nil
	}
	return c.symbol, nil
}

func (c *countingChain) TransfersTo(_ context.Context, addrs []string, from, to uint64) ([]depositwatch.Transfer, error) {
	c.transferCall.Add(1)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return nil, c.err
	}
	want := make(map[string]bool, len(addrs))
	for _, a := range addrs {
		want[strings.ToLower(a)] = true
	}
	var out []depositwatch.Transfer
	for _, t := range c.transfers {
		if t.Block >= from && t.Block <= to && want[strings.ToLower(t.To)] {
			out = append(out, t)
		}
	}
	return out, nil
}

func seedTerminalIntent(t testing.TB, org, subject, addr string, st cryptopaymentintent.Status) *cryptopaymentintent.CryptoPaymentIntent {
	t.Helper()
	db := orgDB(org)
	in := cryptopaymentintent.New(db)
	in.Currency = "usd"
	in.Chain = cryptopaymentintent.Ethereum
	in.Token = "usdc"
	in.DepositAddress = addr
	in.CustomerRef = subject
	in.Status = st
	in.ExpiresAt = time.Now().Add(-48 * time.Hour)
	if st == cryptopaymentintent.Succeeded {
		in.TxHash = "0xhist" + addr[len(addr)-6:]
		in.SettlementAmount = 1000
	}
	in.Defaults()
	if err := in.Create(); err != nil {
		t.Fatalf("create terminal intent (%s): %v", st, err)
	}
	return in
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out after %v waiting for %s", timeout, desc)
}

// 1. IDLE ZERO-POLL EFFICIENCY:
// With 200 historical terminal intents across 5 orgs and 0 unresolved intents,
// both SyncOnce and Start/loop deserialize ZERO historical records, make ZERO
// RPC calls, and stay completely idle until a real event arrives via NotifyIntent.
func TestReconciler_IdleZeroPollAndZeroHistoricalDeserialization(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()

	statuses := []cryptopaymentintent.Status{
		cryptopaymentintent.Succeeded,
		cryptopaymentintent.Expired,
		cryptopaymentintent.Failed,
		cryptopaymentintent.Refunded,
	}
	for o := 0; o < 5; o++ {
		org := fmt.Sprintf("idle-org-%d", o)
		seedOrg(t, org)
		for i := 0; i < 40; i++ {
			addr := fmt.Sprintf("0x%02x%038x", o+1, i+1)
			seedTerminalIntent(t, org, fmt.Sprintf("%s/user-%d", org, i), addr, statuses[i%len(statuses)])
		}
	}

	chain := newCountingChain(5000)
	svc, err := New(
		accountsOf(testEnv()),
		WithReader(func(depositwatch.Asset) (depositwatch.Reader, error) { return chain, nil }),
		WithInterval(5*time.Millisecond),
		WithSafetyNetInterval(10*time.Minute),
		WithJitter(0),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// SyncOnce on idle store: 0 deserialized historical intents, 0 RPC calls.
	for i := 0; i < 3; i++ {
		n, err := svc.SyncOnce(context.Background())
		if err != nil || n != 0 {
			t.Fatalf("SyncOnce #%d = (%d, %v), want (0, nil)", i+1, n, err)
		}
	}
	if got := svc.Stats().RowsDeserialized; got != 0 {
		t.Fatalf("SyncOnce deserialized %d historical rows, want 0", got)
	}
	if got := chain.blockCalls.Load(); got != 0 {
		t.Fatalf("SyncOnce made %d RPC BlockNumber calls while idle, want 0", got)
	}
	if got := chain.transferCall.Load(); got != 0 {
		t.Fatalf("SyncOnce made %d RPC TransfersTo calls while idle, want 0", got)
	}

	// Start background loop and verify zero polling across 120ms (would have been
	// 24+ polling ticks under the old fixed-ticker loop with 5ms interval).
	svc.Start()
	defer svc.Stop()
	time.Sleep(120 * time.Millisecond)

	st := svc.Stats()
	if st.RowsDeserialized != 0 {
		t.Fatalf("idle background loop deserialized %d historical rows, want 0", st.RowsDeserialized)
	}
	if st.WorkExecuted != 0 || chain.blockCalls.Load() != 0 {
		t.Fatalf("idle background loop executed work=%d rpc=%d, want 0/0", st.WorkExecuted, chain.blockCalls.Load())
	}

	// Now create ONE active intent and wake the reconciler via NotifyIntent.
	if err := (cursorStore{}).Save(context.Background(), "ethereum:usdc", 4950); err != nil {
		t.Fatalf("seed cursor: %v", err)
	}
	activeIntent := seedIntent(t, "idle-org-2", "idle-org-2/live-payer", testAddr)
	chain.mu.Lock()
	chain.transfers = []depositwatch.Transfer{
		usdcTransfer(4200, 4980, "0xeventdriven1", 0), // 21 blocks deep
	}
	chain.mu.Unlock()

	svc.NotifyIntent("idle-org-2", "ethereum", "usdc", activeIntent.Id())

	waitUntil(t, 3*time.Second, "event-driven deposit settlement", func() bool {
		return int64(balance(t, "idle-org-2", "idle-org-2/live-payer").Balance) == 4200
	})

	// After settlement, the intent is evicted and ONLY that 1 targeted row was deserialized!
	waitUntil(t, 2*time.Second, "active intent eviction", func() bool {
		return svc.Stats().ActiveIntents == 0 && svc.Stats().InFlightWorkKeys == 0
	})
	afterStats := svc.Stats()
	if afterStats.RowsDeserialized != 1 {
		t.Fatalf("targeted event deserialized %d rows, want 1 (PK lookup only, 0 historical)", afterStats.RowsDeserialized)
	}

	// Verify it returns to zero-poll idle after settlement.
	rpcAfterSettle := chain.blockCalls.Load()
	time.Sleep(80 * time.Millisecond)
	if got := chain.blockCalls.Load(); got != rpcAfterSettle {
		t.Fatalf("RPC calls increased after settlement (%d -> %d); reconciler did not return to idle", rpcAfterSettle, got)
	}
}

// 2. EVENT COALESCING & OUTBOX/EVENTSOURCE INTEGRATION:
// Bursting 50 duplicate triggers for the same (chain, asset) via NotifyIntent,
// NotifyWebhook, and an attached EventSource channel coalesces work cleanly.
func TestReconciler_CoalescesEventsAndConsumesEventSource(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()

	seedOrg(t, "coal-org")
	in := seedIntent(t, "coal-org", "coal-org/alice", testAddr)
	if err := (cursorStore{}).Save(context.Background(), "ethereum:usdc", 900); err != nil {
		t.Fatal(err)
	}

	chain := newCountingChain(1000)
	chain.delay = 35 * time.Millisecond
	chain.transfers = []depositwatch.Transfer{
		usdcTransfer(1500, 970, "0xcoalesce1", 0),
	}

	outbox := make(chan DepositEvent, 64)
	svc, err := New(
		accountsOf(testEnv()),
		WithReader(func(depositwatch.Asset) (depositwatch.Reader, error) { return chain, nil }),
		WithEventSource(outbox),
		WithSafetyNetInterval(10*time.Minute),
		WithJitter(0),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.Start()
	defer svc.Stop()

	// Blast 50 concurrent/burst events for the exact same (ethereum, usdc) WorkKey.
	intentID := in.Id()
	var wg sync.WaitGroup
	for i := 0; i < 25; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			svc.NotifyIntent("coal-org", "ethereum", "usdc", intentID)
		}()
		outbox <- DepositEvent{
			Kind:     EventChainWebhook,
			OrgID:    "coal-org",
			Chain:    "ethereum",
			Asset:    "usdc",
			IntentID: intentID,
			TxHash:   "0xcoalesce1",
		}
	}
	wg.Wait()
	close(outbox)

	waitUntil(t, 3*time.Second, "coalesced settlement", func() bool {
		return int64(balance(t, "coal-org", "coal-org/alice").Balance) == 1500 && svc.Stats().ActiveIntents == 0
	})

	st := svc.Stats()
	if st.EventsReceived < 50 {
		t.Fatalf("EventsReceived = %d, want >= 50", st.EventsReceived)
	}
	if st.EventsCoalesced == 0 {
		t.Fatalf("expected EventsCoalesced > 0 for 50 duplicate events, got 0")
	}
	if rpc := chain.blockCalls.Load(); rpc > 3 {
		t.Fatalf("coalescing failed: 50 duplicate events caused %d RPC calls (want <= 3)", rpc)
	}
	if got := int64(balance(t, "coal-org", "coal-org/alice").Balance); got != 1500 {
		t.Fatalf("balance = %d, want 1500 (exact monetary conservation)", got)
	}
}

// 3. MONETARY CONSERVATION UNDER CONCURRENCY & CROSS-RAIL RACES:
// Multiple goroutines racing SyncOnce + same-rail + cross-rail Credit calls for
// the same transactions must credit the exact confirmed total once and never double-credit.
func TestReconciler_MonetaryConservationUnderConcurrency(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()

	type depositSpec struct {
		org, subject, addr, txHash string
		cents                      int64
	}
	specs := []depositSpec{
		{"cons-a", "cons-a/u1", "0x1111111111111111111111111111111111111101", "0xtxcons1", 1250},
		{"cons-a", "cons-a/u2", "0x1111111111111111111111111111111111111102", "0xtxcons2", 3750},
		{"cons-b", "cons-b/u1", "0x2222222222222222222222222222222222222201", "0xtxcons3", 9900},
		{"cons-c", "cons-c/u1", "0x3333333333333333333333333333333333333301", "0xtxcons4", 500},
	}

	seenOrg := map[string]bool{}
	intentIDs := make([]string, len(specs))
	transfers := make([]depositwatch.Transfer, 0, len(specs))
	for i, sp := range specs {
		if !seenOrg[sp.org] {
			seedOrg(t, sp.org)
			seenOrg[sp.org] = true
		}
		in := seedIntent(t, sp.org, sp.subject, sp.addr)
		intentIDs[i] = in.Id()
		transfers = append(transfers, depositwatch.Transfer{
			To:         sp.addr,
			Units:      new(big.Int).Mul(big.NewInt(sp.cents), big.NewInt(10_000)),
			TxHash:     sp.txHash,
			EventIndex: 0,
			Block:      960 + uint64(i),
		})
	}

	if err := (cursorStore{}).Save(context.Background(), "ethereum:usdc", 900); err != nil {
		t.Fatal(err)
	}
	chain := newCountingChain(1000)
	chain.transfers = transfers

	svc1, err := New(accountsOf(testEnv()), WithReader(func(depositwatch.Asset) (depositwatch.Reader, error) { return chain, nil }))
	if err != nil {
		t.Fatal(err)
	}
	svc2, err := New(accountsOf(testEnv()), WithReader(func(depositwatch.Asset) (depositwatch.Reader, error) { return chain, nil }))
	if err != nil {
		t.Fatal(err)
	}

	// Race 2 services' SyncOnce + concurrent cross-rail provider Credit calls on the exact same TxHashes!
	var wg sync.WaitGroup
	var providerWritten atomic.Int64
	start := make(chan struct{})
	for g := 0; g < 4; g++ {
		svc := svc1
		if g%2 == 1 {
			svc = svc2
		}
		wg.Add(1)
		go func(s *Service) {
			defer wg.Done()
			<-start
			_, _ = s.SyncOnce(context.Background())
		}(svc)
	}
	for i, sp := range specs {
		i, sp := i, sp
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			w, cerr := (intentStore{}).Credit(context.Background(), depositwatch.Credit{
				DedupKey:      fmt.Sprintf("kraken:ethereum:REF-%d:%s", i, sp.txHash),
				Provider:      "kraken",
				Org:           sp.org,
				IntentID:      intentIDs[i],
				Subject:       sp.subject,
				Chain:         "ethereum",
				Token:         "usdc",
				TxHash:        sp.txHash,
				Block:         960 + uint64(i),
				Confirmations: 20,
				Units:         fmt.Sprintf("%.2f", float64(sp.cents)/100),
				AmountCents:   sp.cents,
				PegRate:       "1.00",
			})
			if cerr != nil {
				t.Errorf("concurrent cross-rail Credit(%s): %v", sp.txHash, cerr)
				return
			}
			if w {
				providerWritten.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()

	// Exact monetary conservation: every single payer has EXACTLY their deposit, sum == 15400.
	var totalCredited int64
	var wantTotal int64
	for _, sp := range specs {
		wantTotal += sp.cents
		got := int64(balance(t, sp.org, sp.subject).Balance)
		if got != sp.cents {
			t.Fatalf("monetary conservation violated for %s: got %d cents, want %d cents", sp.subject, got, sp.cents)
		}
		totalCredited += got
	}
	if totalCredited != wantTotal {
		t.Fatalf("total credited = %d, want %d", totalCredited, wantTotal)
	}
}

// 4. DUPLICATE EVENTS & IDEMPOTENT LEDGER TRANSITIONS:
// Replaying duplicate webhooks and repeated passes never double-credits or duplicates receipts.
func TestReconciler_DuplicateEventsAndIdempotentLedger(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()

	seedOrg(t, "dup-org")
	in := seedIntent(t, "dup-org", "dup-org/bob", testAddr)
	if err := (cursorStore{}).Save(context.Background(), "ethereum:usdc", 1900); err != nil {
		t.Fatal(err)
	}

	chain := newCountingChain(2000)
	chain.transfers = []depositwatch.Transfer{
		usdcTransfer(7700, 1970, "0xdupcheck1", 2),
	}

	svc, err := New(
		accountsOf(testEnv()),
		WithReader(func(depositwatch.Asset) (depositwatch.Reader, error) { return chain, nil }),
		WithSafetyNetInterval(10*time.Minute),
		WithJitter(0),
	)
	if err != nil {
		t.Fatal(err)
	}
	svc.Start()
	defer svc.Stop()

	for i := 0; i < 10; i++ {
		svc.NotifyWebhook("dup-org", "ethereum", "usdc", "", in.Id(), "0xdupcheck1")
	}

	waitUntil(t, 3*time.Second, "idempotent settlement", func() bool {
		return int64(balance(t, "dup-org", "dup-org/bob").Balance) == 7700 && svc.Stats().ActiveIntents == 0
	})

	// Replay 5 more duplicate webhooks AFTER settlement.
	for i := 0; i < 5; i++ {
		svc.NotifyWebhook("dup-org", "ethereum", "usdc", "", in.Id(), "0xdupcheck1")
	}
	time.Sleep(50 * time.Millisecond)

	if got := int64(balance(t, "dup-org", "dup-org/bob").Balance); got != 7700 {
		t.Fatalf("duplicate webhooks changed balance to %d, want 7700", got)
	}
	invs := listAllInvoices(t, "dup-org", "dup-org/bob")
	if len(invs) != 1 {
		t.Fatalf("expected exactly 1 paid receipt invoice after duplicate events, got %d", len(invs))
	}
}

// 5. RESTART RECOVERY:
// A fresh Service starting after a pod restart hydrates ONLY unresolved intents
// (never historical terminal rows), credits confirmed deposits immediately,
// persists its incremental cursor, and resumes cleanly on a subsequent restart.
func TestReconciler_RestartRecoveryRehydratesUnresolved(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()

	seedOrg(t, "restart-org")
	// Seed 40 historical terminal intents that MUST NOT be deserialized on restart.
	for i := 0; i < 40; i++ {
		st := cryptopaymentintent.Succeeded
		if i%2 == 1 {
			st = cryptopaymentintent.Expired
		}
		seedTerminalIntent(t, "restart-org", fmt.Sprintf("restart-org/old-%d", i), fmt.Sprintf("0x99%038x", i+1), st)
	}
	// Seed 2 unresolved intents (1 pending, 1 confirming).
	pending := seedIntent(t, "restart-org", "restart-org/p1", "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa01")
	confirming := seedIntent(t, "restart-org", "restart-org/p2", "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa02")
	if err := confirming.MarkConfirming("0xrestart2", 2970); err != nil {
		t.Fatal(err)
	}
	confirming.Confirmations = 4
	if err := confirming.Update(); err != nil {
		t.Fatal(err)
	}

	if err := (cursorStore{}).Save(context.Background(), "ethereum:usdc", 2900); err != nil {
		t.Fatal(err)
	}

	chain := newCountingChain(3000)
	chain.transfers = []depositwatch.Transfer{
		{To: "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa01", Units: big.NewInt(11_000_000), TxHash: "0xrestart1", EventIndex: 0, Block: 2960},
		{To: "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa02", Units: big.NewInt(22_000_000), TxHash: "0xrestart2", EventIndex: 0, Block: 2970},
	}

	// Pod #1 starts cold — NO NotifyIntent called; restart hydration must recover both!
	svc1, err := New(
		accountsOf(testEnv()),
		WithReader(func(depositwatch.Asset) (depositwatch.Reader, error) { return chain, nil }),
		WithSafetyNetInterval(10*time.Minute),
		WithJitter(0),
	)
	if err != nil {
		t.Fatal(err)
	}
	svc1.Start()

	waitUntil(t, 3*time.Second, "pod #1 restart hydration settlement", func() bool {
		return int64(balance(t, "restart-org", "restart-org/p1").Balance) == 1100 &&
			int64(balance(t, "restart-org", "restart-org/p2").Balance) == 2200 &&
			svc1.Stats().ActiveIntents == 0
	})
	// Only the 2 unresolved rows were hydrated (zero of the 40 historical rows!).
	// Note: hydrate reads 2 rows, and the fullKey work item reads up to 2 rows (<= 4 total vs 42).
	if got := svc1.Stats().RowsDeserialized; got > 4 {
		t.Fatalf("restart hydration deserialized %d rows (historical leak!), want <= 4", got)
	}
	svc1.Stop()

	// Verify cursor advanced incrementally beyond 2900.
	savedCursor, err := (cursorStore{}).Last(context.Background(), "ethereum:usdc")
	if err != nil || savedCursor <= 2900 {
		t.Fatalf("cursor after pod #1 = (%d, %v), want > 2900", savedCursor, err)
	}

	// Pod #2 restarts over the same DB with a NEW deposit after the cursor.
	p3 := seedIntent(t, "restart-org", "restart-org/p3", "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa03")
	chain.mu.Lock()
	chain.head = 3100
	chain.transfers = append(chain.transfers, depositwatch.Transfer{
		To: "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa03", Units: big.NewInt(33_000_000), TxHash: "0xrestart3", EventIndex: 0, Block: 3050,
	})
	chain.mu.Unlock()

	svc2, err := New(
		accountsOf(testEnv()),
		WithReader(func(depositwatch.Asset) (depositwatch.Reader, error) { return chain, nil }),
		WithSafetyNetInterval(10*time.Minute),
		WithJitter(0),
	)
	if err != nil {
		t.Fatal(err)
	}
	svc2.Start()
	defer svc2.Stop()

	waitUntil(t, 3*time.Second, "pod #2 incremental recovery", func() bool {
		return int64(balance(t, "restart-org", "restart-org/p3").Balance) == 3300
	})

	// Earlier deposits MUST NOT be double-credited on pod #2!
	if got := int64(balance(t, "restart-org", "restart-org/p1").Balance); got != 1100 {
		t.Fatalf("pod #2 double-credited p1: got %d, want 1100", got)
	}
	if got := int64(balance(t, "restart-org", "restart-org/p2").Balance); got != 2200 {
		t.Fatalf("pod #2 double-credited p2: got %d, want 2200", got)
	}
	_ = pending
	_ = p3
}

// 6. CHAIN REORGANIZATION HANDLING:
// Tests confirmation downgrade (confirmations drop below finality), full orphan
// rollback to pending, clean recovery on replacement canonical tx, and immunity
// of already-finalized intents to stale Sight/Unsight calls.
func TestReconciler_ReorgConfirmationDropAndRecovery(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()

	seedOrg(t, "reorg-org")
	in := seedIntent(t, "reorg-org", "reorg-org/carol", testAddr)
	if err := (cursorStore{}).Save(context.Background(), "ethereum:usdc", 3900); err != nil {
		t.Fatal(err)
	}

	chain := newCountingChain(4000)
	// Stage 1: 6 confirmations (< 12 finality) -> confirming, 0 balance.
	chain.transfers = []depositwatch.Transfer{
		usdcTransfer(5000, 3995, "0xreorgtxA", 0), // depth = 4000 - 3995 + 1 = 6
	}
	svc, err := New(
		accountsOf(testEnv()),
		WithReader(func(depositwatch.Asset) (depositwatch.Reader, error) { return chain, nil }),
	)
	if err != nil {
		t.Fatal(err)
	}

	if n, err := svc.SyncOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("stage 1 SyncOnce = (%d, %v), want (0, nil)", n, err)
	}
	reload := func() *cryptopaymentintent.CryptoPaymentIntent {
		t.Helper()
		got := cryptopaymentintent.New(orgDB("reorg-org"))
		if err := got.GetById(in.Id()); err != nil {
			t.Fatalf("reload intent: %v", err)
		}
		return got
	}
	if got := reload(); got.Status != cryptopaymentintent.Confirming || got.Confirmations != 6 {
		t.Fatalf("stage 1: status=%s conf=%d, want confirming/6", got.Status, got.Confirmations)
	}
	if bal := int64(balance(t, "reorg-org", "reorg-org/carol").Balance); bal != 0 {
		t.Fatalf("stage 1 credited %d cents below finality", bal)
	}

	// Stage 2: Shallow reorg re-mines same tx at a higher block -> confirmations DROP from 6 to 2!
	chain.mu.Lock()
	chain.head = 4002
	chain.transfers = []depositwatch.Transfer{
		usdcTransfer(5000, 4001, "0xreorgtxA", 0), // depth = 2 (< 12)
	}
	chain.mu.Unlock()
	if n, err := svc.SyncOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("stage 2 SyncOnce = (%d, %v), want (0, nil)", n, err)
	}
	if got := reload(); got.Status != cryptopaymentintent.Confirming || got.Confirmations != 2 || got.BlockNumber != 4001 {
		t.Fatalf("stage 2 reorg downgrade: status=%s conf=%d block=%d, want confirming/2/4001", got.Status, got.Confirmations, got.BlockNumber)
	}
	if bal := int64(balance(t, "reorg-org", "reorg-org/carol").Balance); bal != 0 {
		t.Fatalf("stage 2 credited %d cents after reorg downgrade", bal)
	}

	// Stage 3: Deeper reorg orphans txA completely -> returns to Pending with 0 balance.
	chain.mu.Lock()
	chain.head = 4004
	chain.transfers = nil
	chain.mu.Unlock()
	if n, err := svc.SyncOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("stage 3 SyncOnce = (%d, %v), want (0, nil)", n, err)
	}
	if got := reload(); got.Status != cryptopaymentintent.Pending || got.TxHash != "" || got.Confirmations != 0 {
		t.Fatalf("stage 3 orphan rollback: status=%s tx=%q conf=%d, want pending/empty/0", got.Status, got.TxHash, got.Confirmations)
	}

	// Stage 4: Canonical replacement txB reaches finality (>= 12 blocks) -> credited ONCE.
	chain.mu.Lock()
	chain.head = 4025
	chain.transfers = []depositwatch.Transfer{
		usdcTransfer(5000, 4010, "0xreorgtxB", 0), // depth = 16 >= 12
	}
	chain.mu.Unlock()
	if n, err := svc.SyncOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("stage 4 SyncOnce = (%d, %v), want (1, nil)", n, err)
	}
	if got := reload(); got.Status != cryptopaymentintent.Succeeded || got.TxHash != "0xreorgtxb" {
		t.Fatalf("stage 4 settled: status=%s tx=%q, want succeeded/0xreorgtxb", got.Status, got.TxHash)
	}
	if bal := int64(balance(t, "reorg-org", "reorg-org/carol").Balance); bal != 5000 {
		t.Fatalf("stage 4 balance = %d, want 5000", bal)
	}

	// Stage 5: Stale Sight/Unsight after finality must NEVER downgrade a settled intent.
	_ = (intentStore{}).Sight(context.Background(), depositwatch.Sighting{
		Org: "reorg-org", IntentID: in.Id(), TxHash: "0xreorgtxb", Block: 4010, Confirmations: 2,
	})
	_ = (intentStore{}).Unsight(context.Background(), depositwatch.Sighting{
		Org: "reorg-org", IntentID: in.Id(), TxHash: "0xreorgtxb", Block: 4010,
	})
	if got := reload(); got.Status != cryptopaymentintent.Succeeded {
		t.Fatalf("stage 5: finalized intent downgraded to %s", got.Status)
	}
	if bal := int64(balance(t, "reorg-org", "reorg-org/carol").Balance); bal != 5000 {
		t.Fatalf("stage 5 balance = %d, want 5000", bal)
	}
}

// 7. TENANT ISOLATION:
// Targeted events and credits for org-alpha never touch, deserialize, or credit org-beta.
func TestReconciler_TenantIsolation(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()

	seedOrg(t, "iso-alpha")
	seedOrg(t, "iso-beta")

	inAlpha := seedIntent(t, "iso-alpha", "iso-alpha/payer", "0x11111111111111111111111111111111111111aa")
	inBeta := seedIntent(t, "iso-beta", "iso-beta/payer", "0x22222222222222222222222222222222222222bb")

	// Seed 20 historical rows in iso-beta as well to ensure zero cross-tenant scan.
	for i := 0; i < 20; i++ {
		seedTerminalIntent(t, "iso-beta", fmt.Sprintf("iso-beta/old-%d", i), fmt.Sprintf("0xbb%038x", i+1), cryptopaymentintent.Succeeded)
	}

	if err := (cursorStore{}).Save(context.Background(), "ethereum:usdc", 4900); err != nil {
		t.Fatal(err)
	}

	chain := newCountingChain(5000)
	chain.transfers = []depositwatch.Transfer{
		{To: "0x11111111111111111111111111111111111111aa", Units: big.NewInt(60_000_000), TxHash: "0xalpha1", EventIndex: 0, Block: 4970},
		// Note: beta's transfer is NOT confirmed yet (block 4999 -> depth 2 < 12).
		{To: "0x22222222222222222222222222222222222222bb", Units: big.NewInt(90_000_000), TxHash: "0xbeta1", EventIndex: 0, Block: 4999},
	}

	svc, err := New(
		accountsOf(testEnv()),
		WithReader(func(depositwatch.Asset) (depositwatch.Reader, error) { return chain, nil }),
		WithSafetyNetInterval(10*time.Minute),
		WithJitter(0),
	)
	if err != nil {
		t.Fatal(err)
	}

	// Execute ONLY iso-alpha's targeted work item directly (simulating isolated tenant wakeup).
	item := &workItem{
		Key:         WorkKey{Chain: "ethereum", Asset: "usdc"},
		RequestedAt: time.Now().UTC(),
		targeted:    map[intentRef]struct{}{{Org: "iso-alpha", IntentID: inAlpha.Id()}: {}},
	}
	svc.executeWorkItem(context.Background(), item)

	// Only 1 row (iso-alpha's intent) was deserialized; iso-beta was NOT touched at all!
	if got := svc.Stats().RowsDeserialized; got != 1 {
		t.Fatalf("targeted alpha wakeup deserialized %d rows, want 1 (strict tenant isolation)", got)
	}
	if got := int64(balance(t, "iso-alpha", "iso-alpha/payer").Balance); got != 6000 {
		t.Fatalf("iso-alpha balance = %d, want 6000", got)
	}
	if got := int64(balance(t, "iso-beta", "iso-beta/payer").Balance); got != 0 {
		t.Fatalf("iso-beta balance = %d, want 0 (cross-tenant leak!)", got)
	}
	betaReload := cryptopaymentintent.New(orgDB("iso-beta"))
	if err := betaReload.GetById(inBeta.Id()); err != nil {
		t.Fatal(err)
	}
	if betaReload.Status != cryptopaymentintent.Pending {
		t.Fatalf("iso-beta intent status mutated to %s during iso-alpha's targeted pass", betaReload.Status)
	}
}

// 8. EXPONENTIAL BACKOFF WITH JITTER:
// Verifies deterministic exponential backoff + symmetric jitter bounds, skips
// during backoff window, and clean reset upon recovery.
func TestReconciler_ExponentialBackoffWithJitter(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()

	// Unit-verify computeBackoff across low/mid/high RNG samples and cap.
	for _, tc := range []struct {
		name     string
		randVal  float64
		failures int
		want     time.Duration
	}{
		{"fail1_low", 0.0, 1, 800 * time.Millisecond},     // 1s * (1 - 0.2)
		{"fail1_mid", 0.5, 1, 1000 * time.Millisecond},    // 1s * 1.0
		{"fail2_mid", 0.5, 2, 2000 * time.Millisecond},    // 2s * 1.0
		{"fail3_mid", 0.5, 3, 4000 * time.Millisecond},    // 4s * 1.0
		{"fail10_cap", 0.5, 10, 10000 * time.Millisecond}, // capped at 10s
	} {
		r := newReconciler(reconcilerConfig{
			backoffBase:    1 * time.Second,
			backoffMax:     10 * time.Second,
			jitterFraction: 0.20,
			randFloat64:    func() float64 { return tc.randVal },
		})
		if got := r.computeBackoff(tc.failures); got != tc.want {
			t.Fatalf("%s: computeBackoff(%d) = %v, want %v", tc.name, tc.failures, got, tc.want)
		}
	}

	// Integration: transient RPC failures back off exponentially and reset on recovery.
	seedOrg(t, "bo-org")
	in := seedIntent(t, "bo-org", "bo-org/dave", testAddr)
	if err := (cursorStore{}).Save(context.Background(), "ethereum:usdc", 5900); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	chain := newCountingChain(6000)
	chain.err = errors.New("rpc 429 rate limited")
	chain.transfers = []depositwatch.Transfer{
		usdcTransfer(3300, 5970, "0xbackoff1", 0),
	}

	svc, err := New(
		accountsOf(testEnv()),
		WithReader(func(depositwatch.Asset) (depositwatch.Reader, error) { return chain, nil }),
		WithClock(clock),
		WithBackoff(10*time.Second, 60*time.Second),
		WithJitter(0.20),
		WithRand(func() float64 { return 0.5 }), // exact midpoint = 1.0x
	)
	if err != nil {
		t.Fatal(err)
	}
	rec := svc.reconciler()
	key := WorkKey{Chain: "ethereum", Asset: "usdc"}

	// Failure #1 -> 10s backoff.
	svc.NotifyIntent("bo-org", "ethereum", "usdc", in.Id())
	items := rec.popReady(clock(), 4)
	if len(items) != 1 {
		t.Fatalf("expected 1 ready item, got %d", len(items))
	}
	svc.executeWorkItem(context.Background(), items[0])
	f1, next1 := rec.backoffState(key)
	if f1 != 1 || !next1.Equal(clock().Add(10*time.Second)) {
		t.Fatalf("after fail #1: failures=%d next=%v, want 1 / +10s", f1, next1.Sub(clock()))
	}

	// Re-enqueue during backoff window -> popReady MUST skip it!
	svc.NotifyIntent("bo-org", "ethereum", "usdc", in.Id())
	if got := rec.popReady(clock(), 4); len(got) != 0 {
		t.Fatalf("popReady returned %d items while backed off, want 0", len(got))
	}
	if svc.Stats().BackoffSkips == 0 {
		t.Fatal("expected BackoffSkips > 0 during backoff window")
	}

	// Advance 10s -> allowed again -> Failure #2 -> 20s backoff!
	advance(10 * time.Second)
	items = rec.popReady(clock(), 4)
	if len(items) != 1 {
		t.Fatalf("expected 1 item after backoff elapsed, got %d", len(items))
	}
	svc.executeWorkItem(context.Background(), items[0])
	f2, next2 := rec.backoffState(key)
	if f2 != 2 || !next2.Equal(clock().Add(20*time.Second)) {
		t.Fatalf("after fail #2: failures=%d next=%v, want 2 / +20s", f2, next2.Sub(clock()))
	}

	// Advance 20s and clear RPC error -> recovers, credits, and resets backoff to 0!
	advance(20 * time.Second)
	chain.mu.Lock()
	chain.err = nil
	chain.mu.Unlock()

	svc.NotifyIntent("bo-org", "ethereum", "usdc", in.Id())
	items = rec.popReady(clock(), 4)
	if len(items) != 1 {
		t.Fatalf("expected 1 item on recovery, got %d", len(items))
	}
	svc.executeWorkItem(context.Background(), items[0])
	f3, _ := rec.backoffState(key)
	if f3 != 0 {
		t.Fatalf("backoff failures = %d after recovery, want 0", f3)
	}
	if bal := int64(balance(t, "bo-org", "bo-org/dave").Balance); bal != 3300 {
		t.Fatalf("balance after recovery = %d, want 3300", bal)
	}
}

// 9. BOUNDED WORKER CONCURRENCY:
// Across 6 distinct active chains with slow RPC readers and WithMaxWorkers(2),
// live concurrency MUST NEVER exceed 2 in either SyncOnce or background Start/loop.
func TestReconciler_BoundedWorkerConcurrency(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()

	seedOrg(t, "conc-org")

	chains := []cryptopaymentintent.Chain{
		cryptopaymentintent.Ethereum,
		cryptopaymentintent.Base,
		cryptopaymentintent.Polygon,
		cryptopaymentintent.Arbitrum,
		cryptopaymentintent.Optimism,
		cryptopaymentintent.Avalanche,
	}
	accts := make([]routing.Account, 0, len(chains))
	readers := make(map[string]*countingChain, len(chains))
	var globalActive, globalPeak atomic.Int64

	for i, ch := range chains {
		chName := string(ch)
		accts = append(accts, routing.Account{
			Processor: "mpc",
			ID:        chName + "-usdc",
			On:        true,
			Network:   chName,
			Asset:     "usdc",
			Token:     testContract,
			Endpoint:  "http://rpc.invalid",
		})
		addr := fmt.Sprintf("0x55%038x", i+1)
		db := orgDB("conc-org")
		in := cryptopaymentintent.New(db)
		in.Currency = "usd"
		in.Chain = ch
		in.Token = "usdc"
		in.DepositAddress = addr
		in.CustomerRef = fmt.Sprintf("conc-org/u-%d", i)
		in.Status = cryptopaymentintent.Pending
		in.ExpiresAt = time.Now().Add(24 * time.Hour)
		in.Defaults()
		if err := in.Create(); err != nil {
			t.Fatalf("create intent %s: %v", chName, err)
		}
		if err := (cursorStore{}).Save(context.Background(), chName+":usdc", 900); err != nil {
			t.Fatal(err)
		}

		cc := newCountingChain(1000)
		cc.delay = 25 * time.Millisecond
		cc.transfers = []depositwatch.Transfer{{
			To:         addr,
			Units:      big.NewInt(10_000_000), // $10.00
			TxHash:     fmt.Sprintf("0xconc%d", i),
			EventIndex: 0,
			Block:      940, // 61 blocks deep (satisfies all EVM finality thresholds)
		}}
		cc.onCall = func() {
			cur := globalActive.Add(1)
			defer globalActive.Add(-1)
			for {
				p := globalPeak.Load()
				if cur <= p || globalPeak.CompareAndSwap(p, cur) {
					break
				}
			}
			time.Sleep(15 * time.Millisecond)
		}
		readers[chName] = cc
	}

	const maxWorkers = 2
	svc, err := New(
		accts,
		WithMaxWorkers(maxWorkers),
		WithSafetyNetInterval(10*time.Minute),
		WithJitter(0),
		WithReader(func(a depositwatch.Asset) (depositwatch.Reader, error) {
			return readers[a.Chain], nil
		}),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	svc.Start()
	defer svc.Stop()

	waitUntil(t, 5*time.Second, "all 6 chains settled under bounded workers", func() bool {
		for i := range chains {
			if int64(balance(t, "conc-org", fmt.Sprintf("conc-org/u-%d", i)).Balance) != 1000 {
				return false
			}
		}
		return svc.Stats().ActiveIntents == 0
	})

	if peak := globalPeak.Load(); peak > maxWorkers {
		t.Fatalf("observed %d concurrent RPC workers, exceeds maxWorkers=%d", peak, maxWorkers)
	}
	if peak := svc.Stats().MaxObservedWorkers; peak > maxWorkers {
		t.Fatalf("Stats().MaxObservedWorkers = %d, exceeds maxWorkers=%d", peak, maxWorkers)
	}
}

// --- Benchmarks: Quantifying CPU & allocation delta vs legacy full-scan SyncOnce ---

func seedHistoricalBenchFixture(b *testing.B, numOrgs, intentsPerOrg int) (*Service, *countingChain) {
	b.Helper()
	statuses := []cryptopaymentintent.Status{
		cryptopaymentintent.Succeeded,
		cryptopaymentintent.Expired,
	}
	for o := 0; o < numOrgs; o++ {
		org := fmt.Sprintf("bench-org-%d", o)
		seedOrg(b, org)
		for i := 0; i < intentsPerOrg; i++ {
			addr := fmt.Sprintf("0x%02x%038x", o+1, i+1)
			seedTerminalIntent(b, org, fmt.Sprintf("%s/u-%d", org, i), addr, statuses[i%len(statuses)])
		}
	}
	chain := newCountingChain(10_000)
	svc, err := New(
		accountsOf(testEnv()),
		WithReader(func(depositwatch.Asset) (depositwatch.Reader, error) { return chain, nil }),
		WithSafetyNetInterval(10*time.Minute),
		WithJitter(0),
	)
	if err != nil {
		b.Fatalf("New: %v", err)
	}
	// Prime initial expiry timestamp so steady-state idle ticks are measured cleanly.
	if _, err := svc.SyncOnce(context.Background()); err != nil {
		b.Fatalf("warmup SyncOnce: %v", err)
	}
	return svc, chain
}

// BenchmarkLegacyFullScan_IdleWithHistoricalIntents measures the pre-Wave-4
// full-table scan (deserializing every historical intent across all orgs on
// every tick via allMintedForSweep + RPC check).
func BenchmarkLegacyFullScan_IdleWithHistoricalIntents(b *testing.B) {
	c := ae.NewContext()
	defer c.Close()

	_, chain := seedHistoricalBenchFixture(b, 5, 60) // 300 historical terminal intents
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		watched, err := (intentStore{}).allMintedForSweep(ctx, "ethereum", "usdc")
		if err != nil {
			b.Fatal(err)
		}
		if len(watched) != 300 {
			b.Fatalf("got %d watched, want 300", len(watched))
		}
		if _, err := chain.BlockNumber(ctx); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkSyncOnce_IdleWithHistoricalIntents measures the new Wave-4
// status-indexed unresolved-only SyncOnce with zero-work fast path over the
// exact same 300 historical terminal intents.
func BenchmarkSyncOnce_IdleWithHistoricalIntents(b *testing.B) {
	c := ae.NewContext()
	defer c.Close()

	svc, _ := seedHistoricalBenchFixture(b, 5, 60) // 300 historical terminal intents
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := svc.SyncOnce(ctx); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkTargetedWakeup_SingleIntentPKLookup measures event-driven targeted
// single-intent lookup (org + intentID) against the same 300 historical intents.
func BenchmarkTargetedWakeup_SingleIntentPKLookup(b *testing.B) {
	c := ae.NewContext()
	defer c.Close()

	svc, _ := seedHistoricalBenchFixture(b, 5, 60)
	in := seedIntent(b, "bench-org-2", "bench-org-2/live", testAddr)
	ctx := withOrgCache(context.Background(), svc.reconciler())

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		got, _, err := (intentStore{}).WatchedUnresolvedFor(ctx, "bench-org-2", "ethereum", "usdc", in.Id())
		if err != nil {
			b.Fatal(err)
		}
		if len(got) != 1 {
			b.Fatalf("got %d, want 1", len(got))
		}
	}
}
