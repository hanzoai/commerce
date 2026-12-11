package depositledger

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"sort"
	"strings"
	"sync"
	"time"

	"hanzo.ai/commerce/billing/creditledger"
	"hanzo.ai/commerce/billing/depositwatch"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/mintauth"
	"hanzo.ai/commerce/models/cryptopaymentintent"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/transaction"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/models/unattributeddeposit"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/types"
	"hanzo.ai/commerce/util/nscontext"
)

// depositTag is the ledger tag every credited crypto deposit carries. It must
// classify as billing/bucket.Prepaid — REAL MONEY — because that is what it is:
// the customer bought balance with dollars. Landing it in the non-cash Credit
// bucket would be a quiet theft of capability, since credits may not be spent on
// GPUs. TestDepositTag_IsRealMoney pins this.
const depositTag = "crypto-deposit"

// PlanActivator opens a plan subscription paid by a confirmed crypto deposit,
// returning the opened subscription ID and the cents consumed by the plan's
// first period. Any remainder above consumedCents is credited to the wallet.
type PlanActivator func(ctx context.Context, orgName, subject string, intent *cryptopaymentintent.CryptoPaymentIntent, depositedCents int64, txHash string) (subID string, consumedCents int64, err error)

var planActivator PlanActivator

// SetPlanActivator registers the callback that activates plan subscriptions when
// a plan-bound crypto deposit confirms on-chain.
func SetPlanActivator(fn PlanActivator) { planActivator = fn }

// intentStore is the production depositwatch.Store: per-org deposit intents on
// one side, the commerce transaction ledger on the other.
type intentStore struct{}

var (
	_ depositwatch.Store           = intentStore{}
	_ depositwatch.AllWatchedStore = intentStore{}
	_ UnresolvedStore              = intentStore{}
)

// UnresolvedStore is an optional extension of depositwatch.Store that queries
// ONLY unresolved (pending / confirming) deposit intents using indexed status
// filters and incremental pagination, never scanning or deserializing settled,
// expired, failed, or refunded historical records.
type UnresolvedStore interface {
	depositwatch.Store
	WatchedUnresolved(ctx context.Context) (map[string][]depositwatch.Watched, int64, error)
	WatchedUnresolvedFor(ctx context.Context, org, chain, token, intentID string) ([]depositwatch.Watched, int64, error)
}

const intentPageSize = 256

// unresolvedStatuses lists the ONLY intent statuses eligible for deposit
// reconciliation. Terminal records (succeeded, expired, failed, refunded) are
// excluded at the query layer so historical rows are never deserialized.
var unresolvedStatuses = []cryptopaymentintent.Status{
	cryptopaymentintent.Pending,
	cryptopaymentintent.Confirming,
}

// ExpireStalePending sweeps every organization namespace holding pending
// intents and transitions all unfunded pending crypto deposit intents whose
// ExpiresAt <= now (or CreatedAt + 24h <= now when ExpiresAt is zero) to
// Expired, persisting Status, CancelledAt, and UpdatedAt cleanly in the
// datastore.
//
// Intents that are already confirming, succeeded/credited, refunded, failed,
// or have any sighted TxHash / confirmations / settlement amount are NEVER
// touched.
func ExpireStalePending(ctx context.Context, now time.Time) (int, error) {
	return intentStore{}.ExpireStalePending(ctx, now)
}

// intentOrgRef pairs an org name with its TestMode flag for deposit watcher sweeps.
type intentOrgRef struct {
	Name     string
	TestMode bool
}

func resolveOrgTestMode(ctx context.Context, name string) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	if rec := orgCacheFromContext(ctx); rec != nil {
		if tm, ok := rec.lookupOrgTestMode(name, time.Now().UTC()); ok {
			return tm
		}
		ds := datastore.New(ctx)
		o := organization.New(ds)
		tm := false
		if _, ok, qerr := organization.Query(ds).Filter("Name=", name).First(o); qerr == nil && ok {
			tm = o.TestMode()
			rec.cacheOrgTestMode(name, tm, time.Now().UTC())
		}
		return tm
	}
	ds := datastore.New(ctx)
	o := organization.New(ds)
	if _, ok, qerr := organization.Query(ds).Filter("Name=", name).First(o); qerr == nil && ok {
		return o.TestMode()
	}
	return false
}

