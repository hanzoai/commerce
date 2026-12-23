package depositledger

import (
	"context"
	"errors"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hanzo.ai/commerce/billing/depositwatch"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/payment/routing"
)

// defaultInterval is the active confirmation-check cadence when unresolved
// intents exist. Idle periods with zero unresolved intents do NOT poll on this
// interval; they wait on event-driven wakeups and a low-frequency jittered
// safety-net sweep.
const defaultInterval = 30 * time.Second

// Service is the event-driven crypto deposit reconciler, wired to production stores.
//
// It is DISABLED, silently and safely, when no asset is configured — a deploy
// with no CRYPTO_DEPOSIT_* environment watches nothing and behaves exactly as
// before this package existed.
type Service struct {
	// st is what is watched now. It is replaced whole when the policy's accounts change
	// (Apply), so a pass in flight finishes on the set it began with.
	st       atomic.Pointer[state]
	store    depositwatch.Store
	cursor   depositwatch.Cursor
	interval time.Duration
	reader   func(depositwatch.Asset) (depositwatch.Reader, error)
	eventSrc <-chan DepositEvent

	reconOnce sync.Once
	recon     *reconciler
	reconCfg  reconcilerConfig

	nowFn             func() time.Time
	mu                sync.Mutex
	cancel            context.CancelFunc
	done              chan struct{}
	warmWG            sync.WaitGroup
	lastPoolSyncNano  atomic.Int64
	lastExpireNano    atomic.Int64
	lastReplenishNano atomic.Int64
}

type stalePendingExpirer interface {
	ExpireStalePending(ctx context.Context, now time.Time) (int, error)
}

// swappableStore allows a persistent per-asset *depositwatch.Watcher (which
// caches verified on-chain decimals across passes) to read a pass-specific
// in-memory scopedWatchedStore without re-querying the datastore.
type swappableStore struct {
	base   depositwatch.Store
	active atomic.Pointer[scopedWatchedStore]
}

var _ depositwatch.AllWatchedStore = (*swappableStore)(nil)

func (s *swappableStore) set(sc *scopedWatchedStore) {
	s.active.Store(sc)
}

func (s *swappableStore) target() depositwatch.Store {
	if sc := s.active.Load(); sc != nil {
		return sc
	}
	return s.base
}

func (s *swappableStore) Watched(ctx context.Context, chain, token string) ([]depositwatch.Watched, error) {
	return s.target().Watched(ctx, chain, token)
}

func (s *swappableStore) WatchedAll(ctx context.Context) (map[string][]depositwatch.Watched, error) {
	if sc := s.active.Load(); sc != nil {
		return sc.WatchedAll(ctx)
	}
	if aw, ok := s.base.(depositwatch.AllWatchedStore); ok {
		return aw.WatchedAll(ctx)
	}
	return map[string][]depositwatch.Watched{}, nil
}

func (s *swappableStore) Sight(ctx context.Context, sg depositwatch.Sighting) error {
	return s.target().Sight(ctx, sg)
}

func (s *swappableStore) Unsight(ctx context.Context, sg depositwatch.Sighting) error {
	return s.target().Unsight(ctx, sg)
}

func (s *swappableStore) Credit(ctx context.Context, c depositwatch.Credit) (bool, error) {
	return s.target().Credit(ctx, c)
}

func (s *swappableStore) RecordUnattributed(ctx context.Context, u depositwatch.Unattributed) error {
	return s.target().RecordUnattributed(ctx, u)
}

type assetWatcher struct {
	mu      sync.Mutex
	asset   depositwatch.Asset
	reader  depositwatch.Reader
	proxy   *swappableStore
	watcher *depositwatch.Watcher
}

// state is one reading of the policy's deposit accounts: the assets, the per-asset
// chain watchers over them, and any address-pool deposit processors enabled in the policy.
type state struct {
	assets        []depositwatch.Asset
	watcher       *depositwatch.Watcher // optional fallback for tests constructing &state directly
	assetWatchers map[string]*assetWatcher
	pools         []processor.DepositPoolProcessor
	poolByType    map[string]processor.DepositPoolProcessor
	poolsWarmed   atomic.Bool
}

// Option configures a Service (seams for tests: a fake chain, a fake store, worker/backoff bounds).
type Option func(*builder)

type builder struct {
	store             depositwatch.Store
	cursor            depositwatch.Cursor
	reader            func(depositwatch.Asset) (depositwatch.Reader, error)
	interval          time.Duration
	nowFn             func() time.Time
	maxWorkers        int
	safetyNetInterval time.Duration
	backoffBase       time.Duration
	backoffMax        time.Duration
	jitterFraction    float64
	jitterSet         bool
	randFloat64       func() float64
	eventSrc          <-chan DepositEvent
}

// WithStore overrides the intent/ledger store.
func WithStore(s depositwatch.Store) Option { return func(b *builder) { b.store = s } }

// WithCursor overrides the persisted scan position.
func WithCursor(c depositwatch.Cursor) Option { return func(b *builder) { b.cursor = c } }

// WithReader overrides how an asset's chain reader is built (tests inject a fake
// chain so the schedule is proven without an RPC endpoint).
func WithReader(fn func(depositwatch.Asset) (depositwatch.Reader, error)) Option {
	return func(b *builder) { b.reader = fn }
}

// WithInterval overrides the active check cadence for unresolved intents.
func WithInterval(d time.Duration) Option { return func(b *builder) { b.interval = d } }

// WithClock overrides the clock used by reconciliation (for deterministic tests).
func WithClock(fn func() time.Time) Option { return func(b *builder) { b.nowFn = fn } }

// WithMaxWorkers bounds concurrent reconciliation workers across distinct (chain, asset, provider) keys.
func WithMaxWorkers(n int) Option { return func(b *builder) { b.maxWorkers = n } }

