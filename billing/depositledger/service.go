package depositledger

import (
	"context"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hanzo.ai/commerce/billing/depositwatch"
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