// listCryptoIntentOrgRefs returns only the orgs that currently hold at least
// one live crypto-payment-intent when the datastore supports single-query
// tenant listing (PostgresDB), falling back to listing all organizations on
// per-tenant backends (SQLite / in-memory).
func listCryptoIntentOrgRefs(ctx context.Context, needTestMode bool) ([]intentOrgRef, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ds := datastore.New(ctx)
	if tenants, supported, err := ds.TenantsWithKind(ctx, "crypto-payment-intent"); supported {
		if err != nil {
			return nil, err
		}
		if len(tenants) == 0 {
			return nil, nil
		}
		refs := make([]intentOrgRef, 0, len(tenants))
		seen := make(map[string]bool, len(tenants))
		for _, raw := range tenants {
			name := strings.TrimSpace(raw)
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			testMode := false
			if needTestMode {
				testMode = resolveOrgTestMode(ctx, name)
			}
			refs = append(refs, intentOrgRef{Name: name, TestMode: testMode})
		}
		return refs, nil
	}

	orgs := make([]*organization.Organization, 0)
	if _, err := organization.Query(datastore.New(context.Background())).GetAll(&orgs); err != nil {
		return nil, err
	}
	refs := make([]intentOrgRef, 0, len(orgs))
	seen := make(map[string]bool, len(orgs))
	for _, o := range orgs {
		if o == nil {
			continue
		}
		name := strings.TrimSpace(o.Name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		refs = append(refs, intentOrgRef{Name: name, TestMode: o.TestMode()})
	}
	return refs, nil
}

func (intentStore) ExpireStalePending(ctx context.Context, now time.Time) (int, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	orgs, err := listCryptoIntentOrgRefs(ctx, false)
	if err != nil {
		return 0, fmt.Errorf("depositledger: list organizations for expiry sweep: %w", err)
	}

	expired := 0
	var errs []error
	for _, o := range orgs {
		if ctx != nil && ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}
		name := o.Name
		db := orgDB(name)

		// Collect candidate expired intent IDs across read-only paginated slices
		// before mutating status, so offset pagination never skips rows as
		// transitioned records leave the Status=pending result set.
		var candidateIDs []string
		seenIDs := make(map[string]bool)
		for offset := 0; ; {
			if ctx != nil && ctx.Err() != nil {
				errs = append(errs, ctx.Err())
				break
			}
			page := make([]*cryptopaymentintent.CryptoPaymentIntent, 0, intentPageSize)
			keys, qerr := cryptopaymentintent.Query(db).
				Filter("Status=", string(cryptopaymentintent.Pending)).
				Order("CreatedAt").
				Limit(intentPageSize).
				Offset(offset).
				GetAll(&page)
			if qerr != nil {
				errs = append(errs, fmt.Errorf("depositledger: list pending intents for org %s: %w", name, qerr))
				candidateIDs = nil
				break
			}
			for i, in := range page {
				if in == nil || i >= len(keys) || keys[i] == nil {
					continue
				}
				if in.Status != cryptopaymentintent.Pending ||
					strings.TrimSpace(in.TxHash) != "" ||
					in.Confirmations > 0 ||
					in.SettlementAmount > 0 ||
					!in.IsExpiredAt(now) {
					continue
				}
				id := db.EncodeKey(keys[i])
				if !seenIDs[id] {
					seenIDs[id] = true
					candidateIDs = append(candidateIDs, id)
				}
			}
			if len(page) < intentPageSize {
				break
			}
			offset += len(page)
		}

		for _, id := range candidateIDs {
			if ctx != nil && ctx.Err() != nil {
				errs = append(errs, ctx.Err())
				break
			}
			loaded := cryptopaymentintent.New(db)
			if err := loaded.GetById(id); err != nil {
				log.Warn("depositledger: load stale pending intent %s in org %s: %v", id, name, err)
				continue
			}
			if loaded.Status != cryptopaymentintent.Pending ||
				strings.TrimSpace(loaded.TxHash) != "" ||
				loaded.Confirmations > 0 ||
				loaded.SettlementAmount > 0 ||
				!loaded.IsExpiredAt(now) {
				continue
			}
			if err := loaded.MarkExpiredAt(now); err != nil {
				continue
			}
			if err := loaded.Update(); err != nil {
				log.Warn("depositledger: persist expired intent %s in org %s: %v", loaded.Id(), name, err)
				errs = append(errs, fmt.Errorf("depositledger: update expired intent %s in org %s: %w", loaded.Id(), name, err))
				continue
			}
			expired++
		}
	}
	if expired > 0 {
		log.Info("depositledger: auto-expired %d stale pending crypto deposit intent(s)", expired)
	}
	return expired, errors.Join(errs...)
}

// orgDB scopes the CENTRAL store to an org by namespace — the same store and
// scoping the card top-up, the HUSD projection and every balance read use. NOT
// NewNamespaced, which would split these credits into per-org SQLite files the
// balance gate never reads (see the note on api/billing.Deposit).
func orgDB(org string) *datastore.Datastore {
	return datastore.New(nscontext.WithNamespace(context.Background(), org))
}

func watchedFromIntent(org string, testMode bool, id string, in *cryptopaymentintent.CryptoPaymentIntent) depositwatch.Watched {
	return depositwatch.Watched{
		Org:       org,
		Test:      testMode,
		IntentID:  id,
		Subject:   in.CustomerRef,
		Address:   in.DepositAddress,
		Wallet:    in.WalletID,
		Tag:       in.AddressTag,
		Status:    in.Status,
		TxHash:    in.TxHash,
		Block:     uint64(in.BlockNumber),
		CreatedAt: in.CreatedAt,
	}
}

// queryOrgUnresolved fetches ONLY unresolved (pending / confirming) intents — plus
// any Succeeded intents whose settlement BlockNumber is still inside the asset's
// uncommitted scan window (BlockNumber > cursor) — for a single org using
// status-filtered, incrementally paginated queries. Settled historical intents
// past the committed cursor and expired/failed/refunded records are never
// loaded or decoded.
func queryOrgUnresolved(ctx context.Context, org string, testMode bool, chain, token string) ([]depositwatch.Watched, int64, error) {
	db := orgDB(org)
	var out []depositwatch.Watched
	var deserialized int64
	seen := make(map[string]bool)

	for _, status := range unresolvedStatuses {
		for offset := 0; ; {
			if ctx != nil && ctx.Err() != nil {
				return nil, deserialized, ctx.Err()
			}
			q := cryptopaymentintent.Query(db).Filter("Status=", string(status))
			if chain != "" {
				q = q.Filter("Chain=", chain)
			}
			if token != "" {
				q = q.Filter("Token=", token)
			}
			page := make([]*cryptopaymentintent.CryptoPaymentIntent, 0, intentPageSize)
			keys, err := q.Order("CreatedAt").Limit(intentPageSize).Offset(offset).GetAll(&page)
			if err != nil {
				return nil, deserialized, err
			}
			deserialized += int64(len(page))
			for i, in := range page {
				if in == nil || in.DepositAddress == "" || in.CustomerRef == "" || i >= len(keys) || keys[i] == nil {
					continue
				}
				if !isUnresolvedStatus(in.Status) {
					continue
				}
				id := db.EncodeKey(keys[i])
				if seen[id] {
					continue
				}
				seen[id] = true
				out = append(out, watchedFromIntent(org, testMode, id, in))
			}
			if len(page) < intentPageSize {
				break
			}
			offset += len(page)
		}
	}

	// Retain Succeeded intents whose settlement block has not yet been committed
	// past the asset's scan cursor (BlockNumber > cursor). At the exact block an
	// intent reaches finality (depth == required), BlockNumber == cursor + 1;
	// dropping it before cursor >= BlockNumber blinds the watcher to sibling
	// Transfer events in the same transaction or block.
	if chain != "" && token != "" {
		assetKey := strings.ToLower(strings.TrimSpace(chain)) + ":" + strings.ToLower(strings.TrimSpace(token))
		cursor, hasCursor := cursorForAsset(ctx, assetKey)
		if hasCursor {
			for offset := 0; ; {
				if ctx != nil && ctx.Err() != nil {
					return nil, deserialized, ctx.Err()
				}
				page := make([]*cryptopaymentintent.CryptoPaymentIntent, 0, intentPageSize)
				keys, err := cryptopaymentintent.Query(db).
					Filter("Status=", string(cryptopaymentintent.Succeeded)).
					Filter("Chain=", chain).
					Filter("Token=", token).
					Filter("BlockNumber>", int64(cursor)).
					Order("CreatedAt").
					Limit(intentPageSize).
					Offset(offset).
					GetAll(&page)
				if err != nil {
					return nil, deserialized, err
				}
				deserialized += int64(len(page))
				for i, in := range page {
					if in == nil || in.DepositAddress == "" || in.CustomerRef == "" || i >= len(keys) || keys[i] == nil {
						continue
					}
					if !isUncommittedSettled(in.Status, uint64(max(in.BlockNumber, 0)), cursor) {
						continue
					}
					id := db.EncodeKey(keys[i])
					if seen[id] {
						continue
					}
					seen[id] = true
					out = append(out, watchedFromIntent(org, testMode, id, in))
				}
				if len(page) < intentPageSize {
					break
				}
				offset += len(page)
			}
		}
	}
	return out, deserialized, nil
}

