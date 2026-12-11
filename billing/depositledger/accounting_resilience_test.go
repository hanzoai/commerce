package depositledger

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"

	"hanzo.ai/commerce/billing/creditledger"
	"hanzo.ai/commerce/billing/depositwatch"
	"hanzo.ai/commerce/models/cryptopaymentintent"
	"hanzo.ai/commerce/payment/routing"
	"hanzo.ai/commerce/util/test/ae"
)

func baseUSDCAccounts() []routing.Account {
	return []routing.Account{{
		Processor: "mpc",
		ID:        "base_usdc",
		Network:   "base",
		Asset:     "usdc",
		Token:     "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913",
		Endpoint:  "http://rpc.invalid",
		On:        true,
	}}
}

func seedBaseIntent(t testing.TB, org, subject, addr string) *cryptopaymentintent.CryptoPaymentIntent {
	t.Helper()
	db := orgDB(org)
	in := cryptopaymentintent.New(db)
	in.Currency = "usd"
	in.Chain = cryptopaymentintent.Base
	in.Token = "usdc"
	in.DepositAddress = addr
	in.CustomerRef = subject
	in.Status = cryptopaymentintent.Pending
	in.ExpiresAt = time.Now().Add(24 * time.Hour)
	in.Defaults()
	if err := in.Create(); err != nil {
		t.Fatalf("create base intent: %v", err)
	}
	return in
}

type selectiveLedger struct {
	creditledger.CreditLedger
	mu       sync.Mutex
	failKeys map[string]error
	seen     map[string]bool
	byOrg    map[string]int64
	posted   []creditledger.CreditInput
}

func newSelectiveLedger() *selectiveLedger {
	return &selectiveLedger{
		failKeys: make(map[string]error),
		seen:     make(map[string]bool),
		byOrg:    make(map[string]int64),
	}
}

func (l *selectiveLedger) setFail(substr string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err == nil {
		delete(l.failKeys, substr)
	} else {
		l.failKeys[substr] = err
	}
}

func (l *selectiveLedger) Credit(_ context.Context, in creditledger.CreditInput) (string, int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for substr, err := range l.failKeys {
		if substr == "" || strings.Contains(in.IdempotencyKey, substr) {
			return "", 0, err
		}
	}
	k := fmt.Sprintf("%s|%s|%t|%s", in.Org, in.Subject, in.Test, in.IdempotencyKey)
	if !l.seen[k] {
		l.seen[k] = true
		l.byOrg[in.Org+"|"+in.Subject] += in.AmountCents
		l.posted = append(l.posted, in)
	}
	return "led_" + in.IdempotencyKey, l.byOrg[in.Org+"|"+in.Subject], nil
}

func (l *selectiveLedger) balanceOf(org, subject string) int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.byOrg[org+"|"+subject]
}

func (l *selectiveLedger) countPosted() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.posted)
}