// WithSafetyNetInterval overrides the low-frequency incremental safety-net sweep interval.
func WithSafetyNetInterval(d time.Duration) Option {
	return func(b *builder) { b.safetyNetInterval = d }
}

// WithBackoff configures exponential backoff bounds for transient RPC/provider errors.
func WithBackoff(base, max time.Duration) Option {
	return func(b *builder) {
		b.backoffBase = base
		b.backoffMax = max
	}
}

// WithJitter sets the symmetric jitter fraction in [0, 0.5] applied to backoff
// and safety-net timers (0 disables jitter for deterministic tests).
func WithJitter(fraction float64) Option {
	return func(b *builder) {
		b.jitterFraction = fraction
		b.jitterSet = true
	}
}

// WithRand injects a deterministic RNG in [0, 1) for jitter testing.
func WithRand(fn func() float64) Option { return func(b *builder) { b.randFloat64 = fn } }

// WithEventSource attaches an external outbox/webhook event stream consumed by Start().
func WithEventSource(ch <-chan DepositEvent) Option { return func(b *builder) { b.eventSrc = ch } }

// New builds the watcher from the policy's accounts.
//
// It returns an error ONLY on an incoherent configuration — a token with no
// endpoint, an unpriceable token, a malformed address. That is deliberately
// fatal to boot (see commerce.Bootstrap): an operator who configured a deposit
// rail must not get a process that silently watches less than they asked for,
// because the failure mode is money arriving at an address nobody reads.
func New(accounts []routing.Account, opts ...Option) (*Service, error) {
	b := &builder{
		store:             intentStore{},
		cursor:            cursorStore{},
		interval:          defaultInterval,
		reader:            newReader,
		maxWorkers:        defaultMaxWorkers,
		safetyNetInterval: defaultSafetyNetInterval,
		backoffBase:       defaultBackoffBase,
		backoffMax:        defaultBackoffMax,
		jitterFraction:    defaultJitterFraction,
	}
	for _, o := range opts {
		o(b)
	}
	jitter := defaultJitterFraction
	if b.jitterSet {
		jitter = b.jitterFraction
	}
	cfg := reconcilerConfig{
		maxWorkers:        b.maxWorkers,
		baseCheckInterval: b.interval,
		safetyNetInterval: b.safetyNetInterval,
		backoffBase:       b.backoffBase,
		backoffMax:        b.backoffMax,
		jitterFraction:    jitter,
		randFloat64:       b.randFloat64,
	}

	s := &Service{
		store:    b.store,
		cursor:   b.cursor,
		interval: b.interval,
		reader:   b.reader,
		eventSrc: b.eventSrc,
		nowFn:    b.nowFn,
		reconCfg: cfg,
	}
	s.reconciler()

	st, err := s.build(context.Background(), accounts)
	if err != nil {
		return nil, err
	}
	s.st.Store(st)
	return s, nil
}

func (s *Service) reconciler() *reconciler {
	s.reconOnce.Do(func() {
		if s.recon == nil {
			cfg := s.reconCfg
			if cfg.baseCheckInterval <= 0 && s.interval > 0 {
				cfg.baseCheckInterval = s.interval
			}
			s.recon = newReconciler(cfg)
		}
	})
	return s.recon
}

func (s *Service) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

// build reads the accounts into a watch set. It fails closed on an incoherent table and
// changes nothing.
func (s *Service) build(ctx context.Context, accounts []routing.Account) (*state, error) {
	assets, err := depositwatch.AssetsFromAccounts(applyEnvRPCOverrides(accounts))
	if err != nil {
		return nil, err
	}
	pools, poolAssets := poolProcessorsFromAccounts(ctx, accounts)
	st := &state{
		assets:        assets,
		assetWatchers: make(map[string]*assetWatcher, len(assets)),
		pools:         pools,
		poolByType:    make(map[string]processor.DepositPoolProcessor, len(pools)),
	}
	for _, dp := range pools {
		st.poolByType[strings.ToLower(strings.TrimSpace(string(dp.Type())))] = dp
	}
	if len(assets) > 0 {
		bound := make([]depositwatch.Bound, 0, len(assets))
		for _, a := range assets {
			r, err := s.reader(a)
			if err != nil {
				return nil, err
			}
			b := depositwatch.Bound{Asset: a, Reader: r}
			bound = append(bound, b)

			proxy := &swappableStore{base: s.store}
			key := strings.ToLower(strings.TrimSpace(a.Chain)) + ":" + strings.ToLower(strings.TrimSpace(a.Token))
			st.assetWatchers[key] = &assetWatcher{
				asset:   a,
				reader:  r,
				proxy:   proxy,
				watcher: depositwatch.New([]depositwatch.Bound{b}, proxy, s.cursor),
			}
		}
		st.watcher = depositwatch.New(bound, s.store, s.cursor)
	}
	if len(poolAssets) > 0 {
		existing := make(map[string]bool, len(st.assets))
		for _, a := range st.assets {
			existing[strings.ToLower(a.Chain)+":"+strings.ToLower(a.Token)] = true
		}
		for _, pa := range poolAssets {
			if !existing[pa.Chain+":"+pa.Token] {
				st.assets = append(st.assets, pa)
			}
		}
	}
	return st, nil
}

// Apply makes accounts what is watched, now. A table that does not hold is refused and
// the previous one stays. A network whose account was switched off or removed stops
// being watched, one added starts, and the schedule keeps turning (or stays stopped) as
// it was: this changes WHAT is read, never whether the process is reading.
func (s *Service) Apply(ctx context.Context, accounts []routing.Account) error {
	if s == nil {
		return nil
	}
	st, err := s.build(ctx, accounts)
	if err != nil {
		return err
	}
	s.st.Store(st)
	s.reconciler().signal()
	return nil
}

func (s *Service) state() *state {
	if s == nil {
		return &state{}
	}
	if st := s.st.Load(); st != nil {
		return st
	}
	return &state{}
}

