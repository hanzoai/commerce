package depositledger

import (
	"context"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hanzo.ai/commerce/billing/depositwatch"
	"hanzo.ai/commerce/models/cryptopaymentintent"
)

// EventKind classifies why a demand-driven deposit reconciliation event was emitted.
type EventKind string

const (
	EventIntentCreated EventKind = "intent.created"
	EventIntentUpdated EventKind = "intent.updated"
	EventChainWebhook  EventKind = "chain.webhook"
	EventProviderEvent EventKind = "provider.webhook"
	EventManualSync    EventKind = "manual.sync"
)

// DepositEvent signals that a specific deposit intent or (org, chain, asset, provider)
// tuple needs reconciliation without polling unrelated tenants or historical objects.
type DepositEvent struct {
	Kind     EventKind
	OrgID    string
	Chain    string
	Asset    string // token symbol, e.g. "usdc"
	Provider string // optional DepositPoolProcessor type (e.g. "kraken"); empty for on-chain RPC
	IntentID string // optional specific intent ID
	TxHash   string // optional webhook transaction hash hint
	At       time.Time
}

// WorkKey uniquely identifies a coalesced reconciliation unit by (chain, asset, provider).
// Provider is empty for direct on-chain RPC watchers, or the processor type (e.g. "kraken")
// for exchange/custody pool processors.
type WorkKey struct {
	Chain    string
	Asset    string
	Provider string
}

func (k WorkKey) normalized() WorkKey {
	return WorkKey{
		Chain:    strings.ToLower(strings.TrimSpace(k.Chain)),
		Asset:    strings.ToLower(strings.TrimSpace(k.Asset)),
		Provider: strings.ToLower(strings.TrimSpace(k.Provider)),
	}
}

func (k WorkKey) valid() bool {
	return k.Asset != "" && (k.Chain != "" || k.Provider != "")
}

func (k WorkKey) assetKey() string {
	return k.Chain + ":" + k.Asset
}

// ReconcileStats reports runtime counters for the demand-driven reconciler.
type ReconcileStats struct {
	EventsReceived     int64
	EventsCoalesced    int64
	WorkExecuted       int64
	IdleSkips          int64
	SafetyNetSweeps    int64
	HydrationRuns      int64
	BackoffSkips       int64
	MaxObservedWorkers int64
	ActiveIntents      int
	QueuedWorkKeys     int
	InFlightWorkKeys   int
	RowsDeserialized   int64
}

const (
	defaultMaxWorkers        = 4
	defaultSafetyNetInterval = 5 * time.Minute
	defaultBackoffBase       = 5 * time.Second
	defaultBackoffMax        = 5 * time.Minute
	defaultJitterFraction    = 0.20
	defaultPendingMaxCheck   = 2 * time.Minute
	defaultPoolReplenishGap  = 5 * time.Minute
)

type intentRef struct {
	Org      string
	IntentID string
}

type trackedIntent struct {
	Org             string
	IntentID        string
	Chain           string
	Asset           string
	Provider        string
	Status          cryptopaymentintent.Status
	ExpiresAt       time.Time
	NextCheckAt     time.Time
	LastCheckedAt   time.Time
	Failures        int
	ConsecutiveIdle int
}

type workItem struct {
	Key         WorkKey
	RequestedAt time.Time
	// targeted holds specific (org, intentID) refs requested by events.
	// fullKey is set when a safety-net sweep, manual sync, or intent-less
	// webhook requires checking all unresolved intents for Key.
	// allowTerminal permits a targeted webhook wakeup to re-check an already
	// settled or expired custody address (1 PK lookup, zero historical scan).
	targeted      map[intentRef]struct{}
	fullKey       bool
	allowTerminal bool
}

func (w *workItem) merge(other *workItem) {
	if other == nil {
		return
	}
	if other.RequestedAt.Before(w.RequestedAt) || w.RequestedAt.IsZero() {
		w.RequestedAt = other.RequestedAt
	}
	if other.allowTerminal {
		w.allowTerminal = true
	}
	if other.fullKey {
		w.fullKey = true
		w.targeted = nil
		return
	}
	if w.fullKey {
		return
	}
	if len(other.targeted) > 0 {
		if w.targeted == nil {
			w.targeted = make(map[intentRef]struct{}, len(other.targeted))
		}
		for ref := range other.targeted {
			w.targeted[ref] = struct{}{}
		}
	}
}