// TestAccounting_MultiEventUncommittedWindowAndSecondReplica pins the exact
// 2500 vs 3500 accounting invariant: when an intent settles at depth == required
// (block B = cursor + 1), block B is still inside the uncommitted scan window
// [cursor+1 .. head]. A second Transfer event in the same transaction (distinct
// EventIndex) must still be observed and credited once across both the primary
// watcher and an independent replica, and once cursor commits past B the watcher
// returns cleanly to zero-poll idle with zero historical deserialization.
func TestAccounting_MultiEventUncommittedWindowAndSecondReplica(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()

	const org = "wallet-evm-5aaeb6053f3e94c9b9a09f33669435e7ef1beaed"
	const payer = org
	seedOrg(t, org)
	seedBaseIntent(t, org, payer, testAddr)

	led := newSelectiveLedger()
	creditledger.Set(led)
	t.Cleanup(func() { creditledger.Set(nil) })

	ch := newCountingChain(5000)
	mkSvc := func() *Service {
		svc, err := New(
			baseUSDCAccounts(),
			WithReader(func(depositwatch.Asset) (depositwatch.Reader, error) { return ch, nil }),
			WithInterval(time.Hour),
			WithSafetyNetInterval(10*time.Minute),
			WithJitter(0),
		)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		return svc
	}
	svc := mkSvc()

	// 1. Shallow sighting: $25.00 at block 4999 (depth 2 < 20) -> confirming, 0 credited.
	ch.mu.Lock()
	ch.transfers = []depositwatch.Transfer{
		usdcTransfer(2500, 4999, "0xfeedface", 3),
	}
	ch.mu.Unlock()
	if n, err := svc.SyncOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("shallow pass = (%d, %v), want (0, nil)", n, err)
	}
	if got := led.balanceOf(org, payer); got != 0 {
		t.Fatalf("shallow pass credited %d cents, want 0", got)
	}

	// 2. Finality reached: head=5018 -> depth=20 >= 20 -> $25.00 credited, cursor=4998 (< 4999).
	ch.mu.Lock()
	ch.head = 5018
	ch.mu.Unlock()
	if n, err := svc.SyncOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("confirming pass = (%d, %v), want (1, nil)", n, err)
	}
	if got := led.balanceOf(org, payer); got != 2500 {
		t.Fatalf("host cash after event 3 = %d cents, want 2500", got)
	}
	if split := balance(t, org, payer); int64(split.PrepaidBalance) != 2500 || split.CreditsRemaining != 0 {
		t.Fatalf("local split after event 3 = prepaid %d / credit %d, want 2500 / 0", split.PrepaidBalance, split.CreditsRemaining)
	}

	// 3. Repeat passes + independent second replica -> still exactly 2500.
	for i := 0; i < 3; i++ {
		if _, err := svc.SyncOnce(context.Background()); err != nil {
			t.Fatalf("repeat pass %d: %v", i+1, err)
		}
	}
	if _, err := mkSvc().SyncOnce(context.Background()); err != nil {
		t.Fatalf("second replica pass: %v", err)
	}
	if got := led.balanceOf(org, payer); got != 2500 {
		t.Fatalf("host cash after repeats = %d cents, want 2500", got)
	}

	// 4. Second Transfer event in the same tx (eventIndex=4, $10.00) while block 4999
	// is still uncommitted (cursor=4998 < 4999) -> must credit +1000 -> total 3500!
	ch.mu.Lock()
	ch.transfers = append(ch.transfers, usdcTransfer(1000, 4999, "0xfeedface", 4))
	ch.mu.Unlock()
	if n, err := svc.SyncOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("second event pass = (%d, %v), want (1, nil)", n, err)
	}
	if n, err := svc.SyncOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("second event repeat = (%d, %v), want (0, nil)", n, err)
	}
	if got := led.balanceOf(org, payer); got != 3500 {
		t.Fatalf("host cash after second event = %d cents, want 3500", got)
	}
	if split := balance(t, org, payer); int64(split.PrepaidBalance) != 3500 || split.CreditsRemaining != 0 {
		t.Fatalf("local split after second event = prepaid %d / credit %d, want 3500 / 0", split.PrepaidBalance, split.CreditsRemaining)
	}
	if got := led.countPosted(); got != 2 {
		t.Fatalf("host ledger posted %d distinct entries, want 2", got)
	}

	// 5. Once head advances so cursor commits past block 4999 (head=5025 -> cursor=5005 >= 4999),
	// subsequent idle SyncOnce deserializes 0 rows and makes 0 RPC calls.
	ch.mu.Lock()
	ch.head = 5025
	ch.mu.Unlock()
	if _, err := svc.SyncOnce(context.Background()); err != nil {
		t.Fatalf("commit-past pass: %v", err)
	}
	cursorAfter, err := (cursorStore{}).Last(context.Background(), "base:usdc")
	if err != nil || cursorAfter < 4999 {
		t.Fatalf("cursor after advance = (%d, %v), want >= 4999", cursorAfter, err)
	}
	idleSvc := mkSvc()
	rpcBefore := ch.blockCalls.Load()
	if n, err := idleSvc.SyncOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("post-commit idle pass = (%d, %v), want (0, nil)", n, err)
	}
	if got := idleSvc.Stats().RowsDeserialized; got != 0 {
		t.Fatalf("post-commit idle pass deserialized %d rows, want 0", got)
	}
	if got := ch.blockCalls.Load(); got != rpcBefore {
		t.Fatalf("post-commit idle pass made %d RPC calls, want 0", got-rpcBefore)
	}
}

