package kraken

import (
	"context"
	"strings"
	"time"

	"github.com/hanzoai/commerce/log"
	"github.com/hanzoai/commerce/payment/processor"
)

const (
	walletIDPrefix       = "kraken:"
	defaultPendingLease  = 30 * time.Minute
	defaultIdleEvictTime = 15 * time.Minute
	discoverCacheTTL     = 10 * time.Minute
)

// defaultWatchedPairs lists the candidate (chain, token) pairs supported by Kraken
// across both USD stablecoins (0 bps spread, 1:1) and major non-stablecoin crypto
// assets (+100 bps conversion spread, spot-quoted, auto-liquidated to USD).
// DiscoverWatchedPairs dynamically filters this set against Kraken's live
// /0/private/DepositMethods so only assets/chains actually enabled on the
// configured Kraken account are exposed.
var defaultWatchedPairs = []processor.CryptoAssetPair{
	// USD Stablecoins (0 bps)
	{Chain: "base", Token: "usdc"},
	{Chain: "ethereum", Token: "usdc"},
	{Chain: "arbitrum", Token: "usdc"},
	{Chain: "optimism", Token: "usdc"},
	{Chain: "polygon", Token: "usdc"},
	{Chain: "avalanche", Token: "usdc"},
	{Chain: "solana", Token: "usdc"},
	{Chain: "stellar", Token: "usdc"},
	{Chain: "sui", Token: "usdc"},
	{Chain: "hedera", Token: "usdc"},

	{Chain: "ethereum", Token: "usdt"},
	{Chain: "arbitrum", Token: "usdt"},
	{Chain: "optimism", Token: "usdt"},
	{Chain: "polygon", Token: "usdt"},
	{Chain: "avalanche", Token: "usdt"},
	{Chain: "solana", Token: "usdt"},
	{Chain: "ton", Token: "usdt"},
	{Chain: "tron", Token: "usdt"},
	{Chain: "stellar", Token: "usdt"},

	{Chain: "ethereum", Token: "dai"},
	{Chain: "polygon", Token: "dai"},
	{Chain: "arbitrum", Token: "dai"},

	{Chain: "ethereum", Token: "pyusd"},
	{Chain: "solana", Token: "pyusd"},
	{Chain: "stellar", Token: "pyusd"},

	{Chain: "ethereum", Token: "rlusd"},

	// Non-Stablecoins (+100 bps default conversion spread, auto-liquidated to USD)
	{Chain: "bitcoin", Token: "btc"},
	{Chain: "ethereum", Token: "eth"},
	{Chain: "base", Token: "eth"},
	{Chain: "arbitrum", Token: "eth"},
	{Chain: "optimism", Token: "eth"},
	{Chain: "polygon", Token: "eth"},
	{Chain: "solana", Token: "sol"},
	{Chain: "xrpl", Token: "xrp"},
	{Chain: "ton", Token: "ton"},
	{Chain: "avalanche", Token: "avax"},
	{Chain: "polygon", Token: "pol"},
	{Chain: "ethereum", Token: "pol"},
	{Chain: "litecoin", Token: "ltc"},
	{Chain: "dogecoin", Token: "doge"},
	{Chain: "cardano", Token: "ada"},
	{Chain: "sui", Token: "sui"},
	{Chain: "ethereum", Token: "link"},
	{Chain: "ethereum", Token: "aave"},
	{Chain: "ethereum", Token: "uni"},
	{Chain: "polkadot", Token: "dot"},
	{Chain: "cosmos", Token: "atom"},
	{Chain: "stellar", Token: "xlm"},
	{Chain: "bitcoincash", Token: "bch"},
	{Chain: "tron", Token: "trx"},
	{Chain: "hedera", Token: "hbar"},
	{Chain: "bsc", Token: "bnb"},
}

// RequiredSecretRefs implements processor.ManagedAccountProcessor.
func (p *Processor) RequiredSecretRefs(secretRef string) []string {
	folder := strings.TrimRight(strings.TrimSpace(secretRef), "/")
	return []string{
		folder + "/KRAKEN_API_KEY",
		folder + "/KRAKEN_API_SECRET",
	}
}