// Enabled reports whether any asset is being watched.
func (s *Service) Enabled() bool {
	st := s.state()
	return s != nil && (st.watcher != nil || len(st.assetWatchers) > 0 || len(st.pools) > 0)
}

// Assets reports the watched assets (boot log / diagnostics).
func (s *Service) Assets() []depositwatch.Asset {
	if s == nil {
		return nil
	}
	return s.state().assets
}

// Running reports whether the schedule is actually turning.
//
// It is a DIFFERENT question from Enabled, and the gap between them is the one
// that loses money: Enabled means an asset was configured, Running means
// something is reading the chain for it. A process that constructed the watcher
// and never started it is configured and blind — it would hand out custody
// addresses under a gate that only ever asked "is this configured?" and nothing
// would follow the money to a balance. So this, not Enabled, is what the mint
// gate consults (api/billing.watchedAssets).
func (s *Service) Running() bool {
	if !s.Enabled() {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cancel != nil
}

// Stats returns a snapshot of demand-driven reconciler metrics and queue depths.
func (s *Service) Stats() ReconcileStats {
	if s == nil {
		return ReconcileStats{}
	}
	return s.reconciler().stats()
}

// AssetStatus is one watched asset as an OPERATOR needs to see it: what is
// being watched, and how far the scan has got.
type AssetStatus struct {
	Chain     string `json:"chain"`
	Token     string `json:"token"`
	Contract  string `json:"contract"`
	Endpoint  string `json:"endpoint"`                // scheme://host — see rpcHost
	Pooled    string `json:"pooledAddress,omitempty"` // the shared custody account, pooled chains only
	LastBlock uint64 `json:"lastBlock"`               // deepest block fully committed; 0 = never committed
}

// Status is the watcher's runtime state, as a value.
type Status struct {
	Running  bool          `json:"running"`
	Interval string        `json:"interval"`
	Assets   []AssetStatus `json:"assets"`
}

// Status reports what is watched and how far each asset has been scanned.
//
// Assets is never nil, so an unconfigured watcher renders `[]` rather than
// `null` — the same reason api/billing.sortedKeys never returns nil.
//
// A cursor read that fails is reported as block 0 rather than as an error: this
// is a diagnostic surface, and one unreadable cursor must not blank the answer
// to "is the watcher running", which is the question being asked.
func (s *Service) Status(ctx context.Context) Status {
	st := Status{Running: s.Running(), Interval: defaultInterval.String(), Assets: []AssetStatus{}}
	if s == nil {
		return st
	}
	for _, a := range s.state().assets {
		as := AssetStatus{
			Chain: a.Chain, Token: a.Token, Contract: a.Contract,
			Endpoint: rpcHost(a.RPCURL), Pooled: a.PooledAddress,
		}
		if s.cursor != nil {
			if last, err := s.cursor.Last(ctx, a.Key()); err == nil {
				as.LastBlock = last
			}
		}
		st.Assets = append(st.Assets, as)
	}
	return st
}

// rpcHost reduces a configured endpoint to scheme://host.
func rpcHost(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "" // unparseable: say nothing rather than risk echoing a key
	}
	return u.Scheme + "://" + u.Host
}

const (
	// Per-pass bounds so a stalled on-chain RPC never blocks or starves
	// exchange/pool deposit polling (e.g. Kraken) or stale-intent expiration on the same tick.
	watcherSyncTimeout = 45 * time.Second
	poolSyncTimeout    = 25 * time.Second
	expireSyncTimeout  = 45 * time.Second
	// expireSyncInterval bounds how often SyncOnce sweeps stale pending intents
	// so repeated passes do not scan active orgs when nothing can expire yet.
	expireSyncInterval = 5 * time.Minute
)

// applyEnvRPCOverrides lets runtime CRYPTO_DEPOSIT_RPC_<CHAIN> env overrides
// replace stale or rate-limited public RPC URLs persisted in routing-policy
// accounts without mutating the caller's slice.
func applyEnvRPCOverrides(accounts []routing.Account) []routing.Account {
	if len(accounts) == 0 {
		return accounts
	}
	out := make([]routing.Account, len(accounts))
	copy(out, accounts)
	for i := range out {
		if !out[i].On || out[i].Network == "" || processor.IsDepositPoolProcessor(out[i].Processor) {
			continue
		}
		envKey := "CRYPTO_DEPOSIT_RPC_" + strings.ToUpper(strings.TrimSpace(out[i].Network))
		if v := strings.TrimSpace(os.Getenv(envKey)); v != "" {
			out[i].Endpoint = v
		}
	}
	return out
}

// Enqueue signals that a deposit intent or chain/provider webhook event needs
// reconciliation. Concurrent or repeated triggers for the same (chain, asset,
// provider) are coalesced into a single queued unit of work, waking the
// background reconciler immediately without polling idle tenants.
func (s *Service) Enqueue(ev DepositEvent) {
	if s == nil {
		return
	}
	rec := s.reconciler()
	rec.eventsReceived.Add(1)

	now := ev.At
	if now.IsZero() {
		now = s.now()
	} else {
		now = now.UTC()
	}

	org := strings.TrimSpace(ev.OrgID)
	chain := strings.ToLower(strings.TrimSpace(ev.Chain))
	asset := strings.ToLower(strings.TrimSpace(ev.Asset))
	provider := strings.ToLower(strings.TrimSpace(ev.Provider))
	intentID := strings.TrimSpace(ev.IntentID)

	st := s.state()
	keys := s.workKeysForEvent(st, chain, asset, provider)
	if len(keys) == 0 && asset != "" && (chain != "" || provider != "") {
		keys = []WorkKey{(WorkKey{Chain: chain, Asset: asset, Provider: provider}).normalized()}
	}

	allowTerminal := ev.Kind == EventChainWebhook || ev.Kind == EventProviderEvent
	for _, key := range keys {
		item := &workItem{
			Key:           key,
			RequestedAt:   now,
			allowTerminal: allowTerminal,
		}
		if org != "" && intentID != "" {
			item.targeted = map[intentRef]struct{}{{Org: org, IntentID: intentID}: {}}
			if !allowTerminal {
				rec.trackIntent(org, intentID, key.Chain, key.Asset, key.Provider, "", time.Time{}, now, true)
			}
		} else {
			item.fullKey = true
		}
		rec.enqueueWork(item)
	}
	if len(keys) > 0 {
		rec.signal()
	}
}