// TestAccounting_ConcurrentDepositReplayZeroDoubleCredit hammers concurrent
// SyncOnce replicas and direct Credit calls over a multi-event transaction to
// prove strict idempotency (zero double credit) under -race.
func TestAccounting_ConcurrentDepositReplayZeroDoubleCredit(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()

	const org, payer = "replay-org", "replay-org/alice"
	seedOrg(t, org)
	in := seedBaseIntent(t, org, payer, testAddr)
	intentID := in.Id()
	if err := (cursorStore{}).Save(context.Background(), "base:usdc", 4980); err != nil {
		t.Fatal(err)
	}

	led := newSelectiveLedger()
	creditledger.Set(led)
	t.Cleanup(func() { creditledger.Set(nil) })

	ch := newCountingChain(5018)
	ch.transfers = []depositwatch.Transfer{
		usdcTransfer(2500, 4999, "0xconcurrenttx", 3),
		usdcTransfer(1000, 4999, "0xconcurrenttx", 4),
	}

	mkSvc := func() *Service {
		svc, err := New(baseUSDCAccounts(), WithReader(func(depositwatch.Asset) (depositwatch.Reader, error) { return ch, nil }))
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	svc1 := mkSvc()
	svc2 := mkSvc()

	const workers = 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	var errMu sync.Mutex
	var errs []error

	for i := 0; i < workers; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			switch i % 3 {
			case 0:
				if _, err := svc1.SyncOnce(context.Background()); err != nil {
					errMu.Lock()
					errs = append(errs, err)
					errMu.Unlock()
				}
			case 1:
				if _, err := svc2.SyncOnce(context.Background()); err != nil {
					errMu.Lock()
					errs = append(errs, err)
					errMu.Unlock()
				}
			default:
				evIdx := uint64(3)
				amt := int64(2500)
				if i%2 == 1 {
					evIdx = 4
					amt = 1000
				}
				if _, err := (intentStore{}).Credit(context.Background(), depositwatch.Credit{
					Org: org, Subject: payer, IntentID: intentID,
					Chain: "base", Token: "usdc",
					AmountCents: amt, Units: fmt.Sprintf("%d0000", amt), PegRate: "1.00000000",
					TxHash: "0xconcurrenttx", EventIndex: evIdx, Block: 4999, Confirmations: 20,
					DedupKey: fmt.Sprintf("base:0xconcurrenttx:%d", evIdx),
				}); err != nil {
					errMu.Lock()
					errs = append(errs, err)
					errMu.Unlock()
				}
			}
		}()
	}
	close(start)
	wg.Wait()

	if len(errs) > 0 {
		t.Fatalf("concurrent deposit replay errors: %v", errs)
	}
	if got := led.balanceOf(org, payer); got != 3500 {
		t.Fatalf("host cash after 16-way concurrent replay = %d cents, want 3500", got)
	}
	if got := led.countPosted(); got != 2 {
		t.Fatalf("host ledger entries = %d, want 2", got)
	}
	if got := int64(balance(t, org, payer).PrepaidBalance); got != 3500 {
		t.Fatalf("local prepaid balance = %d cents, want 3500", got)
	}
	if invs := listAllInvoices(t, org, payer); len(invs) != 1 {
		t.Fatalf("receipt invoices = %d, want 1 (idempotently keyed on deposit intent ID)", len(invs))
	}
}