type providerBackoffState struct {
	failures      int
	nextAllowedAt time.Time
	lastErr       string
}

type orgCacheEntry struct {
	testMode  bool
	expiresAt time.Time
}

// reconciler coordinates event-driven wakeups, coalesced work deduplication,
// active-intent scheduling, and exponential backoff with jitter.
type reconciler struct {
	mu sync.Mutex

	maxWorkers        int
	baseCheckInterval time.Duration
	maxPendingCheck   time.Duration
	safetyNetInterval time.Duration
	backoffBase       time.Duration
	backoffMax        time.Duration
	jitterFraction    float64
	randFloat64       func() float64

	// Coalesced work queue keyed by WorkKey{Chain, Asset, Provider}.
	queued   map[WorkKey]*workItem
	order    []WorkKey
	inFlight map[WorkKey]bool
	dirty    map[WorkKey]*workItem

	// Active unresolved intent index, strictly isolated per (Org, IntentID).
	tracked map[intentRef]*trackedIntent

	// Per-(chain, asset, provider) backoff state for transient RPC/provider errors.
	backoff map[WorkKey]*providerBackoffState

	// Per-service org TestMode cache to avoid re-deserializing Organization rows.
	orgCache map[string]orgCacheEntry

	// Striped per-WorkKey execution locks so concurrent SyncOnce / loop passes
	// never execute overlapping calls for the same (chain, asset, provider).
	execLocks [64]sync.Mutex

	wakeCh chan struct{}

	// Atomic metrics counters.
	eventsReceived     atomic.Int64
	eventsCoalesced    atomic.Int64
	workExecuted       atomic.Int64
	idleSkips          atomic.Int64
	safetyNetSweeps    atomic.Int64
	hydrationRuns      atomic.Int64
	backoffSkips       atomic.Int64
	activeWorkers      atomic.Int64
	maxObservedWorkers atomic.Int64
	rowsDeserialized   atomic.Int64
}

func newReconciler(cfg reconcilerConfig) *reconciler {
	maxWorkers := cfg.maxWorkers
	if maxWorkers <= 0 {
		maxWorkers = defaultMaxWorkers
	}
	baseCheck := cfg.baseCheckInterval
	if baseCheck <= 0 {
		baseCheck = defaultInterval
	}
	maxPending := defaultPendingMaxCheck
	if baseCheck > maxPending {
		maxPending = baseCheck
	}
	if baseCheck < time.Second {
		maxPending = baseCheck * 4
	}
	safetyNet := cfg.safetyNetInterval
	if safetyNet <= 0 {
		safetyNet = defaultSafetyNetInterval
	}
	backoffBase := cfg.backoffBase
	if backoffBase <= 0 {
		backoffBase = defaultBackoffBase
	}
	backoffMax := cfg.backoffMax
	if backoffMax <= 0 {
		backoffMax = defaultBackoffMax
	}
	if backoffMax < backoffBase {
		backoffMax = backoffBase
	}
	jitter := cfg.jitterFraction
	if jitter < 0 {
		jitter = 0
	}
	if jitter > 0.5 {
		jitter = 0.5
	}
	rng := cfg.randFloat64
	if rng == nil {
		rng = rand.Float64
	}
	return &reconciler{
		maxWorkers:        maxWorkers,
		baseCheckInterval: baseCheck,
		maxPendingCheck:   maxPending,
		safetyNetInterval: safetyNet,
		backoffBase:       backoffBase,
		backoffMax:        backoffMax,
		jitterFraction:    jitter,
		randFloat64:       rng,
		queued:            make(map[WorkKey]*workItem),
		inFlight:          make(map[WorkKey]bool),
		dirty:             make(map[WorkKey]*workItem),
		tracked:           make(map[intentRef]*trackedIntent),
		backoff:           make(map[WorkKey]*providerBackoffState),
		orgCache:          make(map[string]orgCacheEntry),
		wakeCh:            make(chan struct{}, 1),
	}
}

type reconcilerConfig struct {
	maxWorkers        int
	baseCheckInterval time.Duration
	safetyNetInterval time.Duration
	backoffBase       time.Duration
	backoffMax        time.Duration
	jitterFraction    float64
	randFloat64       func() float64
}