func cursorForAsset(ctx context.Context, assetKey string) (uint64, bool) {
	if cursors := assetCursorsFromContext(ctx); cursors != nil {
		last, ok := cursors[assetKey]
		return last, ok
	}
	if assetKey == "" {
		return 0, false
	}
	last, err := (cursorStore{}).Last(ctx, assetKey)
	if err != nil {
		return 0, false
	}
	return last, true
}

// querySingleUnresolved loads a single intent by primary key inside org's
// namespace. Used for event-driven wakeups naming an explicit (org, intentID)
// so idle/unrelated rows and unrelated tenants are never touched.
func querySingleUnresolved(ctx context.Context, org string, testMode bool, chain, token, intentID string) ([]depositwatch.Watched, int64, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, 0, ctx.Err()
	}
	db := orgDB(org)
	in := cryptopaymentintent.New(db)
	if err := in.GetById(intentID); err != nil {
		if errors.Is(err, datastore.ErrNoSuchEntity) {
			return nil, 0, nil
		}
		return nil, 0, err
	}
	if in.DepositAddress == "" || in.CustomerRef == "" {
		return nil, 1, nil
	}
	if chain != "" && !strings.EqualFold(string(in.Chain), chain) {
		return nil, 1, nil
	}
	if token != "" && !strings.EqualFold(in.Token, token) {
		return nil, 1, nil
	}
	if !isUnresolvedStatus(in.Status) {
		assetKey := strings.ToLower(strings.TrimSpace(string(in.Chain))) + ":" + strings.ToLower(strings.TrimSpace(in.Token))
		cursor, hasCursor := cursorForAsset(ctx, assetKey)
		uncommitted := hasCursor && isUncommittedSettled(in.Status, uint64(max(in.BlockNumber, 0)), cursor)
		if !uncommitted && !allowTerminalFromContext(ctx) {
			return nil, 1, nil
		}
	}
	return []depositwatch.Watched{watchedFromIntent(org, testMode, intentID, in)}, 1, nil
}