// ConfigureAccount implements processor.ManagedAccountProcessor.
func (p *Processor) ConfigureAccount(ctx context.Context, endpoint, secretRef string, readSecret processor.SecretReader) bool {
	if readSecret == nil || strings.TrimSpace(secretRef) == "" {
		p.ClearAccount()
		return false
	}
	folder := strings.TrimRight(strings.TrimSpace(secretRef), "/")
	apiKey := readSecret(ctx, folder+"/KRAKEN_API_KEY")
	apiSecret := readSecret(ctx, folder+"/KRAKEN_API_SECRET")
	otp := readSecret(ctx, folder+"/KRAKEN_OTP")
	if apiKey == "" || apiSecret == "" {
		p.ClearAccount()
		return false
	}
	ep := strings.TrimSpace(endpoint)
	if ep == "" {
		ep = defaultBaseURL
	}
	p.Configure(Config{
		APIKey:    apiKey,
		APISecret: apiSecret,
		APIURL:    ep,
		OTP:       otp,
	})
	return p.IsAvailable(ctx)
}

// ClearAccount implements processor.ManagedAccountProcessor.
func (p *Processor) ClearAccount() {
	p.Configure(Config{APIURL: defaultBaseURL})
}

// SeedSecretEnvNames implements processor.ManagedAccountProcessor.
func (p *Processor) SeedSecretEnvNames() []string {
	return []string{"KRAKEN_API_KEY"}
}

// SeedAccountFromEnv implements processor.ManagedAccountProcessor.
func (p *Processor) SeedAccountFromEnv(env map[string]string, resolveFolder func(secretEnvName string) string) (processor.SeededAccount, bool, bool) {
	hasCreds := env["KRAKEN_API_KEY"] != "" && env["KRAKEN_API_SECRET"] != ""
	settings := make(map[string]string)
	for k, v := range env {
		if rest, ok := strings.CutPrefix(k, "KRAKEN_DEPOSIT_METHOD_"); ok {
			parts := strings.Split(strings.ToLower(rest), "_")
			settings["depositMethod."+strings.Join(parts, ".")] = v
		}
	}
	if v := strings.TrimSpace(env["KRAKEN_AUTO_SELL_USD"]); v != "" {
		settings["autoSellUSD"] = v
	}
	if v := strings.TrimSpace(env["KRAKEN_NONSTABLE_SPREAD_BPS"]); v != "" {
		settings["nonStableSpreadBps"] = v
	}
	if !hasCreds && len(settings) == 0 {
		return processor.SeededAccount{}, false, false
	}
	acct := processor.SeededAccount{
		ID:       "exchange",
		Endpoint: env["KRAKEN_API_URL"],
		On:       true,
		Settings: settings,
	}
	if hasCreds && resolveFolder != nil {
		acct.SecretRef = resolveFolder("KRAKEN_API_KEY")
	}
	return acct, hasCreds, true
}

// OwnsWallet implements processor.DepositPoolProcessor.
func (p *Processor) OwnsWallet(walletID string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(walletID)), walletIDPrefix)
}

// PoolLeaseTerms implements processor.DepositPoolProcessor.
func (p *Processor) PoolLeaseTerms() (time.Duration, time.Duration) {
	return defaultPendingLease, defaultIdleEvictTime
}

// WatchedPairs implements processor.DepositPoolProcessor.
// Returns the live-discovered pairs when DiscoverWatchedPairs has run, or the
// full candidate catalog otherwise.
func (p *Processor) WatchedPairs() ([]processor.CryptoAssetPair, string) {
	p.discoveredMu.RLock()
	cached := p.discoveredPairs
	p.discoveredMu.RUnlock()

	src := defaultWatchedPairs
	if len(cached) > 0 {
		src = cached
	}
	out := make([]processor.CryptoAssetPair, len(src))
	copy(out, src)
	ep := p.baseURL
	if ep == "" {
		ep = defaultBaseURL
	}
	return out, ep
}

