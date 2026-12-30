package depositledger

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"hanzo.ai/commerce/billing/depositwatch"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/payment/processor"
)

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