// WatchedUnresolved enumerates ONLY unresolved (pending / confirming) deposit
// intents — plus Succeeded intents still inside an asset's uncommitted scan
// window (BlockNumber > cursor) — across active orgs in a single status-filtered
// pass, keyed by lower(chain)+":"+lower(token). Historical settled/expired
// records past the committed cursor are never scanned or deserialized.
func (intentStore) WatchedUnresolved(ctx context.Context) (map[string][]depositwatch.Watched, int64, error) {
	orgs, err := listCryptoIntentOrgRefs(ctx, true)
	if err != nil {
		return nil, 0, fmt.Errorf("depositledger: list organizations: %w", err)
	}

	cursors := assetCursorsFromContext(ctx)
	var cursorAssets []string
	if len(cursors) > 0 {
		cursorAssets = make([]string, 0, len(cursors))
		for k := range cursors {
			cursorAssets = append(cursorAssets, k)
		}
		sort.Strings(cursorAssets)
	}

	out := make(map[string][]depositwatch.Watched)
	var totalDeserialized int64
	for _, o := range orgs {
		if ctx != nil && ctx.Err() != nil {
			return nil, totalDeserialized, ctx.Err()
		}
		db := orgDB(o.Name)
		seen := make(map[string]bool)
		for _, status := range unresolvedStatuses {
			for offset := 0; ; {
				if ctx != nil && ctx.Err() != nil {
					return nil, totalDeserialized, ctx.Err()
				}
				page := make([]*cryptopaymentintent.CryptoPaymentIntent, 0, intentPageSize)
				keys, qerr := cryptopaymentintent.Query(db).
					Filter("Status=", string(status)).
					Order("CreatedAt").
					Limit(intentPageSize).
					Offset(offset).
					GetAll(&page)
				if qerr != nil {
					return nil, totalDeserialized, fmt.Errorf("depositledger: list %s deposit intents for org %s: %w", status, o.Name, qerr)
				}
				totalDeserialized += int64(len(page))
				for i, in := range page {
					if in == nil || in.DepositAddress == "" || in.CustomerRef == "" || i >= len(keys) || keys[i] == nil {
						continue
					}
					if !isUnresolvedStatus(in.Status) {
						continue
					}
					id := db.EncodeKey(keys[i])
					if seen[id] {
						continue
					}
					seen[id] = true
					k := strings.ToLower(strings.TrimSpace(string(in.Chain))) + ":" + strings.ToLower(strings.TrimSpace(in.Token))
					out[k] = append(out[k], watchedFromIntent(o.Name, o.TestMode, id, in))
				}
				if len(page) < intentPageSize {
					break
				}
				offset += len(page)
			}
		}
		for _, assetKey := range cursorAssets {
			chain, token := splitAssetKey(assetKey)
			if chain == "" || token == "" {
				continue
			}
			cursor := cursors[assetKey]
			for offset := 0; ; {
				if ctx != nil && ctx.Err() != nil {
					return nil, totalDeserialized, ctx.Err()
				}
				page := make([]*cryptopaymentintent.CryptoPaymentIntent, 0, intentPageSize)
				keys, qerr := cryptopaymentintent.Query(db).
					Filter("Status=", string(cryptopaymentintent.Succeeded)).
					Filter("Chain=", chain).
					Filter("Token=", token).
					Filter("BlockNumber>", int64(cursor)).
					Order("CreatedAt").
					Limit(intentPageSize).
					Offset(offset).
					GetAll(&page)
				if qerr != nil {
					return nil, totalDeserialized, fmt.Errorf("depositledger: list uncommitted settled %s intents for org %s: %w", assetKey, o.Name, qerr)
				}
				totalDeserialized += int64(len(page))
				for i, in := range page {
					if in == nil || in.DepositAddress == "" || in.CustomerRef == "" || i >= len(keys) || keys[i] == nil {
						continue
					}
					if !isUncommittedSettled(in.Status, uint64(max(in.BlockNumber, 0)), cursor) {
						continue
					}
					id := db.EncodeKey(keys[i])
					if seen[id] {
						continue
					}
					seen[id] = true
					out[assetKey] = append(out[assetKey], watchedFromIntent(o.Name, o.TestMode, id, in))
				}
				if len(page) < intentPageSize {
					break
				}
				offset += len(page)
			}
		}
	}
	return out, totalDeserialized, nil
}

// WatchedUnresolvedFor fetches ONLY unresolved intents matching the optional
// (org, chain, token, intentID) filter. When org and intentID are both given,
// it performs a single primary-key lookup inside org's namespace.
func (intentStore) WatchedUnresolvedFor(ctx context.Context, org, chain, token, intentID string) ([]depositwatch.Watched, int64, error) {
	org = strings.TrimSpace(org)
	chain = strings.ToLower(strings.TrimSpace(chain))
	token = strings.ToLower(strings.TrimSpace(token))
	intentID = strings.TrimSpace(intentID)

	if org != "" {
		testMode := resolveOrgTestMode(ctx, org)
		if intentID != "" {
			return querySingleUnresolved(ctx, org, testMode, chain, token, intentID)
		}
		return queryOrgUnresolved(ctx, org, testMode, chain, token)
	}

	orgs, err := listCryptoIntentOrgRefs(ctx, true)
	if err != nil {
		return nil, 0, fmt.Errorf("depositledger: list organizations: %w", err)
	}
	var out []depositwatch.Watched
	var totalDeserialized int64
	for _, o := range orgs {
		if ctx != nil && ctx.Err() != nil {
			return nil, totalDeserialized, ctx.Err()
		}
		items, n, qerr := queryOrgUnresolved(ctx, o.Name, o.TestMode, chain, token)
		totalDeserialized += n
		if qerr != nil {
			return nil, totalDeserialized, fmt.Errorf("depositledger: list %s/%s deposit intents for org %s: %w", chain, token, o.Name, qerr)
		}
		out = append(out, items...)
	}
	return out, totalDeserialized, nil
}

// Watched enumerates unresolved (pending / confirming) deposit addresses for
// (chain, token) across active orgs without deserializing historical terminal
// records. Operator custody sweeps use allMintedForSweep instead.
func (s intentStore) Watched(ctx context.Context, chain, token string) ([]depositwatch.Watched, error) {
	out, _, err := s.WatchedUnresolvedFor(ctx, "", chain, token, "")
	return out, err
}

// WatchedAll enumerates unresolved (pending / confirming) deposit addresses
// across active orgs in ONE status-filtered pass (keyed by lower(chain)+":"+lower(token)).
func (s intentStore) WatchedAll(ctx context.Context) (map[string][]depositwatch.Watched, error) {
	out, _, err := s.WatchedUnresolved(ctx)
	return out, err
}

// allMintedForSweep enumerates every minted custody deposit address for
// (chain, token) regardless of status. Used ONLY by the operator-invoked
// `commerce sweep` command (never by the background reconciler) so already-
// settled custody addresses whose coins remain on-chain can be swept to treasury.
func (intentStore) allMintedForSweep(ctx context.Context, chain, token string) ([]depositwatch.Watched, error) {
	orgs, err := listCryptoIntentOrgRefs(ctx, true)
	if err != nil {
		return nil, fmt.Errorf("depositledger: list organizations: %w", err)
	}

	var out []depositwatch.Watched
	for _, o := range orgs {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		name := o.Name
		db := orgDB(name)
		intents := make([]*cryptopaymentintent.CryptoPaymentIntent, 0)
		keys, err := cryptopaymentintent.Query(db).
			Filter("Chain=", chain).
			Filter("Token=", token).
			GetAll(&intents)
		if err != nil {
			return nil, fmt.Errorf("depositledger: list %s/%s deposit intents for org %s: %w", chain, token, name, err)
		}
		for i, in := range intents {
			if in == nil || in.DepositAddress == "" || in.CustomerRef == "" || i >= len(keys) || keys[i] == nil {
				continue
			}
			out = append(out, watchedFromIntent(name, o.TestMode, db.EncodeKey(keys[i]), in))
		}
	}
	return out, nil
}