// NotifyIntent signals that a deposit intent was created or updated.
func (s *Service) NotifyIntent(orgID, chain, asset, intentID string) {
	s.Enqueue(DepositEvent{
		Kind:     EventIntentCreated,
		OrgID:    orgID,
		Chain:    chain,
		Asset:    asset,
		IntentID: intentID,
	})
}

// NotifyWebhook signals that a chain or provider webhook event arrived.
func (s *Service) NotifyWebhook(orgID, chain, asset, provider, intentID, txHash string) {
	kind := EventChainWebhook
	if strings.TrimSpace(provider) != "" {
		kind = EventProviderEvent
	}
	s.Enqueue(DepositEvent{
		Kind:     kind,
		OrgID:    orgID,
		Chain:    chain,
		Asset:    asset,
		Provider: provider,
		IntentID: intentID,
		TxHash:   txHash,
	})
}

func (s *Service) workKeysForEvent(st *state, chain, asset, provider string) []WorkKey {
	if st == nil || asset == "" {
		return nil
	}
	if provider != "" {
		return []WorkKey{(WorkKey{Chain: "", Asset: asset, Provider: provider}).normalized()}
	}
	var out []WorkKey
	if chain != "" {
		assetKey := chain + ":" + asset
		if _, ok := st.assetWatchers[assetKey]; ok {
			out = append(out, (WorkKey{Chain: chain, Asset: asset}).normalized())
		}
	}
	for _, dp := range st.pools {
		pType := strings.ToLower(strings.TrimSpace(string(dp.Type())))
		if pType == "" {
			continue
		}
		for _, a := range st.assets {
			if strings.EqualFold(a.Token, asset) && (chain == "" || strings.EqualFold(a.Chain, chain)) {
				out = append(out, (WorkKey{Chain: "", Asset: asset, Provider: pType}).normalized())
				break
			}
		}
	}
	return out
}

// assetCursors reads the last committed scan block for each configured on-chain
// asset (O(#assets), typically 1-10 keys) so WatchedUnresolved retains Succeeded
// intents whose settlement block is still inside [cursor+1 .. head].
func (s *Service) assetCursors(ctx context.Context, st *state) map[string]uint64 {
	if s == nil || st == nil {
		return nil
	}
	out := make(map[string]uint64, len(st.assetWatchers))
	if len(st.assetWatchers) > 0 {
		for k, aw := range st.assetWatchers {
			var last uint64
			if s.cursor != nil && aw != nil {
				if v, err := s.cursor.Last(ctx, aw.asset.Key()); err == nil {
					last = v
				}
			}
			out[k] = last
		}
		return out
	}
	for _, a := range st.assets {
		k := strings.ToLower(strings.TrimSpace(a.Chain)) + ":" + strings.ToLower(strings.TrimSpace(a.Token))
		if _, exists := out[k]; exists {
			continue
		}
		var last uint64
		if s.cursor != nil {
			if v, err := s.cursor.Last(ctx, a.Key()); err == nil {
				last = v
			}
		}
		out[k] = last
	}
	return out
}

// prefetchUnresolved loads ONLY unresolved (pending / confirming) intents — plus
// Succeeded intents still inside an asset's uncommitted scan window
// (BlockNumber > cursor) — across configured assets in a single pass, recording
// deserialization metrics.
func (s *Service) prefetchUnresolved(ctx context.Context, st *state) (map[string][]depositwatch.Watched, error) {
	if s.store == nil {
		return map[string][]depositwatch.Watched{}, nil
	}
	rec := s.reconciler()
	cursors := s.assetCursors(ctx, st)
	ctx = withOrgCache(ctx, rec)
	ctx = withAssetCursors(ctx, cursors)
	if us, ok := s.store.(UnresolvedStore); ok {
		all, deserialized, err := us.WatchedUnresolved(ctx)
		rec.rowsDeserialized.Add(deserialized)
		return all, err
	}
	if aw, ok := s.store.(depositwatch.AllWatchedStore); ok {
		raw, err := aw.WatchedAll(ctx)
		if err != nil {
			return nil, err
		}
		return filterUnresolvedMap(raw, cursors), nil
	}
	out := make(map[string][]depositwatch.Watched)
	seen := make(map[string]bool)
	for _, a := range st.assets {
		k := strings.ToLower(strings.TrimSpace(a.Chain)) + ":" + strings.ToLower(strings.TrimSpace(a.Token))
		if seen[k] {
			continue
		}
		seen[k] = true
		items, err := s.store.Watched(ctx, a.Chain, a.Token)
		if err != nil {
			return nil, err
		}
		filtered := filterUnresolvedSlice(items, cursors[k])
		if len(filtered) > 0 {
			out[k] = filtered
		}
	}
	return out, nil
}

func filterUnresolvedMap(in map[string][]depositwatch.Watched, cursors map[string]uint64) map[string][]depositwatch.Watched {
	out := make(map[string][]depositwatch.Watched, len(in))
	for k, items := range in {
		if filtered := filterUnresolvedSlice(items, cursors[k]); len(filtered) > 0 {
			out[k] = filtered
		}
	}
	return out
}

func filterUnresolvedSlice(items []depositwatch.Watched, cursor uint64) []depositwatch.Watched {
	if len(items) == 0 {
		return nil
	}
	var out []depositwatch.Watched
	for _, w := range items {
		if isUnresolvedStatus(w.Status) || isUncommittedSettled(w.Status, w.Block, cursor) {
			out = append(out, w)
		}
	}
	return out
}