// signal wakes the coordinator goroutine without blocking.
func (r *reconciler) signal() {
	select {
	case r.wakeCh <- struct{}{}:
	default:
	}
}

// jitterDuration applies symmetric multiplicative jitter in [1-f, 1+f] to d.
func (r *reconciler) jitterDuration(d time.Duration) time.Duration {
	if d <= 0 || r.jitterFraction <= 0 {
		return d
	}
	// Map rand in [0, 1) to [-jitterFraction, +jitterFraction).
	u := r.randFloat64()
	if u < 0 {
		u = 0
	}
	if u >= 1 {
		u = math.Nextafter(1, 0)
	}
	factor := 1.0 + (u*2.0-1.0)*r.jitterFraction
	out := time.Duration(float64(d) * factor)
	if out <= 0 {
		return time.Millisecond
	}
	return out
}

// computeBackoff calculates exponential backoff with jitter for the given 1-based failure count.
func (r *reconciler) computeBackoff(failures int) time.Duration {
	if failures <= 0 {
		return 0
	}
	shift := failures - 1
	if shift > 16 {
		shift = 16
	}
	base := float64(r.backoffBase) * math.Pow(2, float64(shift))
	maxD := float64(r.backoffMax)
	if base > maxD {
		base = maxD
	}
	return r.jitterDuration(time.Duration(base))
}

// enqueueWork adds or coalesces a workItem into the bounded work queue.
// Returns true if the event was coalesced into an already-queued or in-flight WorkKey.
func (r *reconciler) enqueueWork(item *workItem) (coalesced bool) {
	if item == nil {
		return false
	}
	key := item.Key.normalized()
	if !key.valid() {
		return false
	}
	item.Key = key

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.inFlight[key] {
		if existing, ok := r.dirty[key]; ok {
			existing.merge(item)
		} else {
			r.dirty[key] = item
		}
		r.eventsCoalesced.Add(1)
		return true
	}
	if existing, ok := r.queued[key]; ok {
		existing.merge(item)
		r.eventsCoalesced.Add(1)
		return true
	}
	r.queued[key] = item
	r.order = append(r.order, key)
	return false
}

// popReady pops up to limit ready work items whose provider backoff has elapsed.
// Items still in backoff remain queued until their backoff window expires.
func (r *reconciler) popReady(now time.Time, limit int) []*workItem {
	if limit <= 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	if len(r.order) == 0 {
		return nil
	}
	var out []*workItem
	var remaining []WorkKey
	for _, key := range r.order {
		item, ok := r.queued[key]
		if !ok {
			continue
		}
		if len(out) >= limit {
			remaining = append(remaining, key)
			continue
		}
		if b := r.backoff[key]; b != nil && now.Before(b.nextAllowedAt) {
			r.backoffSkips.Add(1)
			remaining = append(remaining, key)
			continue
		}
		delete(r.queued, key)
		r.inFlight[key] = true
		out = append(out, item)
	}
	r.order = remaining
	return out
}

// finishWork marks key as no longer in-flight. If a coalesced event arrived
// while the key was executing, it is promoted to the queue immediately.
func (r *reconciler) finishWork(key WorkKey) (requeued bool) {
	key = key.normalized()
	r.mu.Lock()
	delete(r.inFlight, key)
	if d, ok := r.dirty[key]; ok {
		delete(r.dirty, key)
		if existing, qok := r.queued[key]; qok {
			existing.merge(d)
		} else {
			r.queued[key] = d
			r.order = append(r.order, key)
		}
		requeued = true
	}
	r.mu.Unlock()
	if requeued {
		r.signal()
	}
	return requeued
}

// lockWorkKey serializes execution of a specific (chain, asset, provider)
// WorkKey across concurrent SyncOnce and background worker passes without
// dropping callers or cross-blocking unrelated chains/providers.
func (r *reconciler) lockWorkKey(key WorkKey) func() {
	key = key.normalized()
	h := fnv.New32a()
	_, _ = h.Write([]byte(key.Chain))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(key.Asset))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(key.Provider))
	idx := h.Sum32() % uint32(len(r.execLocks))
	r.execLocks[idx].Lock()
	return r.execLocks[idx].Unlock
}