// scopedWatchedStore wraps a base depositwatch.Store for a single coalesced
// reconciliation pass: Watched/WatchedAll serve the already-loaded unresolved
// intents from memory (zero redundant DB queries), while Sight/Unsight/Credit
// delegate to base and record state transitions so the reconciler updates its
// active intent index without re-querying the datastore.
type scopedWatchedStore struct {
	base    depositwatch.Store
	watched map[string][]depositwatch.Watched

	mu        sync.Mutex
	credited  map[intentRef]bool
	sighted   map[intentRef]bool
	unsighted map[intentRef]bool
}

func newScopedWatchedStore(base depositwatch.Store, assetKey string, items []depositwatch.Watched) *scopedWatchedStore {
	m := make(map[string][]depositwatch.Watched, 1)
	if len(items) > 0 {
		m[assetKey] = items
	}
	return &scopedWatchedStore{
		base:      base,
		watched:   m,
		credited:  make(map[intentRef]bool),
		sighted:   make(map[intentRef]bool),
		unsighted: make(map[intentRef]bool),
	}
}

func newScopedWatchedStoreAll(base depositwatch.Store, all map[string][]depositwatch.Watched) *scopedWatchedStore {
	return &scopedWatchedStore{
		base:      base,
		watched:   all,
		credited:  make(map[intentRef]bool),
		sighted:   make(map[intentRef]bool),
		unsighted: make(map[intentRef]bool),
	}
}

func (s *scopedWatchedStore) Watched(_ context.Context, chain, token string) ([]depositwatch.Watched, error) {
	k := strings.ToLower(strings.TrimSpace(chain)) + ":" + strings.ToLower(strings.TrimSpace(token))
	return s.watched[k], nil
}

func (s *scopedWatchedStore) WatchedAll(_ context.Context) (map[string][]depositwatch.Watched, error) {
	return s.watched, nil
}

func (s *scopedWatchedStore) Sight(ctx context.Context, sg depositwatch.Sighting) error {
	err := s.base.Sight(ctx, sg)
	if err == nil && sg.Org != "" && sg.IntentID != "" {
		s.mu.Lock()
		s.sighted[intentRef{Org: sg.Org, IntentID: sg.IntentID}] = true
		s.mu.Unlock()
	}
	return err
}

func (s *scopedWatchedStore) Unsight(ctx context.Context, sg depositwatch.Sighting) error {
	err := s.base.Unsight(ctx, sg)
	if err == nil && sg.Org != "" && sg.IntentID != "" {
		s.mu.Lock()
		s.unsighted[intentRef{Org: sg.Org, IntentID: sg.IntentID}] = true
		s.mu.Unlock()
	}
	return err
}

func (s *scopedWatchedStore) Credit(ctx context.Context, c depositwatch.Credit) (bool, error) {
	written, err := s.base.Credit(ctx, c)
	if err == nil && c.Org != "" && c.IntentID != "" {
		s.mu.Lock()
		s.credited[intentRef{Org: c.Org, IntentID: c.IntentID}] = true
		s.mu.Unlock()
	}
	return written, err
}

func (s *scopedWatchedStore) RecordUnattributed(ctx context.Context, u depositwatch.Unattributed) error {
	return s.base.RecordUnattributed(ctx, u)
}

func (s *scopedWatchedStore) snapshot() (credited, sighted, unsighted map[intentRef]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.credited, s.sighted, s.unsighted
}

// Sight records a deposit that has been seen but is not yet deep enough to
// credit. It moves display state only. Idempotent: re-sighting the same
// transaction just deepens the confirmation count, and an intent that has moved
// on is left alone.
//
// It NEVER returns an error, and that is a deliberate split rather than
// swallowed error handling: this write moves no money, so failing the pass on it
// would stop every OTHER customer's deposit from being credited behind one
// customer's unreadable intent row. The failure is logged, and the next pass
// retries it — the block is still inside the re-scan window.
func (intentStore) Sight(_ context.Context, s depositwatch.Sighting) error {
	db := orgDB(s.Org)
	in := cryptopaymentintent.New(db)
	if err := in.GetById(s.IntentID); err != nil {
		log.Warn("depositledger: cannot sight intent %s (%s): %v", s.IntentID, s.TxHash, err)
		return nil
	}
	switch {
	case in.Status == cryptopaymentintent.Pending:
		if err := in.MarkConfirming(s.TxHash, int64(s.Block)); err != nil {
			return err
		}
	case in.Status == cryptopaymentintent.Confirming && strings.EqualFold(in.TxHash, s.TxHash):
		// The same deposit, deeper. Fall through and update the count.
	default:
		// Settled, expired, or already confirming a DIFFERENT deposit. The intent
		// carries one narrative; the money is carried per-transfer by the ledger,
		// so nothing is lost by leaving it.
		return nil
	}
	in.Confirmations = s.Confirmations
	in.BlockNumber = int64(s.Block)
	if minHold := time.Now().Add(24 * time.Hour); in.ExpiresAt.Before(minHold) {
		in.ExpiresAt = minHold
	}
	if err := in.Update(); err != nil {
		log.Warn("depositledger: cannot record sighting on intent %s: %v", s.IntentID, err)
	}
	return nil
}

// Unsight returns an intent to pending after the deposit it was confirming left
// the canonical chain. Display-only, and non-fatal for the same reason Sight is.
func (intentStore) Unsight(_ context.Context, s depositwatch.Sighting) error {
	db := orgDB(s.Org)
	in := cryptopaymentintent.New(db)
	if err := in.GetById(s.IntentID); err != nil {
		log.Warn("depositledger: cannot un-sight intent %s: %v", s.IntentID, err)
		return nil
	}
	if in.Status != cryptopaymentintent.Confirming || !strings.EqualFold(in.TxHash, s.TxHash) {
		return nil // already moved on; there is nothing to undo
	}
	if err := in.ClearSighting(); err != nil {
		return nil // not confirming any more; nothing to undo
	}
	if err := in.Update(); err != nil {
		log.Warn("depositledger: cannot clear reorged sighting on intent %s: %v", s.IntentID, err)
	}
	log.Info("depositledger: intent %s returned to pending — %s left the canonical chain", s.IntentID, s.TxHash)
	return nil
}