func hasAnyWatched(m map[string][]depositwatch.Watched) bool {
	for _, v := range m {
		if len(v) > 0 {
			return true
		}
	}
	return false
}

// SyncOnce runs one bounded, single-pass reconciliation over currently unresolved
// intents. Idempotent, and safe to run concurrently with the background loop or
// with another replica.
//
// Zero-work fast path: historical settled/expired intents are never deserialized,
// and assets or providers with zero unresolved intents execute zero RPC or
// provider API calls. Active (chain, asset, provider) units run concurrently
// under bounded worker concurrency (maxWorkers) with independent timeouts so a
// broken RPC never starves pool crediting or other chains.
func (s *Service) SyncOnce(ctx context.Context) (int, error) {
	if !s.Enabled() {
		return 0, nil
	}
	st := s.state()
	rec := s.reconciler()

	allWatched, err := s.prefetchUnresolved(ctx, st)
	if err != nil {
		return 0, err
	}

	type syncTask struct {
		key WorkKey
		run func(context.Context) (int, error)
	}
	var tasks []syncTask

	// On-chain RPC watchers: schedule ONLY assets that have unresolved intents.
	if len(st.assetWatchers) > 0 {
		assetKeys := make([]string, 0, len(st.assetWatchers))
		for k := range st.assetWatchers {
			assetKeys = append(assetKeys, k)
		}
		sort.Strings(assetKeys)
		for _, k := range assetKeys {
			aw := st.assetWatchers[k]
			items := allWatched[k]
			if len(items) == 0 {
				rec.idleSkips.Add(1)
				continue
			}
			key := WorkKey{Chain: aw.asset.Chain, Asset: aw.asset.Token}.normalized()
			awCopy, keyCopy, itemsCopy := aw, key, items
			tasks = append(tasks, syncTask{
				key: keyCopy,
				run: func(tctx context.Context) (int, error) {
					wCtx, cancel := context.WithTimeout(tctx, watcherSyncTimeout)
					defer cancel()
					return s.runAssetWatcher(wCtx, awCopy, keyCopy, itemsCopy)
				},
			})
		}
	} else if st.watcher != nil {
		// Fallback for unit tests that construct &state{watcher: w} directly.
		if hasAnyWatched(allWatched) {
			w := st.watcher
			tasks = append(tasks, syncTask{
				key: WorkKey{Chain: "*", Asset: "*"},
				run: func(tctx context.Context) (int, error) {
					wCtx, cancel := context.WithTimeout(tctx, watcherSyncTimeout)
					defer cancel()
					return w.Sync(wCtx)
				},
			})
		} else {
			rec.idleSkips.Add(1)
		}
	}

	// Pool processors: warm once per state, and schedule ONLY tokens with unresolved intents.
	if len(st.pools) > 0 {
		warmDepositPools(ctx, st)
		for _, dp := range st.pools {
			byToken, cerr := s.collectPoolTokens(ctx, st, dp, allWatched)
			if cerr != nil {
				errCopy := cerr
				tasks = append(tasks, syncTask{
					key: WorkKey{Asset: "*", Provider: string(dp.Type())}.normalized(),
					run: func(context.Context) (int, error) { return 0, errCopy },
				})
				continue
			}
			if len(byToken) == 0 {
				rec.idleSkips.Add(1)
				continue
			}
			s.replenishPoolIfDue(ctx, dp, false)
			tokens := make([]string, 0, len(byToken))
			for tok := range byToken {
				tokens = append(tokens, tok)
			}
			sort.Strings(tokens)
			for _, tok := range tokens {
				dpCopy, tokCopy, pairsCopy := dp, tok, byToken[tok]
				keyCopy := WorkKey{Asset: tokCopy, Provider: string(dpCopy.Type())}.normalized()
				tasks = append(tasks, syncTask{
					key: keyCopy,
					run: func(tctx context.Context) (int, error) {
						pCtx, cancel := context.WithTimeout(tctx, poolSyncTimeout)
						defer cancel()
						n, perr := s.runPoolWork(pCtx, dpCopy, keyCopy, pairsCopy)
						s.lastPoolSyncNano.Store(s.now().UnixNano())
						return n, perr
					},
				})
			}
		}
	}

	// Bounded concurrent execution across active work units + throttled expiry sweep.
	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		totalN    int
		errs      []error
		sem       = make(chan struct{}, rec.maxWorkers)
		expireErr error
	)

	for _, task := range tasks {
		t := task
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			rec.recordWorkerEnter()
			defer func() {
				rec.recordWorkerExit()
				<-sem
			}()
			n, terr := t.run(ctx)
			mu.Lock()
			totalN += n
			if terr != nil {
				errs = append(errs, terr)
			}
			mu.Unlock()
		}()
	}

	if exp, ok := s.store.(stalePendingExpirer); ok {
		now := s.now()
		last := s.lastExpireNano.Load()
		if last == 0 || now.Sub(time.Unix(0, last)) >= expireSyncInterval {
			// Skip redundant DB query on production intentStore when our prefetch just
			// proved zero unresolved intents exist (after initial pass).
			_, isProdStore := s.store.(intentStore)
			if !isProdStore || last == 0 || hasAnyWatched(allWatched) {
				wg.Add(1)
				go func() {
					defer wg.Done()
					eCtx, cancel := context.WithTimeout(ctx, expireSyncTimeout)
					defer cancel()
					_, eErr := exp.ExpireStalePending(eCtx, now)
					if eErr == nil {
						s.lastExpireNano.Store(now.UnixNano())
					} else {
						mu.Lock()
						expireErr = eErr
						mu.Unlock()
					}
				}()
			} else {
				s.lastExpireNano.Store(now.UnixNano())
			}
		}
	}

	wg.Wait()
	if expireErr != nil {
		errs = append(errs, expireErr)
	}
	return totalN, errors.Join(errs...)
}