// DiscoverWatchedPairs implements processor.DynamicWatchedPairsProcessor.
// It queries Kraken's /0/private/DepositMethods once per unique candidate asset
// (using methodCache and gentle rate-limit pacing on the live API) and keeps
// only (chain, token) pairs that return a valid matching deposit method on this
// Kraken account.
func (p *Processor) DiscoverWatchedPairs(ctx context.Context) ([]processor.CryptoAssetPair, string) {
	ep := p.baseURL
	if ep == "" {
		ep = defaultBaseURL
	}
	if !p.IsAvailable(ctx) {
		return p.WatchedPairs()
	}

	p.discoveredMu.RLock()
	if len(p.discoveredPairs) > 0 && time.Since(p.discoveredAt) < discoverCacheTTL {
		out := make([]processor.CryptoAssetPair, len(p.discoveredPairs))
		copy(out, p.discoveredPairs)
		p.discoveredMu.RUnlock()
		return out, ep
	}
	p.discoveredMu.RUnlock()

	// Group candidate pairs by Kraken asset so we call DepositMethods at most once per asset.
	assetOrder := make([]string, 0, 25)
	assetSeen := make(map[string]bool, 25)
	for _, pair := range defaultWatchedPairs {
		a := krakenAsset(pair.Token, pair.Chain)
		if !assetSeen[a] {
			assetSeen[a] = true
			assetOrder = append(assetOrder, a)
		}
	}

	methodsByAsset := make(map[string][]DepositMethod, len(assetOrder))
	transientFail := make(map[string]bool)
	liveAPI := p.baseURL == defaultBaseURL

	for i, asset := range assetOrder {
		if ctx.Err() != nil {
			transientFail[asset] = true
			continue
		}
		// Check cache first so cached hits don't sleep.
		p.methodMu.RLock()
		cached, isCached := p.methodCache[asset]
		p.methodMu.RUnlock()
		if isCached && len(cached) > 0 {
			methodsByAsset[asset] = cached
			continue
		}
		if liveAPI && i > 0 {
			select {
			case <-ctx.Done():
				transientFail[asset] = true
				continue
			case <-time.After(120 * time.Millisecond):
			}
		}
		methods, err := p.depositMethodsForAsset(ctx, asset)
		if err != nil {
			// Unknown asset / invalid asset is definitive; transient network/rate errors keep fallback.
			lower := strings.ToLower(err.Error())
			if strings.Contains(lower, "unknown asset") || strings.Contains(lower, "invalid asset") {
				methodsByAsset[asset] = nil
			} else {
				transientFail[asset] = true
			}
			continue
		}
		methodsByAsset[asset] = methods
	}

	filtered := make([]processor.CryptoAssetPair, 0, len(defaultWatchedPairs))
	for _, pair := range defaultWatchedPairs {
		asset := krakenAsset(pair.Token, pair.Chain)
		if transientFail[asset] {
			// Preserve candidate pair when DepositMethods could not be reached transiently.
			filtered = append(filtered, pair)
			continue
		}
		methods := methodsByAsset[asset]
		if len(methods) == 0 {
			continue
		}
		if _, ok := matchDepositMethodForChain(methods, pair.Chain); ok {
			filtered = append(filtered, pair)
		}
	}
	if len(filtered) == 0 {
		// Fail safe: never wipe the entire catalog if every probe failed.
		return p.WatchedPairs()
	}

	p.discoveredMu.Lock()
	p.discoveredPairs = filtered
	p.discoveredAt = time.Now()
	p.discoveredMu.Unlock()

	log.Info("kraken: discovered %d active deposit pairs across %d assets", len(filtered), len(assetOrder))
	out := make([]processor.CryptoAssetPair, len(filtered))
	copy(out, filtered)
	return out, ep
}