// creditKey is the DETERMINISTIC storage key for a credited deposit: a pure
// function of the on-chain event (chain:txHash:logIndex).
//
// THIS IS WHERE EXACTLY-ONCE LIVES. Both storage backends upsert on
// (id, kind, namespace) — db/sqlite.go and db/postgres.go — so every attempt to
// credit the same transfer lands on the SAME ROW, whether it comes from a
// re-scan of the reorg window, a retry after a crash, or two replicas ticking at
// the same instant. The balance is a sum over rows, so one row is one credit.
//
// That is deliberately a property of the KEY and not of coordination: there is
// no lock, no lease and no leader election to get wrong, and adding replicas
// cannot change the answer.
func creditKey(db *datastore.Datastore, dedup string) datastore.Key {
	sum := sha256.Sum256([]byte("crypto-deposit\x00" + dedup))
	root := db.NewKey("synckey", "", 1, nil)
	return db.NewKey("transaction", "cdep_"+hex.EncodeToString(sum[:16]), 0, root)
}

// unattributedID is the DETERMINISTIC storage id of an unattributed deposit: a
// pure function of the same on-chain event a credit would have keyed on.
//
// It is left READABLE rather than hashed, unlike creditKey above, because the
// two records are read by different readers. A ledger row is summed by code; an
// unattributed deposit is read by a human deciding whether to refund it, and
// "unattributed:xrpl:<hash>:0" tells them which payment it is without a lookup.
func unattributedID(dedup string) string { return "unattributed:" + dedup }

// Credit funds the spendable balance, writes the idempotent local row, and THEN
// advances the intent.
//
// The order is load-bearing, and it is the card webhook's order. Embedded in a
// host, the balance a customer spends is the host's ledger (creditledger), not
// commerce's own rows, so that credit comes FIRST: a failure returns, the cursor
// stays parked, and the next pass tries again. It is idempotent on the on-chain
// event, so a pass that already funded it replays the same key and moves nothing.
// It runs even when the local row already exists, and then with the row's own
// amount: a pass that recomputed the amount differently (a fee or a peg rate
// changed across a restart) must replay the credit it already made, or the
// ledger refuses the key and every later deposit on the asset waits behind it.
// Only transfers still inside the rescanned window are seen again, so this heals
// a row written moments before the ledger credit existed, not older ones.
//
// If the intent advanced before the ledger write and the write then failed, a
// later pass could read a succeeded intent and conclude the work was done. In
// this order the worst case is a pass that re-writes what it already wrote,
// which the deterministic keys make a no-op.
// creditLockStripes serializes concurrent in-process Credit attempts for the
// same (org, chain, txHash) across both the on-chain watcher and pool provider
// rails, closing the TOCTOU window in alreadyCreditedCrossRail and preventing
// duplicate written=true reports while preserving full cross-tenant parallelism.
var creditLockStripes [256]sync.Mutex

func lockCredit(c depositwatch.Credit) func() {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(c.Org))))
	_, _ = h.Write([]byte{0})
	if tx := normTxHash(c.TxHash); tx != "" {
		_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(c.Chain))))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(tx))
	} else {
		_, _ = h.Write([]byte(c.DedupKey))
	}
	idx := h.Sum32() % uint32(len(creditLockStripes))
	creditLockStripes[idx].Lock()
	return creditLockStripes[idx].Unlock
}