func (s *Service) runAssetWatcher(ctx context.Context, aw *assetWatcher, key WorkKey, items []depositwatch.Watched) (int, error) {
	if aw == nil || len(items) == 0 {
		return 0, nil
	}
	rec := s.reconciler()
	rec.workExecuted.Add(1)

	aw.mu.Lock()
	defer aw.mu.Unlock()

	scoped := newScopedWatchedStore(s.store, key.assetKey(), items)
	aw.proxy.set(scoped)
	defer aw.proxy.set(nil)

	n, err := aw.watcher.Sync(ctx)
	credited, sighted, unsighted := scoped.snapshot()
	rec.recordWorkOutcome(key, items, credited, sighted, unsighted, err, s.now())
	return n, err
}

func (s *Service) runPoolWork(ctx context.Context, dp processor.DepositPoolProcessor, key WorkKey, pairs []poolWatchedPair) (int, error) {
	if dp == nil || len(pairs) == 0 {
		return 0, nil
	}
	rec := s.reconciler()
	unlock := rec.lockWorkKey(key)
	defer unlock()
	rec.workExecuted.Add(1)

	var flat []depositwatch.Watched
	for _, p := range pairs {
		flat = append(flat, p.items...)
	}
	scoped := newScopedWatchedStore(s.store, key.assetKey(), flat)
	n, err := s.syncPoolToken(ctx, dp, key.Asset, pairs, scoped)
	credited, sighted, unsighted := scoped.snapshot()
	rec.recordWorkOutcome(key, flat, credited, sighted, unsighted, err, s.now())
	return n, err
}

// executeWorkItem executes a single coalesced WorkKey dispatched from the
// event-driven queue. It queries ONLY unresolved intents for that key (or the
// targeted (org, intentID) refs when available) and skips RPC/provider calls
// completely when no unresolved intents remain.
func (s *Service) executeWorkItem(ctx context.Context, item *workItem) {
	if item == nil {
		return
	}
	rec := s.reconciler()
	defer func() {
		rec.finishWork(item.Key)
		rec.signal()
	}()

	st := s.state()
	key := item.Key

	if key.Provider != "" {
		dp := st.poolByType[key.Provider]
		if dp == nil {
			rec.idleSkips.Add(1)
			return
		}
		warmDepositPools(ctx, st)
		pairs, flat, err := s.loadPoolWorkItems(ctx, st, dp, item)
		if err != nil {
			if ctx.Err() == nil {
				log.Error("depositledger: load pool intents for %s:%s: %v", key.Provider, key.Asset, err)
			}
			rec.recordWorkOutcome(key, flat, nil, nil, nil, err, s.now())
			return
		}
		if len(pairs) == 0 {
			rec.idleSkips.Add(1)
			rec.recordWorkOutcome(key, nil, nil, nil, nil, nil, s.now())
			return
		}
		s.replenishPoolIfDue(ctx, dp, false)
		pCtx, cancel := context.WithTimeout(ctx, poolSyncTimeout)
		n, perr := s.runPoolWork(pCtx, dp, key, pairs)
		cancel()
		s.lastPoolSyncNano.Store(s.now().UnixNano())
		if perr != nil && ctx.Err() == nil {
			log.Error("depositledger: crypto pool sync (%s:%s): %v", key.Provider, key.Asset, perr)
		} else if n > 0 {
			log.Info("depositledger: credited %d crypto deposit(s) via %s:%s", n, key.Provider, key.Asset)
		}
		return
	}

	// On-chain RPC watcher work item.
	aw := st.assetWatchers[key.assetKey()]
	if aw == nil {
		rec.idleSkips.Add(1)
		return
	}
	items, err := s.loadAssetWorkItems(ctx, item)
	if err != nil {
		if ctx.Err() == nil {
			log.Error("depositledger: load unresolved intents for %s: %v", key.assetKey(), err)
		}
		rec.recordWorkOutcome(key, nil, nil, nil, nil, err, s.now())
		return
	}
	if len(items) == 0 {
		rec.idleSkips.Add(1)
		rec.recordWorkOutcome(key, nil, nil, nil, nil, nil, s.now())
		return
	}

	wCtx, cancel := context.WithTimeout(ctx, watcherSyncTimeout)
	n, werr := s.runAssetWatcher(wCtx, aw, key, items)
	cancel()
	if werr != nil && ctx.Err() == nil {
		log.Error("depositledger: crypto deposit sync (%s): %v", key.assetKey(), werr)
	} else if n > 0 {
		log.Info("depositledger: credited %d crypto deposit(s) on %s", n, key.assetKey())
	}
}

func (s *Service) loadAssetWorkItems(ctx context.Context, item *workItem) ([]depositwatch.Watched, error) {
	rec := s.reconciler()
	cursors := s.assetCursors(ctx, s.state())
	ctx = withOrgCache(ctx, rec)
	ctx = withAssetCursors(ctx, cursors)
	if item.allowTerminal {
		ctx = withAllowTerminal(ctx)
	}
	key := item.Key
	if us, ok := s.store.(UnresolvedStore); ok {
		if !item.fullKey && len(item.targeted) > 0 {
			var out []depositwatch.Watched
			seen := make(map[intentRef]bool, len(item.targeted))
			for ref := range item.targeted {
				got, n, err := us.WatchedUnresolvedFor(ctx, ref.Org, key.Chain, key.Asset, ref.IntentID)
				rec.rowsDeserialized.Add(n)
				if err != nil {
					return nil, err
				}
				if len(got) == 0 {
					rec.evictIntent(ref.Org, ref.IntentID)
					continue
				}
				for _, w := range got {
					wref := intentRef{Org: w.Org, IntentID: w.IntentID}
					if !seen[wref] {
						seen[wref] = true
						out = append(out, w)
					}
				}
			}
			return out, nil
		}
		got, n, err := us.WatchedUnresolvedFor(ctx, "", key.Chain, key.Asset, "")
		rec.rowsDeserialized.Add(n)
		return got, err
	}
	raw, err := s.store.Watched(ctx, key.Chain, key.Asset)
	if err != nil {
		return nil, err
	}
	return filterUnresolvedSlice(raw, cursors[key.assetKey()]), nil
}