// WarmPools implements processor.DepositPoolProcessor.
// To avoid spamming Kraken's private funding API rate limits with 20+ simultaneous
// DepositAddresses calls on boot, WarmPools eagerly warms only the core high-traffic
// pool families (EVM unified, Solana, Bitcoin) with rate-limit pacing. All other
// native chains warm lazily on first checkout via GenerateAddress.
func (p *Processor) WarmPools(ctx context.Context, pairs []processor.CryptoAssetPair) error {
	if !p.IsAvailable(ctx) {
		return nil
	}
	seenFamily := make(map[string]bool)
	var firstErr error
	warmed := 0
	for _, pair := range pairs {
		fam := coarseFamily(pair.Chain, pair.Token)
		if !isCoreWarmFamily(fam) || seenFamily[fam] {
			continue
		}
		seenFamily[fam] = true
		if p.baseURL == defaultBaseURL && warmed > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(350 * time.Millisecond):
			}
		}
		warmed++
		n, err := p.EnsurePool(ctx, pair.Chain, pair.Token, DefaultAddressPoolSize)
		if err != nil {
			log.Warn("deposit pool warm (%s %s/%s, %d/%d): %v", p.Type(), pair.Chain, pair.Token, n, DefaultAddressPoolSize, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		log.Info("deposit pool ready (%s %s/%s: %d/%d unused addresses)", p.Type(), pair.Chain, pair.Token, n, DefaultAddressPoolSize)
	}
	return firstErr
}

func isCoreWarmFamily(fam string) bool {
	switch fam {
	case "evm", "solana", "bitcoin":
		return true
	default:
		return false
	}
}

func coarseFamily(chain, token string) string {
	switch strings.ToLower(strings.TrimSpace(chain)) {
	case "ethereum", "base", "arbitrum", "optimism", "polygon", "avalanche":
		return "evm"
	case "solana":
		return "solana"
	case "bitcoin":
		return "bitcoin"
	default:
		return strings.ToLower(strings.TrimSpace(chain)) + ":" + strings.ToLower(strings.TrimSpace(token))
	}
}

// ReplenishPools implements processor.DepositPoolProcessor.
func (p *Processor) ReplenishPools(ctx context.Context) error {
	return p.ReplenishPendingPools(ctx)
}

// RetireAddress implements processor.DepositPoolProcessor.
func (p *Processor) RetireAddress(ctx context.Context, chain, token, address string) error {
	return p.RetireAndRotate(ctx, chain, token, address)
}

// ListInboundDeposits implements processor.DepositPoolProcessor.
func (p *Processor) ListInboundDeposits(ctx context.Context, chain, token string) ([]processor.InboundDeposit, error) {
	records, err := p.ListDeposits(ctx, chain, token)
	if err != nil {
		return nil, err
	}
	out := make([]processor.InboundDeposit, 0, len(records))
	for _, r := range records {
		status := strings.ToLower(strings.TrimSpace(r.Status))
		var confirmed bool
		switch status {
		case "success", "settled":
			confirmed = true
		case "pending", "initial":
			confirmed = false
		default:
			continue
		}
		txHash := strings.TrimSpace(r.TxID)
		if txHash == "" {
			txHash = strings.TrimSpace(r.RefID)
		}
		out = append(out, processor.InboundDeposit{
			RefID:     strings.TrimSpace(r.RefID),
			TxHash:    txHash,
			Address:   strings.TrimSpace(r.Info),
			Amount:    strings.TrimSpace(r.Amount),
			Timestamp: r.Time,
			Confirmed: confirmed,
		})
	}
	return out, nil
}

// CachedMinimumCents implements processor.DepositPoolProcessor.
func (p *Processor) CachedMinimumCents(chain, token string) int64 {
	return p.CachedMinimumUSDCents(chain, token)
}

var (
	_ processor.ManagedAccountProcessor      = (*Processor)(nil)
	_ processor.DepositPoolProcessor         = (*Processor)(nil)
	_ processor.SpotPricer                   = (*Processor)(nil)
	_ processor.AutoLiquidator               = (*Processor)(nil)
	_ processor.ConversionSpreadProvider     = (*Processor)(nil)
	_ processor.DynamicWatchedPairsProcessor = (*Processor)(nil)
)