func (intentStore) Credit(ctx context.Context, c depositwatch.Credit) (bool, error) {
	if c.Org == "" || c.Subject == "" {
		return false, fmt.Errorf("depositledger: credit %s names no org/payer", c.DedupKey)
	}
	if c.AmountCents <= 0 {
		return false, fmt.Errorf("depositledger: credit %s is %d cents", c.DedupKey, c.AmountCents)
	}
	unlock := lockCredit(c)
	defer unlock()

	db := orgDB(c.Org)
	key := creditKey(db, c.DedupKey)
	existing := transaction.New(db)
	amount := c.AmountCents
	alreadySubID := ""
	var alreadyConsumed int64
	switch err := existing.Get(key); {
	case err == nil:
		amount = int64(existing.Amount)
		if existing.Metadata != nil {
			alreadySubID, _ = existing.Metadata["subscriptionId"].(string)
			switch v := existing.Metadata["planConsumedCents"].(type) {
			case float64:
				alreadyConsumed = int64(v)
			case int64:
				alreadyConsumed = v
			}
		}
	case errors.Is(err, datastore.ErrNoSuchEntity):
		if alreadyCreditedCrossRail(db, c) {
			if walletID, addr, rotate, aerr := advanceIntent(db, c); aerr == nil && rotate {
				Default().NotifySettled(ctx, walletID, c.Chain, c.Token, addr)
			}
			return false, nil
		}
	default:
		// Cannot tell a first credit from a repeat: refuse rather than risk
		// either double-crediting or losing the deposit.
		return false, fmt.Errorf("depositledger: check existing credit %s: %w", c.DedupKey, err)
	}

	var intent *cryptopaymentintent.CryptoPaymentIntent
	if c.IntentID != "" {
		in := cryptopaymentintent.New(db)
		if err := in.GetById(c.IntentID); err == nil {
			intent = in
		}
	}

	subID := alreadySubID
	consumed := alreadyConsumed
	testModeIntent := false
	maxTestCredit := int64(100)
	if intent != nil && intent.Metadata != nil {
		if tm, _ := intent.Metadata["testMode"].(bool); tm {
			testModeIntent = true
			switch v := intent.Metadata["maxCreditCents"].(type) {
			case float64:
				if int64(v) > 0 && int64(v) < maxTestCredit {
					maxTestCredit = int64(v)
				}
			case int64:
				if v > 0 && v < maxTestCredit {
					maxTestCredit = v
				}
			}
		}
		if !testModeIntent && subID == "" && planActivator != nil {
			if existingSub, _ := intent.Metadata["subscriptionId"].(string); existingSub != "" {
				subID = existingSub
				switch v := intent.Metadata["chargeCents"].(type) {
				case float64:
					consumed = int64(v)
				case int64:
					consumed = v
				}
			} else if pid, _ := intent.Metadata["planId"].(string); strings.TrimSpace(pid) != "" {
				openedSub, used, perr := planActivator(ctx, c.Org, c.Subject, intent, amount, c.TxHash)
				if perr != nil {
					return false, fmt.Errorf("depositledger: activate plan %s for %s: %w", pid, c.DedupKey, perr)
				}
				if openedSub != "" {
					subID, consumed = openedSub, used
					intent.Metadata["subscriptionId"] = openedSub
					_ = intent.Update()
				}
			}
		}
	}

	walletCredit := amount - consumed
	creditTag := depositTag
	creditTest := c.Test
	creditCash := true
	if testModeIntent {
		if walletCredit > maxTestCredit {
			walletCredit = maxTestCredit
		}
		creditTag = "qa-test-mode"
		creditTest = true
		creditCash = false
	}
	if walletCredit > 0 {
		if led := creditledger.Get(); led != nil {
			if _, _, err := led.Credit(ctx, creditledger.CreditInput{
				Org:            strings.ToLower(strings.TrimSpace(c.Org)),
				Subject:        c.Subject,
				Currency:       "usd",
				Reason:         fmt.Sprintf("crypto deposit %s %s on %s (%s)", c.Units, strings.ToUpper(c.Token), c.Chain, c.TxHash),
				Tag:            creditTag,
				IdempotencyKey: creditTag + ":" + c.DedupKey,
				AmountCents:    walletCredit,
				Test:           creditTest,
				Cash:           creditCash,
			}); err != nil {
				return false, fmt.Errorf("depositledger: fund %s: %w", c.DedupKey, err)
			}
		}
	}
	written := false
	switch err := existing.Get(key); {
	case err == nil:
		// Already credited by an earlier pass or another replica.
	case errors.Is(err, datastore.ErrNoSuchEntity):
		trans := transaction.New(db)
		if err := trans.SetKey(key); err != nil {
			return false, fmt.Errorf("depositledger: set credit key: %w", err)
		}
		trans.Type = transaction.Deposit
		trans.DestinationId = c.Subject
		trans.DestinationKind = transaction.IAMUserKind
		trans.Currency = currency.Type("usd")
		trans.Amount = currency.Cents(c.AmountCents)
		trans.Tags = depositTag
		trans.Test = c.Test
		trans.Notes = fmt.Sprintf("Crypto deposit: %s %s on %s (%s)", c.Units, strings.ToUpper(c.Token), c.Chain, c.TxHash)
		trans.Metadata = types.Map{
			"source": "crypto-deposit",
			"rail":   railOfCredit(c),
			"chain":  c.Chain,
			"token":  c.Token,
			"txHash": c.TxHash,
			// The event's position within its transaction, read per chain: a log
			// index on the EVM, a token-balance record on Solana. Named for the
			// concept and not for the EVM's spelling of it, because the ledger row
			// is the permanent record and a field called logIndex holding a Solana
			// account index is a lie a future reader cannot detect.
			"eventIndex":    c.EventIndex,
			"blockNumber":   c.Block,
			"confirmations": c.Confirmations,
			"units":         c.Units,
			"rate":          c.PegRate,
			"intentId":      c.IntentID,
		}
		if subID != "" {
			trans.Metadata["subscriptionId"] = subID
			trans.Metadata["planConsumedCents"] = consumed
		}
		// The value being mirrored was created by a customer's own on-chain
		// transfer into a custody address we minted — a settled, external fact,
		// exactly like a card settlement. The context is a background job and so
		// is ungated anyway; this is the explicit statement of authority the
		// ledger sink (mintauth.Enforce) checks.
		trans.SetContext(mintauth.WithAuthorized(trans.Context()))
		if err := trans.Create(); err != nil {
			return false, fmt.Errorf("depositledger: write credit %s: %w", c.DedupKey, err)
		}
		written = true
		log.Info("depositledger: credited %d cents to %s from %s", c.AmountCents, c.Subject, c.DedupKey)
	default:
		// Cannot tell a first credit from a repeat: refuse rather than risk
		// either double-crediting or losing the deposit.
		return false, fmt.Errorf("depositledger: check existing credit %s: %w", c.DedupKey, err)
	}

	// Emit an idempotent paid BillingInvoice receipt keyed by deposit ID so
	// GET /v1/billing/invoices and GET /v1/billing/invoices/:id/pdf immediately
	// serve an official downloadable receipt without duplicating on retries.
	if _, ierr := ensureDepositReceiptInvoice(db, c, intent, subID, amount, consumed); ierr != nil {
		log.Warn("depositledger: credit %s written, receipt invoice not persisted: %v", c.DedupKey, ierr)
	}

	// The money is safe from here. An intent that will not advance is a DISPLAY
	// defect, so it is logged and not returned: failing the pass would leave the
	// cursor parked and stop crediting everyone else behind one stale row.
	walletID, settledAddr, shouldRotate, err := advanceIntent(db, c)
	if err != nil {
		log.Warn("depositledger: credit %s written, intent %s not advanced: %v", c.DedupKey, c.IntentID, err)
	} else if shouldRotate {
		Default().NotifySettled(ctx, walletID, c.Chain, c.Token, settledAddr)
	}
	return written, nil
}