func (s *Service) loadPoolWorkItems(ctx context.Context, st *state, dp processor.DepositPoolProcessor, item *workItem) ([]poolWatchedPair, []depositwatch.Watched, error) {
	rec := s.reconciler()
	ctx = withOrgCache(ctx, rec)
	key := item.Key
	contractPrefix := fmtPoolPrefix(dp)

	if us, ok := s.store.(UnresolvedStore); ok && !item.fullKey && len(item.targeted) > 0 {
		byChain := make(map[string][]depositwatch.Watched)
		var flat []depositwatch.Watched
		for ref := range item.targeted {
			got, n, err := us.WatchedUnresolvedFor(ctx, ref.Org, "", key.Asset, ref.IntentID)
			rec.rowsDeserialized.Add(n)
			if err != nil {
				return nil, nil, err
			}
			if len(got) == 0 {
				rec.evictIntent(ref.Org, ref.IntentID)
				continue
			}
			for _, w := range got {
				if !isUnresolvedStatus(w.Status) {
					rec.evictIntent(w.Org, w.IntentID)
					continue
				}
				chain := s.inferChainForIntent(st, dp, w, key.Asset, contractPrefix)
				if chain == "" {
					continue
				}
				byChain[chain] = append(byChain[chain], w)
				flat = append(flat, w)
			}
		}
		var pairs []poolWatchedPair
		for chain, items := range byChain {
			pairs = append(pairs, poolWatchedPair{chain: chain, token: key.Asset, items: items})
		}
		return pairs, flat, nil
	}

	allWatched, err := s.prefetchUnresolved(ctx, st)
	if err != nil {
		return nil, nil, err
	}
	byToken, err := s.collectPoolTokens(ctx, st, dp, allWatched)
	if err != nil {
		return nil, nil, err
	}
	pairs := byToken[key.Asset]
	var flat []depositwatch.Watched
	for _, p := range pairs {
		flat = append(flat, p.items...)
	}
	return pairs, flat, nil
}

func fmtPoolPrefix(dp processor.DepositPoolProcessor) string {
	return poolContractPrefix + string(dp.Type()) + ":"
}

func (s *Service) inferChainForIntent(st *state, dp processor.DepositPoolProcessor, w depositwatch.Watched, token, contractPrefix string) string {
	// WalletID for pool providers encodes "<provider>:<chain>:<token>:<addr>".
	parts := strings.Split(w.Wallet, ":")
	if len(parts) >= 3 && strings.EqualFold(parts[0], string(dp.Type())) && parts[1] != "" {
		return strings.ToLower(strings.TrimSpace(parts[1]))
	}
	for _, a := range st.assets {
		if strings.EqualFold(a.Token, token) && (dp.OwnsWallet(w.Wallet) || strings.HasPrefix(a.Contract, contractPrefix)) {
			return strings.ToLower(strings.TrimSpace(a.Chain))
		}
	}
	return ""
}

// hydrate discovers unresolved intents from the store (for restart recovery on
// Start and for low-frequency safety-net sweeps) without touching settled or
// expired historical records. Zero-work fast path when no unresolved intents exist.
func (s *Service) hydrate(ctx context.Context, st *state, startup bool) {
	if !s.Enabled() {
		return
	}
	rec := s.reconciler()
	if startup {
		rec.hydrationRuns.Add(1)
	} else {
		rec.safetyNetSweeps.Add(1)
	}
	if len(st.pools) > 0 && !st.poolsWarmed.Load() {
		s.warmWG.Add(1)
		go func() {
			defer s.warmWG.Done()
			warmDepositPools(ctx, st)
		}()
	}

	allWatched, err := s.prefetchUnresolved(ctx, st)
	if err != nil {
		if ctx.Err() == nil {
			log.Error("depositledger: hydrate unresolved intents: %v", err)
		}
		return
	}
	if !hasAnyWatched(allWatched) {
		rec.idleSkips.Add(1)
		return
	}

	now := s.now()
	// Enqueue coalesced work keys for active on-chain assets.
	for assetKey, items := range allWatched {
		if len(items) == 0 {
			continue
		}
		chain, token := splitAssetKey(assetKey)
		if _, ok := st.assetWatchers[assetKey]; ok {
			key := WorkKey{Chain: chain, Asset: token}.normalized()
			wItem := &workItem{Key: key, RequestedAt: now, fullKey: true}
			for _, w := range items {
				rec.trackIntent(w.Org, w.IntentID, chain, token, "", w.Status, time.Time{}, now, startup)
			}
			rec.enqueueWork(wItem)
		}
	}
	// Enqueue coalesced work keys for active pool tokens.
	for _, dp := range st.pools {
		byToken, cerr := s.collectPoolTokens(ctx, st, dp, allWatched)
		if cerr != nil {
			continue
		}
		pType := strings.ToLower(strings.TrimSpace(string(dp.Type())))
		for token, pairs := range byToken {
			key := WorkKey{Asset: token, Provider: pType}.normalized()
			wItem := &workItem{Key: key, RequestedAt: now, fullKey: true}
			for _, p := range pairs {
				for _, w := range p.items {
					rec.trackIntent(w.Org, w.IntentID, p.chain, token, pType, w.Status, time.Time{}, now, startup)
				}
			}
			rec.enqueueWork(wItem)
		}
	}

	if startup {
		s.expireDue(ctx, now)
	}
}