// TestAccounting_PartialFailureRollbackAtomicity verifies that a ledger failure
// on event 3 or event 4 leaves zero partial local rows for the failed event,
// keeps the scan cursor parked so nothing is skipped, and converges to exact
// 3500 cents once the ledger recovers.
func TestAccounting_PartialFailureRollbackAtomicity(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()

	const org, payer = "atomic-org", "atomic-org/carol"
	seedOrg(t, org)
	in := seedBaseIntent(t, org, payer, testAddr)
	if err := (cursorStore{}).Save(context.Background(), "base:usdc", 4980); err != nil {
		t.Fatal(err)
	}

	led := newSelectiveLedger()
	creditledger.Set(led)
	t.Cleanup(func() { creditledger.Set(nil) })

	ch := newCountingChain(5018)
	ch.transfers = []depositwatch.Transfer{
		usdcTransfer(2500, 4999, "0xatomictx", 3),
		usdcTransfer(1000, 4999, "0xatomictx", 4),
	}
	svc, err := New(baseUSDCAccounts(), WithReader(func(depositwatch.Asset) (depositwatch.Reader, error) { return ch, nil }))
	if err != nil {
		t.Fatal(err)
	}

	// Stage 1: Ledger completely unavailable -> event 3 fails; zero local rows, intent NOT succeeded, cursor parked at 4980.
	led.setFail("", errors.New("ledger unavailable"))
	if _, err := svc.SyncOnce(context.Background()); err == nil {
		t.Fatal("expected SyncOnce to fail while ledger is unavailable")
	}
	if got := int64(balance(t, org, payer).Balance); got != 0 {
		t.Fatalf("stage 1 local balance = %d, want 0 (no partial local write)", got)
	}
	cur1, _ := (cursorStore{}).Last(context.Background(), "base:usdc")
	if cur1 != 4980 {
		t.Fatalf("stage 1 cursor moved to %d on ledger failure, want 4980 (parked)", cur1)
	}
	reloaded := cryptopaymentintent.New(orgDB(org))
	if err := reloaded.GetById(in.Id()); err != nil {
		t.Fatal(err)
	}
	if reloaded.Status == cryptopaymentintent.Succeeded {
		t.Fatalf("stage 1 intent prematurely transitioned to succeeded despite ledger failure")
	}

	// Stage 2: Partial failure — event 3 succeeds, event 4 fails on host ledger.
	// Event 3 is safely committed (2500), event 4 has NO local row, and cursor STAYS parked at 4980!
	led.setFail("", nil)
	led.setFail(":4", errors.New("transient timeout on event 4"))
	if _, err := svc.SyncOnce(context.Background()); err == nil {
		t.Fatal("expected SyncOnce to fail on partial event 4 failure")
	}
	if got := led.balanceOf(org, payer); got != 2500 {
		t.Fatalf("stage 2 host balance = %d, want 2500", got)
	}
	if got := int64(balance(t, org, payer).Balance); got != 2500 {
		t.Fatalf("stage 2 local balance = %d, want 2500 (event 4 must not write local row on host failure)", got)
	}
	cur2, _ := (cursorStore{}).Last(context.Background(), "base:usdc")
	if cur2 != 4980 {
		t.Fatalf("stage 2 cursor advanced to %d despite failed event 4, want 4980 (parked)", cur2)
	}

	// Stage 3: Ledger recovers -> next SyncOnce skips event 3 idempotently, credits event 4 once, advances cursor to 4998!
	led.setFail(":4", nil)
	n, err := svc.SyncOnce(context.Background())
	if err != nil {
		t.Fatalf("stage 3 recovery SyncOnce failed: %v", err)
	}
	if n != 1 {
		t.Fatalf("stage 3 recovery wrote %d new credits, want 1 (event 4 only)", n)
	}
	if got := led.balanceOf(org, payer); got != 3500 {
		t.Fatalf("stage 3 host balance = %d, want 3500", got)
	}
	if got := int64(balance(t, org, payer).PrepaidBalance); got != 3500 {
		t.Fatalf("stage 3 local balance = %d, want 3500", got)
	}
	cur3, _ := (cursorStore{}).Last(context.Background(), "base:usdc")
	if cur3 != 4998 {
		t.Fatalf("stage 3 cursor = %d, want 4998", cur3)
	}
}