// RecordUnattributed durably records a deposit that named nobody, so it cannot
// be silently lost when the scan window moves past it.
//
// The record is keyed by the SAME deterministic function a credit uses, so the
// twentieth pass over the same reorg window rewrites one row rather than
// appending twenty, and two replicas racing write the same row. It writes no
// money and touches no balance: this is a note that says "this arrived and we
// do not know whose it is", nothing more.
//
// Unlike Sight, an error here IS returned. A failed sighting costs a display
// update the next pass redoes; a failed record here would let the cursor advance
// past the only evidence a customer's money exists.
func (intentStore) RecordUnattributed(_ context.Context, u depositwatch.Unattributed) error {
	db := systemDB()
	rec := unattributeddeposit.New(db)
	id := unattributedID(u.DedupKey)

	switch err := rec.Get(db.NewKey(rec.Kind(), id, 0, nil)); {
	case err == nil:
		return nil // already recorded; FirstSeenAt stays the FIRST sighting
	case errors.Is(err, datastore.ErrNoSuchEntity):
	default:
		// Cannot tell a first sighting from a repeat: refuse rather than risk
		// overwriting the record's own history or losing the deposit.
		return fmt.Errorf("depositledger: check unattributed deposit %s: %w", u.DedupKey, err)
	}

	rec = unattributeddeposit.New(db)
	rec.SetId(id)
	rec.Chain, rec.Token = u.Chain, u.Token
	rec.Address, rec.Tag = u.Address, u.Tag
	rec.Units, rec.TxHash = u.Units, u.TxHash
	rec.EventIndex, rec.BlockNumber = u.EventIndex, u.Block
	rec.FirstSeenAt = time.Now().UTC()
	if err := rec.Put(); err != nil {
		return fmt.Errorf("depositledger: record unattributed deposit %s: %w", u.DedupKey, err)
	}
	log.Warn("depositledger: UNATTRIBUTED deposit %s — %s %s units arrived at %s with tag %q, which names no intent; credited to nobody",
		u.DedupKey, u.Units, strings.ToUpper(u.Token), u.Address, u.Tag)
	return nil
}

// advanceIntent moves the intent to succeeded now that its deposit is credited.
// It never reports a problem as fatal to the money: the ledger row is already
// written, so a stale intent is a display defect, and the error is returned only
// so it is visible in logs and retried on the next pass.
func advanceIntent(db *datastore.Datastore, c depositwatch.Credit) (string, string, bool, error) {
	in := cryptopaymentintent.New(db)
	if err := in.GetById(c.IntentID); err != nil {
		return "", "", false, fmt.Errorf("depositledger: credit %s written, but intent %s could not be loaded: %w", c.DedupKey, c.IntentID, err)
	}
	switch in.Status {
	case cryptopaymentintent.Succeeded, cryptopaymentintent.Refunded:
		return "", "", false, nil // terminal; a repeat deposit is carried by its own ledger row
	case cryptopaymentintent.Confirming:
		if !strings.EqualFold(in.TxHash, c.TxHash) && !sameTxHash(in.TxHash, c.TxHash) {
			return "", "", false, nil // confirming a different deposit; leave that narrative alone
		}
	default:
		if err := in.MarkConfirming(c.TxHash, int64(c.Block)); err != nil {
			return "", "", false, err
		}
	}
	// Record the policy actually applied, so the intent cannot disagree with the
	// depth it was judged by (an intent minted before a policy change carries the
	// old number).
	in.RequiredConfirmations = cryptopaymentintent.RequiredConfirmationsForChain(in.Chain)
	in.Confirmations = c.Confirmations
	in.BlockNumber = int64(c.Block)
	in.CryptoAmount = c.Units
	in.SettlementCurrency = "usd"
	if err := in.MarkSucceeded(c.AmountCents, c.PegRate); err != nil {
		return "", "", false, err
	}
	if err := in.Update(); err != nil {
		return "", "", false, err
	}
	rotate := processor.PoolOwnerOfWallet(in.WalletID) != nil || c.Provider != ""
	return in.WalletID, in.DepositAddress, rotate, nil
}

func railOfCredit(c depositwatch.Credit) string {
	if c.Provider != "" {
		return "provider"
	}
	return "chain"
}

func normTxHash(h string) string {
	s := strings.TrimSpace(h)
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		return strings.ToLower(s[2:])
	}
	return strings.ToLower(s)
}

func sameTxHash(a, b string) bool {
	na, nb := normTxHash(a), normTxHash(b)
	return na != "" && na == nb
}

func metaString(m types.Map, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return v
}

// alreadyCreditedCrossRail prevents double-crediting when BOTH the direct on-chain RPC
// watcher and a DepositPoolProcessor's status API observe the exact same customer deposit
// transaction. Same-rail distinct EventIndex logs in a single transaction stay independent.
func alreadyCreditedCrossRail(db *datastore.Datastore, c depositwatch.Credit) bool {
	if strings.TrimSpace(c.TxHash) == "" {
		return false
	}
	fromProvider := c.Provider != ""
	rows := make([]*transaction.Transaction, 0)
	if _, err := transaction.Query(db).
		Filter("DestinationId=", c.Subject).
		Filter("Tags=", depositTag).
		GetAll(&rows); err != nil {
		return false
	}
	for _, r := range rows {
		if r == nil || r.Metadata == nil {
			continue
		}
		if !strings.EqualFold(metaString(r.Metadata, "chain"), c.Chain) {
			continue
		}
		if !sameTxHash(metaString(r.Metadata, "txHash"), c.TxHash) {
			continue
		}
		rowRail := metaString(r.Metadata, "rail")
		rowFromProvider := rowRail != "" && rowRail != "chain"
		if rowFromProvider != fromProvider {
			log.Info("depositledger: skipping cross-rail duplicate credit %s — tx %s on %s already credited", c.DedupKey, c.TxHash, c.Chain)
			return true
		}
	}
	return false
}