// trackIntent upserts an active unresolved intent or evicts a terminal intent.
func (r *reconciler) trackIntent(org, intentID, chain, asset, provider string, status cryptopaymentintent.Status, expiresAt, now time.Time, immediate bool) {
	org = strings.TrimSpace(org)
	intentID = strings.TrimSpace(intentID)
	if org == "" || intentID == "" {
		return
	}
	ref := intentRef{Org: org, IntentID: intentID}
	r.mu.Lock()
	defer r.mu.Unlock()

	if status != "" && !isUnresolvedStatus(status) {
		delete(r.tracked, ref)
		return
	}
	if status == "" {
		status = cryptopaymentintent.Pending
	}
	chain = strings.ToLower(strings.TrimSpace(chain))
	asset = strings.ToLower(strings.TrimSpace(asset))
	provider = strings.ToLower(strings.TrimSpace(provider))

	existing, ok := r.tracked[ref]
	if !ok {
		r.tracked[ref] = &trackedIntent{
			Org:         org,
			IntentID:    intentID,
			Chain:       chain,
			Asset:       asset,
			Provider:    provider,
			Status:      status,
			ExpiresAt:   expiresAt,
			NextCheckAt: now,
		}
		return
	}
	if chain != "" {
		existing.Chain = chain
	}
	if asset != "" {
		existing.Asset = asset
	}
	if provider != "" {
		existing.Provider = provider
	}
	existing.Status = status
	if !expiresAt.IsZero() {
		existing.ExpiresAt = expiresAt
	}
	if immediate {
		existing.NextCheckAt = now
		existing.ConsecutiveIdle = 0
	}
}

// evictIntent removes a resolved/expired intent from the active tracker.
func (r *reconciler) evictIntent(org, intentID string) {
	org = strings.TrimSpace(org)
	intentID = strings.TrimSpace(intentID)
	if org == "" || intentID == "" {
		return
	}
	r.mu.Lock()
	delete(r.tracked, intentRef{Org: org, IntentID: intentID})
	r.mu.Unlock()
}

// recordWorkOutcome updates backoff and nextCheckAt for key and its intents.
func (r *reconciler) recordWorkOutcome(key WorkKey, watched []depositwatch.Watched, credited, sighted, unsighted map[intentRef]bool, err error, now time.Time) {
	key = key.normalized()
	r.mu.Lock()
	defer r.mu.Unlock()

	if err != nil {
		b := r.backoff[key]
		if b == nil {
			b = &providerBackoffState{}
			r.backoff[key] = b
		}
		b.failures++
		delay := r.computeBackoff(b.failures)
		b.nextAllowedAt = now.Add(delay)
		b.lastErr = err.Error()

		for _, w := range watched {
			ref := intentRef{Org: w.Org, IntentID: w.IntentID}
			if ti := r.tracked[ref]; ti != nil {
				ti.Failures++
				ti.LastCheckedAt = now
				intentDelay := r.computeBackoff(ti.Failures)
				next := now.Add(max(delay, intentDelay))
				if next.After(ti.NextCheckAt) {
					ti.NextCheckAt = next
				}
			}
		}
		return
	}

	// Success: reset provider backoff.
	delete(r.backoff, key)

	seenInPass := make(map[intentRef]bool, len(watched))
	for _, w := range watched {
		ref := intentRef{Org: w.Org, IntentID: w.IntentID}
		seenInPass[ref] = true
		if credited[ref] || !isUnresolvedStatus(w.Status) {
			delete(r.tracked, ref)
			continue
		}
		ti := r.tracked[ref]
		if ti == nil {
			ti = &trackedIntent{
				Org:      w.Org,
				IntentID: w.IntentID,
				Chain:    key.Chain,
				Asset:    key.Asset,
				Provider: key.Provider,
				Status:   w.Status,
			}
			r.tracked[ref] = ti
		}
		ti.Failures = 0
		ti.LastCheckedAt = now
		switch {
		case unsighted[ref]:
			ti.Status = cryptopaymentintent.Pending
			ti.ConsecutiveIdle = 0
			ti.NextCheckAt = now.Add(r.jitterDuration(r.baseCheckInterval))
		case sighted[ref] || w.Status == cryptopaymentintent.Confirming:
			ti.Status = cryptopaymentintent.Confirming
			ti.ConsecutiveIdle = 0
			ti.NextCheckAt = now.Add(r.jitterDuration(r.baseCheckInterval))
		default:
			ti.Status = cryptopaymentintent.Pending
			ti.ConsecutiveIdle++
			shift := ti.ConsecutiveIdle - 1
			if shift > 3 {
				shift = 3
			}
			step := r.baseCheckInterval << shift
			if step > r.maxPendingCheck {
				step = r.maxPendingCheck
			}
			ti.NextCheckAt = now.Add(r.jitterDuration(step))
		}
	}

	// Any tracked intent for this key that was NOT returned as unresolved has transitioned
	// to a terminal status (e.g. settled or expired externally); evict it cleanly.
	for ref, ti := range r.tracked {
		if ti.Chain == key.Chain && ti.Asset == key.Asset && ti.Provider == key.Provider && !seenInPass[ref] {
			if !ti.LastCheckedAt.IsZero() || len(watched) == 0 {
				delete(r.tracked, ref)
			}
		}
	}
}

