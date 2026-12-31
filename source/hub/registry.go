// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package hub

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/mixin"
	"hanzo.ai/commerce/models/stocklocation"
	"hanzo.ai/commerce/models/store"
	"hanzo.ai/commerce/models/types/currency"
)

// RegisterInput describes the parameters to create or update a connected StoreSource.
type RegisterInput struct {
	// App is the Shopify app the request came through; "" for staff.
	App                string
	OrgId              string
	SourceId           string
	Provider           string
	Shop               string
	Domain             string
	Name               string
	Brand              string
	StockLocationId    string
	ExternalLocationId string
	PriceListId        string
	Currency           string
	Locale             string
	Timezone           string
	SyncMode           string
	Status             string
	PixelKey           string
	EndpointURL        string
	Credentials        *SourceCredentials
	// Writes replaces what may be written to the store; nil keeps it.
	Writes *[]string
	// Proven is set by a caller that authenticated the shop itself (Shopify's
	// session token). Without it a Shopify store is bound only when its own
	// access token is accepted by that shop.
	Proven bool
}

// ErrTokenNotReadOnly refuses an access token that can do more than read, on a
// source connected ingest-only.
var ErrTokenNotReadOnly = errors.New("source: access token is not read-only")

// ErrTokenUnverified refuses an access token whose granted scopes could not be
// read, on a source connected ingest-only.
var ErrTokenUnverified = errors.New("source: could not verify the access token is read-only")

// ReadOnlyGuard verifies that token can only read src's store, returning an
// error wrapping ErrTokenNotReadOnly or ErrTokenUnverified otherwise. A
// provider installs its own (SetReadOnlyGuard): only it can ask its platform
// what a token was granted.
type ReadOnlyGuard func(ctx context.Context, src *StoreSource, token string) error

var (
	readOnlyGuardsMu sync.RWMutex
	readOnlyGuards   = map[string]ReadOnlyGuard{}
)

// SetReadOnlyGuard installs provider's ReadOnlyGuard for the whole process
// (not per Bundle); nil removes it.
func SetReadOnlyGuard(provider string, g ReadOnlyGuard) {
	readOnlyGuardsMu.Lock()
	defer readOnlyGuardsMu.Unlock()
	if g == nil {
		delete(readOnlyGuards, provider)
		return
	}
	readOnlyGuards[provider] = g
}

// checkReadOnly asks src's provider whether token is read-only, for an
// ingest-only source. RegisterSource calls it whichever route registered the
// source, so a token that can write never sits on a source that says it is
// only read. A provider with no guard cannot prove a token read-only.
func checkReadOnly(ctx context.Context, src *StoreSource, token string) error {
	if src.SyncMode != SyncIngestOnly || token == "" {
		return nil
	}
	readOnlyGuardsMu.RLock()
	g := readOnlyGuards[src.Provider]
	readOnlyGuardsMu.RUnlock()
	if g == nil {
		return fmt.Errorf("%w: no read-only check is installed for %s", ErrTokenUnverified, src.Provider)
	}
	return g(ctx, src, token)
}

var (
	ErrBadShop   = errors.New("source: a Shopify shop is <name>.myshopify.com")
	ErrFixedShop = errors.New("source: a store stays bound to its shop; connect another store instead")
	ErrUnproven  = errors.New("source: connecting a shop needs an access token that shop accepts")
	ErrNoAddress = errors.New("source: a Shopify store's address follows from its shop and cannot be set")
	ErrOtherApp  = errors.New("source: this shop is connected through another app")
)

var shopifyShopRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*\.myshopify\.com$`)

// IsShopifyShop reports whether shop is a shop's permanent domain, the only
// name a Shopify address is ever built from.
func IsShopifyShop(shop string) bool { return shopifyShopRe.MatchString(shop) }

// ShopProfile is what a shop says about itself.
type ShopProfile struct {
	Name     string
	Currency string
}

// ShopVerifier proves that token is accepted by shop, and reads its profile.
type ShopVerifier func(ctx context.Context, shop, token string) (ShopProfile, error)

var shopVerifiers = map[string]ShopVerifier{}

// SetShopVerifier installs provider's ShopVerifier for the whole process.
func SetShopVerifier(provider string, v ShopVerifier) {
	readOnlyGuardsMu.Lock()
	defer readOnlyGuardsMu.Unlock()
	shopVerifiers[provider] = v
}

// prove reads shop's profile with its token. A Shopify shop nobody has shown
// they run is not bound: without authenticated, there must be a token the shop
// accepts. A token it refuses is refused either way.
func prove(ctx context.Context, shop string, creds *SourceCredentials, authenticated bool) (ShopProfile, error) {
	readOnlyGuardsMu.RLock()
	v := shopVerifiers[ProviderShopify]
	readOnlyGuardsMu.RUnlock()
	if v == nil || creds == nil || creds.AccessToken == "" {
		if authenticated {
			return ShopProfile{}, nil
		}
		return ShopProfile{}, ErrUnproven
	}
	p, err := v(ctx, shop, creds.AccessToken)
	if err != nil {
		return p, fmt.Errorf("%w: %v", ErrUnproven, err)
	}
	return p, nil
}

// ensureStore gives an org that connects a shop the store its storefront
// reads: with none, one named and priced as the shop says, so a live shop is
// one step to connect and nobody types a currency. A store the org already has
// is left as it is, but for a currency it never had.
func ensureStore(db *datastore.Datastore, p ShopProfile) error {
	cur := currency.Type(strings.ToLower(p.Currency))
	if cur == "" {
		return nil
	}
	rows := []*store.Store{}
	if _, err := store.Query(db).GetAll(&rows); err != nil {
		return err
	}
	if len(rows) == 0 {
		s, err := store.EnsureDefault(db, cur)
		if err != nil || p.Name == "" {
			return err
		}
		s.Name = p.Name
		return s.Update()
	}
	for _, r := range rows {
		if r.Currency != "" {
			return nil
		}
	}
	s := store.New(db)
	if err := s.GetById(rows[0].Id_); err != nil {
		return err
	}
	s.Currency = cur
	return s.Update()
}

// RegisterSource creates or updates a StoreSource in (OrgId, SourceId), enforcing
// that an external (Provider, Shop) cannot be bound to two different orgs while
// allowing one org to connect arbitrarily many Shopify, WooCommerce, and Hanzo stores.
func RegisterSource(ctx context.Context, in RegisterInput) (*StoreSource, error) {
	in.OrgId = strings.TrimSpace(in.OrgId)
	in.Provider = strings.ToLower(strings.TrimSpace(in.Provider))
	in.Shop = strings.TrimSpace(in.Shop)
	if in.Provider == ProviderShopify {
		in.Shop = strings.ToLower(in.Shop)
	}
	if in.OrgId == "" {
		return nil, ErrBadOrg
	}
	if in.Provider == "" || in.Shop == "" {
		return nil, errors.New("source: provider and shop are required")
	}
	if in.Provider == ProviderShopify {
		if !IsShopifyShop(in.Shop) {
			return nil, ErrBadShop
		}
		if in.EndpointURL != "" {
			return nil, ErrNoAddress
		}
	}
	if in.SyncMode != "" && !ValidSyncMode(in.SyncMode) {
		return nil, ErrBadSyncMode
	}
	if in.SourceId == "" {
		in.SourceId = MakeSourceID(in.Provider, in.Shop)
	}
	if in.Writes != nil {
		for _, w := range *in.Writes {
			if !slices.Contains(WriteKinds, w) {
				return nil, fmt.Errorf("%w: %q", ErrBadWrite, w)
			}
		}
	}

	orgDB, err := OrgDB(ctx, in.OrgId)
	if err != nil {
		return nil, err
	}
	sysDB := SystemDB(ctx)

	// One (provider, shop) is bound to one store at a time.
	lkID := LookupID(in.Provider, in.Shop)
	lk := NewStoreSourceLookup(sysDB)
	lkErr := lk.Get(sysDB.NewKey(lk.Kind(), lkID, 0, nil))
	if lkErr != nil && !errors.Is(lkErr, datastore.ErrNoSuchEntity) {
		return nil, lkErr
	}
	if lkErr == nil && lk.Status == StatusActive && lk.OrgId != "" && (lk.OrgId != in.OrgId || lk.SourceId != in.SourceId) {
		return nil, ErrSourceConflict
	}

	// Another organization taking the shop on: the last one's pixel key must be
	// ended first. While it is still accepted the shop stays where it is.
	if lkErr == nil && lk.OrgId != "" && lk.OrgId != in.OrgId {
		due, err := EndPixelKey(ctx, lk.OrgId, in.Shop, false)
		if err != nil {
			return nil, err
		}
		if due {
			return nil, ErrKeyStillLive
		}
		if err := recordHolder(ctx, in.Shop, lk.OrgId, lk.SourceId); err != nil {
			return nil, err
		}
	}

	srcID := StoreSourceStorageID(in.SourceId)
	src := NewStoreSource(orgDB)
	getErr := src.Get(orgDB.NewKey(src.Kind(), srcID, 0, nil))
	if getErr != nil && !errors.Is(getErr, datastore.ErrNoSuchEntity) {
		return nil, getErr
	}
	if getErr == nil && src.Shop != "" && src.Shop != in.Shop {
		return nil, ErrFixedShop
	}
	// Proof belongs to this store and this shop while it stays connected.
	bound := getErr == nil && src.Status == StatusActive && lkErr == nil && lk.Status == StatusActive && lk.OrgId == in.OrgId && lk.SourceId == in.SourceId
	if in.Provider == ProviderShopify && (!bound || (in.Credentials != nil && in.Credentials.AccessToken != "")) {
		profile, err := prove(ctx, in.Shop, in.Credentials, bound || in.Proven)
		if err != nil {
			return nil, err
		}
		if profile.Currency != "" {
			in.Currency = profile.Currency
		}
		if err := ensureStore(orgDB, profile); err != nil {
			return nil, err
		}
	}
	// The direction is stated, or kept from a source that is still connected;
	// never assumed. A disconnected or uninstalled store that comes back says
	// again which way it syncs, so a reinstall cannot resume writing to it.
	mode := in.SyncMode
	if mode == "" && getErr == nil && src.Status == StatusActive {
		mode = src.SyncMode
	}
	if !ValidSyncMode(mode) {
		return nil, fmt.Errorf("%w: syncMode is required (%s, %s or %s)", ErrBadSyncMode, SyncIngestOnly, SyncPublishOnly, SyncBidirectional)
	}

	src.SetId(srcID)
	src.SourceId = in.SourceId
	src.OrgId = in.OrgId
	src.Provider = in.Provider
	src.Shop = in.Shop
	if !bound {
		src.ConnectedAt = time.Now().UTC()
	}
	// A connected shop belongs to one app; one no longer connected, to none.
	if !bound {
		src.App = ""
	}
	if in.App != "" {
		if src.App != "" && src.App != in.App {
			return nil, ErrOtherApp
		}
		src.App = in.App
	}
	if in.Domain != "" {
		src.Domain = in.Domain
	} else if src.Domain == "" {
		src.Domain = in.Shop
	}
	if in.Name != "" {
		src.Name = in.Name
	} else if src.Name == "" {
		src.Name = in.Shop
	}
	if in.Brand != "" {
		src.Brand = in.Brand
	}
	if in.ExternalLocationId != "" {
		src.ExternalLocationId = in.ExternalLocationId
	}
	if in.PriceListId != "" {
		src.PriceListId = in.PriceListId
	}
	if in.Currency != "" {
		src.Currency = strings.ToUpper(strings.TrimSpace(in.Currency))
	} else if src.Currency == "" {
		src.Currency = "USD"
	}
	if in.Locale != "" {
		src.Locale = in.Locale
	}
	if in.Timezone != "" {
		src.Timezone = in.Timezone
	}
	wasReadOnly := getErr == nil && src.Status == StatusActive && src.SyncMode == SyncIngestOnly
	wasEndpoint := src.EndpointURL
	// A store that was not connected comes back with every write off.
	if getErr != nil || src.Status != StatusActive || mode == SyncIngestOnly {
		src.Writes = nil
	}
	if in.Writes != nil && mode != SyncIngestOnly {
		src.Writes = slices.Clone(*in.Writes)
	}
	src.SyncMode = mode
	if in.Provider == ProviderShopify && (mode == SyncIngestOnly || mode == SyncBidirectional) {
		src.Sold = true
	}
	if in.Status != "" {
		src.Status = in.Status
	} else if src.Status == "" || src.Status == StatusDisconnected || src.Status == StatusUninstalled {
		src.Status = StatusActive
	}
	if in.PixelKey != "" {
		src.PixelKey = in.PixelKey
	}
	if in.Provider == ProviderShopify {
		src.EndpointURL = ""
	} else if in.EndpointURL != "" {
		src.EndpointURL = in.EndpointURL
	}

	// A new token on an ingest-only source must be read-only, at the endpoint
	// the source will use, or the register is refused. A held token is never
	// a reason to refuse: when a source becomes ingest-only, or its endpoint
	// moves, a held token that is not proved read-only is dropped and the
	// change still applies, so moving toward less access always succeeds.
	if in.Credentials != nil && in.Credentials.AccessToken != "" {
		if err := checkReadOnly(ctx, src, in.Credentials.AccessToken); err != nil {
			return nil, err
		}
	} else if src.SyncMode == SyncIngestOnly && src.SealedCredential != "" && (!wasReadOnly || wasEndpoint != src.EndpointURL) {
		held, err := OpenCredentials(ctx, src.OrgId, src.SourceId, src.SealedCredential)
		if err != nil {
			log.Warn("source %s/%s: dropped its unreadable credentials on becoming ingest-only: %v", src.OrgId, src.SourceId, err)
			src.SealedCredential = "" // unreadable: nothing in it can be used
		} else if held.AccessToken != "" {
			if gerr := checkReadOnly(ctx, src, held.AccessToken); gerr != nil {
				log.Warn("source %s/%s: dropped its access token on becoming ingest-only: %v", src.OrgId, src.SourceId, gerr)
				held.AccessToken = ""
				sealed, err := SealCredentials(ctx, src.OrgId, src.SourceId, held)
				if err != nil {
					return nil, err
				}
				src.SealedCredential = sealed
			}
		}
	}

	// Ensure every connected store is bound to a canonical StockLocation in the org.
	if in.StockLocationId != "" {
		src.StockLocationId = in.StockLocationId
	} else if src.StockLocationId == "" {
		loc := stocklocation.New(orgDB)
		loc.Name = src.Name
		if err := loc.Create(); err == nil {
			src.StockLocationId = loc.Id()
		}
	}

	if in.Credentials != nil {
		existing, _ := OpenCredentials(ctx, src.OrgId, src.SourceId, src.SealedCredential)
		if in.Credentials.AccessToken != "" {
			existing.AccessToken = in.Credentials.AccessToken
			existing.RefreshToken = in.Credentials.RefreshToken
			existing.ExpiresAt = in.Credentials.ExpiresAt
		}
		if in.Credentials.HMACSecret != "" {
			existing.HMACSecret = in.Credentials.HMACSecret
		}
		if in.Credentials.ConsumerKey != "" {
			existing.ConsumerKey = in.Credentials.ConsumerKey
		}
		if in.Credentials.ConsumerSecret != "" {
			existing.ConsumerSecret = in.Credentials.ConsumerSecret
		}
		if in.Credentials.WebhookSecret != "" {
			existing.WebhookSecret = in.Credentials.WebhookSecret
		}
		sealed, err := SealCredentials(ctx, src.OrgId, src.SourceId, existing)
		if err != nil {
			return nil, err
		}
		src.SealedCredential = sealed
	}

	if err := src.Put(); err != nil {
		return nil, err
	}

	lk.SetId(lkID)
	lk.Provider = in.Provider
	lk.Shop = in.Shop
	lk.OrgId = in.OrgId
	lk.SourceId = in.SourceId
	lk.Status = src.Status
	if err := lk.Put(); err != nil {
		return nil, err
	}
	if in.Provider == ProviderShopify {
		if err := recordHolder(ctx, in.Shop, in.OrgId, in.SourceId); err != nil {
			return nil, err
		}
	}

	return src, nil
}

// ErrSourceChanged is a store that was disconnected, uninstalled or given
// another credential while this one was being made.
var ErrSourceChanged = errors.New("source: the store's connection changed meanwhile")

// StoreToken seals creds on src, for a provider that renews its own token. Only
// the credential changes, and only on a store still connected with the one src
// was read with: a renewal under way never undoes an uninstall or a disconnect.
func StoreToken(ctx context.Context, src *StoreSource, creds SourceCredentials) error {
	sealed, err := SealCredentials(ctx, src.OrgId, src.SourceId, creds)
	if err != nil {
		return err
	}
	for range mixin.Rounds() {
		now, err := GetSource(ctx, src.OrgId, src.SourceId)
		if err != nil {
			return err
		}
		if now.Status != StatusActive || now.SealedCredential != src.SealedCredential {
			return ErrSourceChanged
		}
		now.SealedCredential = sealed
		ok, err := now.Swap()
		if err != nil {
			return err
		}
		if ok {
			src.SealedCredential = sealed
			return nil
		}
	}
	return errors.New("source: store changed too often to renew its token")
}

// GetSource loads a StoreSource by (orgId, sourceId).
func GetSource(ctx context.Context, orgId, sourceId string) (*StoreSource, error) {
	orgDB, err := OrgDB(ctx, orgId)
	if err != nil {
		return nil, err
	}
	src := NewStoreSource(orgDB)
	id := StoreSourceStorageID(sourceId)
	if err := src.Get(orgDB.NewKey(src.Kind(), id, 0, nil)); err != nil {
		if errors.Is(err, datastore.ErrNoSuchEntity) {
			return nil, ErrSourceNotFound
		}
		return nil, err
	}
	src.Init(orgDB)
	src.UseStringKey = true
	src.SetId(id)
	return src, nil
}

// LookupByShop resolves (provider, shop) via the system lookup index and loads the org's StoreSource.
func LookupByShop(ctx context.Context, provider, shop string) (*StoreSource, error) {
	sysDB := SystemDB(ctx)
	lk := NewStoreSourceLookup(sysDB)
	id := LookupID(provider, shop)
	if err := lk.Get(sysDB.NewKey(lk.Kind(), id, 0, nil)); err != nil {
		if errors.Is(err, datastore.ErrNoSuchEntity) {
			return nil, ErrSourceNotFound
		}
		return nil, err
	}
	if lk.OrgId == "" || lk.SourceId == "" {
		return nil, ErrSourceNotFound
	}
	src, err := GetSource(ctx, lk.OrgId, lk.SourceId)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(src.Shop, shop) {
		return nil, ErrSourceNotFound
	}
	return src, nil
}

// Update changes a source as it is now stored, never as a caller last read it.
func Update(ctx context.Context, orgId, sourceId string, change func(*StoreSource)) error {
	for range mixin.Rounds() {
		s, err := GetSource(ctx, orgId, sourceId)
		if err != nil {
			return err
		}
		change(s)
		if ok, err := s.Swap(); err != nil || ok {
			return err
		}
	}
	return errors.New("source: store changed too often to update")
}

// ReleaseCheckout is staff choosing that shoppers no longer pay on Shopify.
// The store must be disconnected first.
func ReleaseCheckout(ctx context.Context, orgId, sourceId string) error {
	src, err := GetSource(ctx, orgId, sourceId)
	if err != nil {
		return err
	}
	if src.Status == StatusActive {
		return errors.New("source: disconnect the store before choosing another checkout")
	}
	return Update(ctx, orgId, sourceId, func(s *StoreSource) { s.Sold = false })
}

// ListSources returns all StoreSources in orgId sorted by SourceId.
func ListSources(ctx context.Context, orgId string) ([]*StoreSource, error) {
	orgDB, err := OrgDB(ctx, orgId)
	if err != nil {
		return nil, err
	}
	rows := make([]*StoreSource, 0)
	if _, err := orgDB.Query("store-source").GetAll(&rows); err != nil {
		return nil, err
	}
	out := make([]*StoreSource, 0, len(rows))
	for _, r := range rows {
		if r == nil || r.OrgId != orgId {
			continue
		}
		r.Init(orgDB)
		r.UseStringKey = true
		r.SetId(StoreSourceStorageID(r.SourceId))
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SourceId < out[j].SourceId })
	return out, nil
}

// Uninstaller takes out of a store what Hanzo put in it, while its credential
// is still held. uninstalled means the store has already removed the app.
type Uninstaller func(ctx context.Context, src *StoreSource, uninstalled bool) error

var uninstallers = map[string]Uninstaller{}

// SetUninstaller installs provider's Uninstaller for the whole process.
func SetUninstaller(provider string, u Uninstaller) {
	readOnlyGuardsMu.Lock()
	defer readOnlyGuardsMu.Unlock()
	uninstallers[provider] = u
}

// ErrStillInstalled refuses to drop a store's credential while something of
// ours could not be taken out of it; disconnecting again retries.
var ErrStillInstalled = errors.New("source: something Hanzo installed could not be removed; the store stays connected")

// ErrKeyStillLive is a shop that cannot pass to another organization yet.
var ErrKeyStillLive = errors.New("source: the pixel key of the organization that held this shop is still accepted; try again shortly")

// ErrReconnect is a store that no longer accepts Hanzo's token.
var ErrReconnect = errors.New("source: the store no longer accepts our token; open the app in the store to reconnect, then try again")

// DisconnectSource marks a StoreSource disconnected/uninstalled, drops its sealed credentials,
// and releases its global shop lookup so the shop can reconnect later.
func DisconnectSource(ctx context.Context, orgId, sourceId, status string) error {
	src, err := GetSource(ctx, orgId, sourceId)
	if err != nil {
		return err
	}
	if status == "" {
		status = StatusDisconnected
	}
	readOnlyGuardsMu.RLock()
	remove := uninstallers[src.Provider]
	readOnlyGuardsMu.RUnlock()
	if remove != nil {
		if err := remove(ctx, src, status == StatusUninstalled); err != nil {
			log.Warn("source %s/%s: %v", orgId, sourceId, err, ctx)
			if errors.Is(err, ErrReconnect) {
				return fmt.Errorf("%w: %w", ErrStillInstalled, ErrReconnect)
			}
			return ErrStillInstalled
		}
		src.PixelKey, src.PixelExternalId, src.WebhookURL = "", "", ""
	}
	src.Status = status
	if status == StatusUninstalled {
		src.UninstalledAt = time.Now().UTC()
	}
	src.SealedCredential = ""
	src.Writes = nil
	src.LastSyncedAt = time.Now().UTC()
	if err := src.Put(); err != nil {
		return err
	}
	sysDB := SystemDB(ctx)
	lk := NewStoreSourceLookup(sysDB)
	id := LookupID(src.Provider, src.Shop)
	if err := lk.Get(sysDB.NewKey(lk.Kind(), id, 0, nil)); err == nil && lk.OrgId == orgId {
		lk.SetId(id)
		lk.Status = status
		_ = lk.Put()
	}
	return nil
}

// NewJobID generates a random outbound job identifier.
func NewJobID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "job_" + hex.EncodeToString(b[:])
}

// ListPendingJobs returns pending OutboundJobs for (orgId, sourceId) in creation order.
func ListPendingJobs(ctx context.Context, orgId, sourceId string, limit int) ([]*OutboundJob, error) {
	orgDB, err := OrgDB(ctx, orgId)
	if err != nil {
		return nil, err
	}
	all := make([]*OutboundJob, 0)
	q := orgDB.Query("source-outbound-job").Filter("SourceId=", sourceId).Filter("Status=", JobPending)
	if _, err := q.GetAll(&all); err != nil {
		return nil, err
	}
	sort.Slice(all, func(i, j int) bool { return all[i].CreatedAt.Before(all[j].CreatedAt) })
	if limit > 0 && len(all) > limit {
		all = all[:limit]
	}
	for _, j := range all {
		j.Init(orgDB)
		j.UseStringKey = true
		j.SetId(j.JobId)
	}
	return all, nil
}
