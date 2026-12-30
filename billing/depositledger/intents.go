package depositledger

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"hanzo.ai/commerce/billing/depositwatch"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/cryptopaymentintent"
	"hanzo.ai/commerce/models/organization"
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