// enqueueDueTracked scans tracked unresolved intents and enqueues any due work keys.
func (r *reconciler) enqueueDueTracked(now time.Time) (dueCount int, hasExpired bool) {
	r.mu.Lock()
	dueItems := make(map[WorkKey]*workItem)
	for ref, ti := range r.tracked {
		if !ti.ExpiresAt.IsZero() && ti.Status == cryptopaymentintent.Pending && !now.Before(ti.ExpiresAt) {
			hasExpired = true
		}
		if !ti.NextCheckAt.IsZero() && now.Before(ti.NextCheckAt) {
			continue
		}
		key := WorkKey{Chain: ti.Chain, Asset: ti.Asset, Provider: ti.Provider}.normalized()
		if !key.valid() {
			continue
		}
		if b := r.backoff[key]; b != nil && now.Before(b.nextAllowedAt) {
			continue
		}
		dueCount++
		item := dueItems[key]
		if item == nil {
			item = &workItem{
				Key:         key,
				RequestedAt: now,
				targeted:    make(map[intentRef]struct{}),
			}
			dueItems[key] = item
		}
		item.targeted[ref] = struct{}{}
	}
	r.mu.Unlock()

	for _, item := range dueItems {
		r.enqueueWork(item)
	}
	return dueCount, hasExpired
}

// nextWakeDelay computes how long the coordinator should sleep before the next
// due intent check, backoff expiry, intent expiry, or safety-net sweep.
func (r *reconciler) nextWakeDelay(now, nextSafetyNet time.Time) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()

	earliest := nextSafetyNet
	hasWorkerSlot := len(r.inFlight) < r.maxWorkers

	// Check queued items: only wake immediately if a worker slot is actually free.
	// When all maxWorkers are busy, worker completion signals wakeCh directly.
	for _, key := range r.order {
		b := r.backoff[key]
		if b == nil || !now.Before(b.nextAllowedAt) {
			if hasWorkerSlot {
				return 0
			}
			continue
		}
		if b.nextAllowedAt.Before(earliest) {
			earliest = b.nextAllowedAt
		}
	}

	// Check tracked unresolved intents.
	for _, ti := range r.tracked {
		key := (WorkKey{Chain: ti.Chain, Asset: ti.Asset, Provider: ti.Provider}).normalized()
		if ti.Status == cryptopaymentintent.Pending && !ti.ExpiresAt.IsZero() && ti.ExpiresAt.Before(earliest) {
			earliest = ti.ExpiresAt
		}
		if r.inFlight[key] {
			continue
		}
		if _, alreadyQueued := r.queued[key]; alreadyQueued {
			continue
		}
		due := ti.NextCheckAt
		if b := r.backoff[key]; b != nil && b.nextAllowedAt.After(due) {
			due = b.nextAllowedAt
		}
		if due.IsZero() || !now.Before(due) {
			if hasWorkerSlot {
				return 0
			}
			continue
		}
		if due.Before(earliest) {
			earliest = due
		}
	}

	if earliest.IsZero() {
		return r.safetyNetInterval
	}
	d := earliest.Sub(now)
	if d < 0 {
		if hasWorkerSlot {
			return 0
		}
		return r.safetyNetInterval
	}
	return d
}

// recordWorkerEnter tracks live and peak worker concurrency.
func (r *reconciler) recordWorkerEnter() {
	cur := r.activeWorkers.Add(1)
	for {
		peak := r.maxObservedWorkers.Load()
		if cur <= peak || r.maxObservedWorkers.CompareAndSwap(peak, cur) {
			break
		}
	}
}