func (s *Service) expireDue(ctx context.Context, now time.Time) {
	exp, ok := s.store.(stalePendingExpirer)
	if !ok {
		return
	}
	last := s.lastExpireNano.Load()
	if last != 0 && now.Sub(time.Unix(0, last)) < expireSyncInterval {
		return
	}
	eCtx, cancel := context.WithTimeout(ctx, expireSyncTimeout)
	defer cancel()
	if _, err := exp.ExpireStalePending(eCtx, now); err == nil {
		s.lastExpireNano.Store(now.UnixNano())
	} else if ctx.Err() == nil {
		log.Warn("depositledger: expire stale pending intents: %v", err)
	}
}

// ExpireStalePending sweeps all stale pending deposit intents using the
// service's configured store (a no-op when the store does not support expiry).
func (s *Service) ExpireStalePending(ctx context.Context, now time.Time) (int, error) {
	if s == nil {
		return 0, nil
	}
	exp, ok := s.store.(stalePendingExpirer)
	if !ok {
		return 0, nil
	}
	return exp.ExpireStalePending(ctx, now)
}

// SyncPoolsIfStale runs only the DepositPoolProcessor status / pool pass (without
// scanning chain RPCs) when at least minAge has elapsed since the previous pool sync.
func (s *Service) SyncPoolsIfStale(ctx context.Context, minAge time.Duration) (int, error) {
	if s == nil {
		return 0, nil
	}
	st := s.state()
	if len(st.pools) == 0 {
		return 0, nil
	}
	if minAge > 0 {
		last := s.lastPoolSyncNano.Load()
		if last > 0 && time.Since(time.Unix(0, last)) < minAge {
			return 0, nil
		}
	}
	n, err := s.syncPools(ctx, st)
	s.lastPoolSyncNano.Store(s.now().UnixNano())
	return n, err
}

// Start begins the event-driven reconciliation coordinator and its bounded worker pool.
//
// On startup it hydrates any unresolved intents from the store (restart recovery)
// and credits whatever confirmed while the process was down. When no unresolved
// intents exist, the coordinator sleeps with zero DB queries and zero RPC calls
// until woken by Enqueue/NotifyIntent/NotifyWebhook, an attached EventSource, or
// the low-frequency jittered safety-net sweep.
func (s *Service) Start() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		return // already running
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.cancel = cancel
	s.done = done
	go s.loop(ctx, done)
}

// Stop ends the schedule and waits for all in-flight workers to unwind cleanly.
func (s *Service) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.cancel, s.done = nil, nil
	s.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
}

func (s *Service) loop(ctx context.Context, done chan struct{}) {
	defer close(done)

	rec := s.reconciler()
	dispatchCh := make(chan *workItem, rec.maxWorkers)
	var workerWG sync.WaitGroup
	for i := 0; i < rec.maxWorkers; i++ {
		workerWG.Add(1)
		go func() {
			defer workerWG.Done()
			for item := range dispatchCh {
				if ctx.Err() != nil {
					rec.finishWork(item.Key)
					continue
				}
				rec.recordWorkerEnter()
				s.executeWorkItem(ctx, item)
				rec.recordWorkerExit()
			}
		}()
	}

	defer func() {
		close(dispatchCh)
		workerWG.Wait()
		s.warmWG.Wait()
	}()

	dispatchReady := func() {
		now := s.now()
		rec.mu.Lock()
		free := rec.maxWorkers - len(rec.inFlight)
		rec.mu.Unlock()
		if free <= 0 {
			return
		}
		for _, item := range rec.popReady(now, free) {
			dispatchCh <- item
		}
	}

	// Startup hydration: recover unresolved intents after restart immediately.
	s.hydrate(ctx, s.state(), true)
	dispatchReady()

	nextSafetyNet := s.now().Add(rec.jitterDuration(rec.safetyNetInterval))
	eventSrc := s.eventSrc

	timer := time.NewTimer(rec.nextWakeDelay(s.now(), nextSafetyNet))
	defer timer.Stop()

	resetTimer := func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		delay := rec.nextWakeDelay(s.now(), nextSafetyNet)
		timer.Reset(delay)
	}

	for {
		select {
		case <-ctx.Done():
			return

		case <-rec.wakeCh:
			dispatchReady()
			resetTimer()

		case ev, ok := <-eventSrc:
			if !ok {
				eventSrc = nil
				continue
			}
			s.Enqueue(ev)
			dispatchReady()
			resetTimer()

		case <-timer.C:
			now := s.now()
			_, hasExpired := rec.enqueueDueTracked(now)
			if hasExpired {
				s.expireDue(ctx, now)
			}
			if !now.Before(nextSafetyNet) {
				s.hydrate(ctx, s.state(), false)
				nextSafetyNet = s.now().Add(rec.jitterDuration(rec.safetyNetInterval))
			}
			dispatchReady()
			resetTimer()
		}
	}
}

// --- process-wide default (set at boot) ---

var defaultService *Service

// SetDefault installs the process-wide watcher. Called once at Bootstrap.
func SetDefault(s *Service) { defaultService = s }

// Default returns the process-wide watcher (may be a disabled Service).
func Default() *Service { return defaultService }

// NotifySettled retires a settled deposit address from the owning DepositPoolProcessor's
// rolling pool and triggers rotation of a fresh replacement address so future buyers
// never reuse a previously deposited wallet.
func (s *Service) NotifySettled(ctx context.Context, walletID, chain, token, address string) {
	if s != nil {
		s.lastReplenishNano.Store(0)
	}
	if strings.TrimSpace(address) == "" {
		return
	}
	owner := processor.PoolOwnerOfWallet(walletID)
	if owner == nil && s != nil {
		for _, dp := range s.state().pools {
			if dp.IsAvailable(ctx) {
				owner = dp
				break
			}
		}
	}
	if owner == nil || !owner.IsAvailable(ctx) {
		return
	}
	if err := owner.RetireAddress(ctx, chain, token, address); err != nil {
		log.Warn("depositledger: post-settlement address rotation (%s %s/%s %s) queued for retry: %v", owner.Type(), chain, token, address, err)
	}
}