// TestAccounting_WebhookLateDepositToSettledCustodyAddress proves that when a
// customer reuses a previously-settled custody address after the scan cursor
// has already moved past its original block, a targeted webhook wakeup honors
// that custody address via single-PK lookup (zero historical scan) and credits
// the repeat deposit once without leaving the intent tracked in active polling.
func TestAccounting_WebhookLateDepositToSettledCustodyAddress(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()

	const org, payer = "late-org", "late-org/dave"
	seedOrg(t, org)
	in := seedBaseIntent(t, org, payer, testAddr)
	if err := (cursorStore{}).Save(context.Background(), "base:usdc", 4950); err != nil {
		t.Fatal(err)
	}

	led := newSelectiveLedger()
	creditledger.Set(led)
	t.Cleanup(func() { creditledger.Set(nil) })

	ch := newCountingChain(5000)
	ch.transfers = []depositwatch.Transfer{
		usdcTransfer(2500, 4970, "0xfirstlate", 0), // depth 31 >= 20; cursor commits to 4980 (> 4970)
	}
	svc, err := New(
		baseUSDCAccounts(),
		WithReader(func(depositwatch.Asset) (depositwatch.Reader, error) { return ch, nil }),
		WithSafetyNetInterval(10*time.Minute),
		WithJitter(0),
	)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := svc.SyncOnce(context.Background()); err != nil || n != 1 {
		t.Fatalf("initial settle = (%d, %v), want (1, nil)", n, err)
	}
	if got := led.balanceOf(org, payer); got != 2500 {
		t.Fatalf("initial host balance = %d, want 2500", got)
	}

	// Customer sends a repeat $15.00 transfer at block 5010 (head=5040) to the same custody address.
	ch.mu.Lock()
	ch.head = 5040
	ch.transfers = append(ch.transfers, usdcTransfer(1500, 5010, "0xsecondlate", 0))
	ch.mu.Unlock()

	svc.Start()
	defer svc.Stop()
	svc.NotifyWebhook(org, "base", "usdc", "", in.Id(), "0xsecondlate")

	waitUntil(t, 3*time.Second, "late repeat deposit settlement", func() bool {
		return led.balanceOf(org, payer) == 4000 && svc.Stats().ActiveIntents == 0
	})
	if got := int64(balance(t, org, payer).PrepaidBalance); got != 4000 {
		t.Fatalf("local balance after late repeat deposit = %d, want 4000", got)
	}
}

// TestAccounting_CrossTenantIsolation proves that concurrent deposits, replays,
// and ledger failures in Org A can never credit, debit, or mutate Org B's balance.
func TestAccounting_CrossTenantIsolation(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()

	const (
		orgA, payerA, addrA = "iso-acct-a", "iso-acct-a/alice", "0x1111111111111111111111111111111111111101"
		orgB, payerB, addrB = "iso-acct-b", "iso-acct-b/bob", "0x2222222222222222222222222222222222222202"
	)
	seedOrg(t, orgA)
	seedOrg(t, orgB)
	seedBaseIntent(t, orgA, payerA, addrA)
	seedBaseIntent(t, orgB, payerB, addrB)
	if err := (cursorStore{}).Save(context.Background(), "base:usdc", 5950); err != nil {
		t.Fatal(err)
	}

	led := newSelectiveLedger()
	creditledger.Set(led)
	t.Cleanup(func() { creditledger.Set(nil) })

	ch := newCountingChain(6018)
	ch.transfers = []depositwatch.Transfer{
		{To: addrA, Units: new(big.Int).Mul(big.NewInt(2500), big.NewInt(10_000)), TxHash: "0xorgatx", EventIndex: 0, Block: 5999},
		{To: addrA, Units: new(big.Int).Mul(big.NewInt(1000), big.NewInt(10_000)), TxHash: "0xorgatx", EventIndex: 1, Block: 5999},
	}

	svc, err := New(baseUSDCAccounts(), WithReader(func(depositwatch.Asset) (depositwatch.Reader, error) { return ch, nil }))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = svc.SyncOnce(context.Background())
		}()
	}
	wg.Wait()

	if got := led.balanceOf(orgA, payerA); got != 3500 {
		t.Fatalf("orgA host balance = %d, want 3500", got)
	}
	if got := int64(balance(t, orgA, payerA).PrepaidBalance); got != 3500 {
		t.Fatalf("orgA local balance = %d, want 3500", got)
	}
	if got := led.balanceOf(orgB, payerB); got != 0 {
		t.Fatalf("orgB host balance = %d, want 0 (cross-tenant leak!)", got)
	}
	if got := int64(balance(t, orgB, payerB).Balance); got != 0 {
		t.Fatalf("orgB local balance = %d, want 0 (cross-tenant leak!)", got)
	}
}