func (r *reconciler) recordWorkerExit() {
	r.activeWorkers.Add(-1)
}

func (r *reconciler) stats() ReconcileStats {
	r.mu.Lock()
	active := len(r.tracked)
	queued := len(r.queued)
	inFlight := len(r.inFlight)
	r.mu.Unlock()
	return ReconcileStats{
		EventsReceived:     r.eventsReceived.Load(),
		EventsCoalesced:    r.eventsCoalesced.Load(),
		WorkExecuted:       r.workExecuted.Load(),
		IdleSkips:          r.idleSkips.Load(),
		SafetyNetSweeps:    r.safetyNetSweeps.Load(),
		HydrationRuns:      r.hydrationRuns.Load(),
		BackoffSkips:       r.backoffSkips.Load(),
		MaxObservedWorkers: r.maxObservedWorkers.Load(),
		ActiveIntents:      active,
		QueuedWorkKeys:     queued,
		InFlightWorkKeys:   inFlight,
		RowsDeserialized:   r.rowsDeserialized.Load(),
	}
}

func (r *reconciler) lookupOrgTestMode(name string, now time.Time) (testMode bool, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, found := r.orgCache[name]
	if !found || now.After(entry.expiresAt) {
		return false, false
	}
	return entry.testMode, true
}

func (r *reconciler) cacheOrgTestMode(name string, testMode bool, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.orgCache) >= 2048 {
		clear(r.orgCache)
	}
	r.orgCache[name] = orgCacheEntry{
		testMode:  testMode,
		expiresAt: now.Add(5 * time.Minute),
	}
}

type orgCacheCtxKey struct{}

func withOrgCache(ctx context.Context, r *reconciler) context.Context {
	if r == nil {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, orgCacheCtxKey{}, r)
}

func orgCacheFromContext(ctx context.Context) *reconciler {
	if ctx == nil {
		return nil
	}
	r, _ := ctx.Value(orgCacheCtxKey{}).(*reconciler)
	return r
}

type assetCursorsCtxKey struct{}

// withAssetCursors attaches the per-asset last committed scan block (keyed by
// lower(chain)+":"+lower(token)) so WatchedUnresolved/WatchedUnresolvedFor also
// retain Succeeded intents whose settlement BlockNumber is still inside the
// uncommitted scan window (BlockNumber > cursor).
func withAssetCursors(ctx context.Context, cursors map[string]uint64) context.Context {
	if len(cursors) == 0 {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, assetCursorsCtxKey{}, cursors)
}

func assetCursorsFromContext(ctx context.Context) map[string]uint64 {
	if ctx == nil {
		return nil
	}
	m, _ := ctx.Value(assetCursorsCtxKey{}).(map[string]uint64)
	return m
}

type allowTerminalCtxKey struct{}

// withAllowTerminal marks a targeted single-intent lookup (e.g. an explicit
// webhook wakeup) as eligible to return an already-settled or expired custody
// intent so late/repeat deposits to a minted custody address are still honored.
func withAllowTerminal(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, allowTerminalCtxKey{}, true)
}

func allowTerminalFromContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(allowTerminalCtxKey{}).(bool)
	return v
}

func isUnresolvedStatus(st cryptopaymentintent.Status) bool {
	return st == cryptopaymentintent.Pending || st == cryptopaymentintent.Confirming
}

// isUncommittedSettled reports whether a settled intent's block has not yet
// been committed past cursor (i.e. it still sits inside [cursor+1 .. head]
// where sibling logs in the same transaction or block may still arrive).
func isUncommittedSettled(st cryptopaymentintent.Status, block uint64, cursor uint64) bool {
	return st == cryptopaymentintent.Succeeded && block > 0 && block > cursor
}

// backoffState reports the currently scheduled nextAllowedAt for a WorkKey (diagnostics/tests).
func (r *reconciler) backoffState(key WorkKey) (failures int, nextAllowed time.Time) {
	key = key.normalized()
	r.mu.Lock()
	defer r.mu.Unlock()
	if b := r.backoff[key]; b != nil {
		return b.failures, b.nextAllowedAt
	}
	return 0, time.Time{}
}
