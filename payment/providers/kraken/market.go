package kraken

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/hanzoai/commerce/log"
	"github.com/hanzoai/commerce/payment/processor"
)

const (
	// DefaultNonStableSpreadBps is the default conversion premium (100 bps = 1.0%)
	// applied to non-stablecoin crypto deposits to cover market slippage and
	// Kraken spot liquidation fees.
	DefaultNonStableSpreadBps = 100

	// usdMicroCentsPerDollar matches depositwatch.RateScale * 100 (1 USD = 10^8 micro-cents).
	usdMicroCentsPerDollar = int64(100 * 1_000_000)

	tickerCacheTTL     = 30 * time.Second
	assetPairsCacheTTL = 10 * time.Minute
)

// ErrBelowOrderMin is returned (non-fatally) by AutoLiquidateUSD when a settled
// deposit volume is smaller than Kraken's minimum order size for the USD pair.
var ErrBelowOrderMin = errors.New("kraken: deposit volume below pair ordermin")

type cachedPrice struct {
	microCents int64
	fetchedAt  time.Time
}

type assetPairInfo struct {
	Key         string `json:"-"`
	AltName     string `json:"altname"`
	WSName      string `json:"wsname"`
	Base        string `json:"base"`
	Quote       string `json:"quote"`
	OrderMin    string `json:"ordermin"`
	LotDecimals int    `json:"lot_decimals"`
}

type tickerEntry struct {
	Ask   []string `json:"a"`
	Bid   []string `json:"b"`
	Close []string `json:"c"`
}

type addOrderResult struct {
	Descr map[string]interface{} `json:"descr"`
	TxID  []string               `json:"txid"`
}

// canonicalUSDPairs maps normalized Hanzo token tickers to Kraken's canonical USD
// spot trading pair altname.
var canonicalUSDPairs = map[string]string{
	"btc":   "XBTUSD",
	"xbt":   "XBTUSD",
	"eth":   "ETHUSD",
	"sol":   "SOLUSD",
	"xrp":   "XRPUSD",
	"ton":   "TONUSD",
	"avax":  "AVAXUSD",
	"pol":   "POLUSD",
	"matic": "POLUSD",
	"ltc":   "LTCUSD",
	"doge":  "XDGUSD",
	"xdg":   "XDGUSD",
	"ada":   "ADAUSD",
	"sui":   "SUIUSD",
	"link":  "LINKUSD",
	"aave":  "AAVEUSD",
	"uni":   "UNIUSD",
	"dot":   "DOTUSD",
	"atom":  "ATOMUSD",
	"xlm":   "XLMUSD",
	"bch":   "BCHUSD",
	"trx":   "TRXUSD",
	"hbar":  "HBARUSD",
	"bnb":   "BNBUSD",
}

// IsStablecoin reports whether token is a 1:1 USD-pegged stablecoin.
func (p *Processor) IsStablecoin(token string) bool {
	return isUSDStableToken(token)
}

// SpreadBps returns the conversion spread in basis points for token:
// 0 for USD stablecoins; default 100 bps (1.0%) for non-stablecoins, overridable
// via Config, account setting "nonStableSpreadBps", or KRAKEN_NONSTABLE_SPREAD_BPS.
func (p *Processor) SpreadBps(token string) int {
	if isUSDStableToken(token) {
		return 0
	}
	if p != nil && p.spreadBpsOverride != nil {
		return clampSpreadBps(*p.spreadBpsOverride)
	}
	if acct := processor.AccountOf(processor.Kraken, "exchange"); acct.Setting("nonStableSpreadBps") != "" {
		if v, err := strconv.Atoi(strings.TrimSpace(acct.Setting("nonStableSpreadBps"))); err == nil {
			return clampSpreadBps(v)
		}
	}
	if raw := strings.TrimSpace(os.Getenv("KRAKEN_NONSTABLE_SPREAD_BPS")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil {
			return clampSpreadBps(v)
		}
	}
	return DefaultNonStableSpreadBps
}

func clampSpreadBps(v int) int {
	if v < 0 {
		return 0
	}
	if v > 5000 {
		return 5000
	}
	return v
}

// AutoSellEnabled reports whether settled non-stablecoin deposits should be
// automatically market-sold to USD on Kraken. Defaults to true; overridable via
// Config, account setting "autoSellUSD", or KRAKEN_AUTO_SELL_USD.
func (p *Processor) AutoSellEnabled() bool {
	if p != nil && p.autoSellOverride != nil {
		return *p.autoSellOverride
	}
	if acct := processor.AccountOf(processor.Kraken, "exchange"); acct.Setting("autoSellUSD") != "" {
		if b, err := strconv.ParseBool(strings.TrimSpace(acct.Setting("autoSellUSD"))); err == nil {
			return b
		}
	}
	if raw := strings.TrimSpace(os.Getenv("KRAKEN_AUTO_SELL_USD")); raw != "" {
		if b, err := strconv.ParseBool(raw); err == nil {
			return b
		}
	}
	return true
}

func canonicalToken(token string) string {
	switch strings.ToLower(strings.TrimSpace(token)) {
	case "xbt":
		return "btc"
	case "matic":
		return "pol"
	case "xdg":
		return "doge"
	default:
		return strings.ToLower(strings.TrimSpace(token))
	}
}

// SpotPriceUSD returns the live Kraken USD spot bid price for token in micro-cents
// (1 USD = 100 * 1_000_000 = 100_000_000, matching depositwatch.RateScale).
// Results are cached for 30 seconds.
func (p *Processor) SpotPriceUSD(ctx context.Context, token string) (int64, error) {
	tok := canonicalToken(token)
	if tok == "" {
		return 0, processor.NewPaymentError(processor.Kraken, "INVALID_TOKEN", "kraken: empty token for spot price", nil)
	}
	if isUSDStableToken(tok) {
		return usdMicroCentsPerDollar, nil
	}

	p.tickerMu.RLock()
	if cached, ok := p.tickerCache[tok]; ok && time.Since(cached.fetchedAt) < tickerCacheTTL && cached.microCents > 0 {
		p.tickerMu.RUnlock()
		return cached.microCents, nil
	}
	p.tickerMu.RUnlock()

	// On the live Kraken API, warm all canonical USD spot pairs in one batched
	// /0/public/Ticker call so /v1/billing/crypto/options never stalls on 20 serial calls.
	if p.baseURL == defaultBaseURL && canonicalUSDPairs[tok] != "" {
		if p.prefetchCanonicalTickers(ctx) {
			p.tickerMu.RLock()
			if cached, ok := p.tickerCache[tok]; ok && time.Since(cached.fetchedAt) < tickerCacheTTL && cached.microCents > 0 {
				p.tickerMu.RUnlock()
				return cached.microCents, nil
			}
			p.tickerMu.RUnlock()
		}
	}

	pair := canonicalUSDPairs[tok]
	var microCents int64
	var err error
	if pair != "" {
		microCents, err = p.fetchTickerBidMicroCents(ctx, pair)
	}
	if err != nil || microCents <= 0 {
		// Fallback lookup via /0/public/AssetPairs.
		if info, perr := p.lookupUSDPair(ctx, tok); perr == nil && info.AltName != "" {
			if info.AltName != pair {
				microCents, err = p.fetchTickerBidMicroCents(ctx, info.AltName)
			}
		} else if err == nil {
			err = perr
		}
	}
	if err != nil {
		return 0, err
	}
	if microCents <= 0 {
		return 0, processor.NewPaymentError(processor.Kraken, "NO_SPOT_PRICE",
			fmt.Sprintf("kraken: no valid USD bid price for %s", strings.ToUpper(tok)), nil)
	}

	p.tickerMu.Lock()
	if p.tickerCache == nil {
		p.tickerCache = make(map[string]cachedPrice)
	}
	p.tickerCache[tok] = cachedPrice{microCents: microCents, fetchedAt: time.Now()}
	p.tickerMu.Unlock()
	return microCents, nil
}

func (p *Processor) fetchTickerBidMicroCents(ctx context.Context, pair string) (int64, error) {
	params := url.Values{}
	params.Set("pair", pair)
	var result map[string]tickerEntry
	if err := p.publicGet(ctx, "/0/public/Ticker", params, &result); err != nil {
		return 0, err
	}
	for _, entry := range result {
		raw := ""
		if len(entry.Bid) > 0 && strings.TrimSpace(entry.Bid[0]) != "" {
			raw = entry.Bid[0]
		} else if len(entry.Close) > 0 && strings.TrimSpace(entry.Close[0]) != "" {
			raw = entry.Close[0]
		}
		if raw == "" {
			continue
		}
		mc, err := parseDecimalToMicroCents(raw)
		if err == nil && mc > 0 {
			return mc, nil
		}
	}
	return 0, processor.NewPaymentError(processor.Kraken, "NO_TICKER",
		fmt.Sprintf("kraken: ticker returned no bid for pair %s", pair), nil)
}

func (p *Processor) loadAssetPairs(ctx context.Context) (map[string]assetPairInfo, error) {
	p.pairMu.RLock()
	if len(p.pairCache) > 0 && time.Since(p.pairCacheAt) < assetPairsCacheTTL {
		cp := p.pairCache
		p.pairMu.RUnlock()
		return cp, nil
	}
	p.pairMu.RUnlock()

	var raw map[string]assetPairInfo
	if err := p.publicGet(ctx, "/0/public/AssetPairs", nil, &raw); err != nil {
		return nil, err
	}
	for k, v := range raw {
		v.Key = k
		raw[k] = v
	}

	p.pairMu.Lock()
	p.pairCache = raw
	p.pairCacheAt = time.Now()
	p.pairMu.Unlock()
	return raw, nil
}

func (p *Processor) lookupUSDPair(ctx context.Context, token string) (assetPairInfo, error) {
	tok := canonicalToken(token)
	pairs, err := p.loadAssetPairs(ctx)
	if err != nil {
		return assetPairInfo{}, err
	}
	wantAlt := canonicalUSDPairs[tok]
	if wantAlt != "" {
		if info, ok := pairs[wantAlt]; ok {
			return info, nil
		}
		for _, info := range pairs {
			if strings.EqualFold(info.AltName, wantAlt) {
				return info, nil
			}
		}
	}

	asset := strings.ToUpper(krakenAsset(tok, ""))
	altAssets := map[string]bool{
		asset:                true,
		"X" + asset:          true,
		strings.ToUpper(tok): true,
	}
	for _, info := range pairs {
		q := strings.ToUpper(info.Quote)
		if q != "ZUSD" && q != "USD" {
			continue
		}
		if altAssets[strings.ToUpper(info.Base)] {
			return info, nil
		}
	}
	return assetPairInfo{}, processor.NewPaymentError(processor.Kraken, "UNKNOWN_PAIR",
		fmt.Sprintf("kraken: no USD spot pair found for %s", strings.ToUpper(tok)), nil)
}

// AutoLiquidateUSD market-sells a settled non-stablecoin crypto deposit to USD on
// Kraken via POST /0/private/AddOrder.
//
// Guarantees:
//   - Stablecoins are never liquidated (returns Skipped=true, err=nil).
//   - Controlled by AutoSellEnabled() (default true; KRAKEN_AUTO_SELL_USD=false disables).
//   - Checks /0/public/AssetPairs ordermin; returns ErrBelowOrderMin if volume < ordermin.
//   - Uses deterministic cl_ord_id derived from refID plus in-process dedup so retries
//     never double-sell the same deposit.
//   - Permission errors (EGeneral:Permission denied) log a clear warning once and
//     return non-fatally so customer deposit credits are never rolled back.
func (p *Processor) AutoLiquidateUSD(ctx context.Context, token, volume, refID string) (processor.LiquidationResult, error) {
	tok := canonicalToken(token)
	if tok == "" || isUSDStableToken(tok) {
		return processor.LiquidationResult{Skipped: true, Reason: "stablecoin"}, nil
	}
	if !p.AutoSellEnabled() {
		return processor.LiquidationResult{Skipped: true, Reason: "auto-sell disabled"}, nil
	}
	if !p.IsAvailable(ctx) {
		return processor.LiquidationResult{Skipped: true, Reason: "not configured"}, nil
	}

	volStr := strings.TrimSpace(volume)
	volRat, ok := parsePositiveRat(volStr)
	if !ok {
		return processor.LiquidationResult{Skipped: true, Reason: "invalid volume"},
			fmt.Errorf("kraken: invalid liquidation volume %q for %s", volume, tok)
	}

	dedupKey := strings.TrimSpace(refID)
	if dedupKey == "" {
		dedupKey = tok + ":" + volStr
	}

	p.liqMu.Lock()
	if prev, done := p.liquidated[dedupKey]; done {
		p.liqMu.Unlock()
		return prev, nil
	}
	if p.liqInFlight == nil {
		p.liqInFlight = make(map[string]bool)
	}
	if p.liqInFlight[dedupKey] {
		p.liqMu.Unlock()
		return processor.LiquidationResult{Skipped: true, Reason: "in-flight"}, nil
	}
	p.liqInFlight[dedupKey] = true
	p.liqMu.Unlock()

	defer func() {
		p.liqMu.Lock()
		delete(p.liqInFlight, dedupKey)
		p.liqMu.Unlock()
	}()

	pairName := canonicalUSDPairs[tok]
	var orderMin string
	lotDecimals := 8
	if info, err := p.lookupUSDPair(ctx, tok); err == nil {
		if info.AltName != "" {
			pairName = info.AltName
		} else if info.Key != "" {
			pairName = info.Key
		}
		orderMin = strings.TrimSpace(info.OrderMin)
		if info.LotDecimals > 0 {
			lotDecimals = info.LotDecimals
		}
	}
	if pairName == "" {
		return processor.LiquidationResult{Skipped: true, Reason: "no USD pair"},
			fmt.Errorf("kraken: no USD pair for %s", tok)
	}

	// Truncate volume down to Kraken's lot_decimals so we never try to sell more
	// than actually settled.
	volStr = truncateDecimalString(volStr, lotDecimals)
	volRat, ok = parsePositiveRat(volStr)
	if !ok {
		return processor.LiquidationResult{Pair: pairName, Volume: volStr, Skipped: true, Reason: "below precision"}, ErrBelowOrderMin
	}

	if orderMin != "" {
		if minRat, mok := parsePositiveRat(orderMin); mok && volRat.Cmp(minRat) < 0 {
			log.Warn("kraken auto-liquidate skipped: %s volume %s < ordermin %s on %s (ref=%s)",
				strings.ToUpper(tok), volStr, orderMin, pairName, refID)
			return processor.LiquidationResult{
				Pair:    pairName,
				Volume:  volStr,
				Skipped: true,
				Reason:  fmt.Sprintf("below ordermin (%s)", orderMin),
			}, ErrBelowOrderMin
		}
	}

	clOrdID := deterministicClientOrderID(dedupKey)
	form := url.Values{}
	form.Set("pair", pairName)
	form.Set("type", "sell")
	form.Set("ordertype", "market")
	form.Set("volume", volStr)
	form.Set("cl_ord_id", clOrdID)

	var res addOrderResult
	if err := p.privatePost(ctx, "/0/private/AddOrder", form, &res); err != nil {
		if isPermissionDeniedErr(err) {
			if p.permWarned.CompareAndSwap(false, true) {
				log.Warn("kraken auto-liquidate disabled by API key permissions (grant Create & modify orders to enable auto-sell to USD): %v", err)
			}
			return processor.LiquidationResult{
				Pair:    pairName,
				Volume:  volStr,
				Skipped: true,
				Reason:  "permission denied",
			}, nil
		}
		return processor.LiquidationResult{Pair: pairName, Volume: volStr}, err
	}

	orderID := ""
	if len(res.TxID) > 0 {
		orderID = strings.TrimSpace(res.TxID[0])
	}
	out := processor.LiquidationResult{
		OrderID: orderID,
		Pair:    pairName,
		Volume:  volStr,
	}

	p.liqMu.Lock()
	if p.liquidated == nil {
		p.liquidated = make(map[string]processor.LiquidationResult)
	}
	p.liquidated[dedupKey] = out
	p.liqMu.Unlock()

	log.Info("kraken auto-liquidated %s %s via %s (ref=%s txid=%s cl_ord_id=%s)",
		volStr, strings.ToUpper(tok), pairName, refID, orderID, clOrdID)
	return out, nil
}

func isPermissionDeniedErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "permission denied")
}

// deterministicClientOrderID produces a deterministic RFC-4122 UUID string from key
// for Kraken's cl_ord_id idempotency parameter.
func deterministicClientOrderID(key string) string {
	sum := sha256.Sum256([]byte("hanzo-commerce-kraken-sell:" + key))
	sum[6] = (sum[6] & 0x0f) | 0x40
	sum[8] = (sum[8] & 0x3f) | 0x80
	h := hex.EncodeToString(sum[:16])
	return fmt.Sprintf("%s-%s-%s-%s-%s", h[0:8], h[8:12], h[12:16], h[16:20], h[20:32])
}

// parseDecimalToMicroCents parses a positive decimal USD price string into exact
// micro-cents (1 USD = 100 * 1_000_000 = 100_000_000), truncating beyond 8 decimals.
func parseDecimalToMicroCents(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, errors.New("empty price")
	}
	if strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	if strings.HasPrefix(s, "-") {
		return 0, errors.New("negative price")
	}
	whole, frac, hasDot := strings.Cut(s, ".")
	if whole == "" {
		whole = "0"
	}
	if hasDot && len(frac) > 8 {
		frac = frac[:8]
	}
	for len(frac) < 8 {
		frac += "0"
	}
	combined := whole + frac
	v, ok := new(big.Int).SetString(combined, 10)
	if !ok || v.Sign() <= 0 || !v.IsInt64() {
		return 0, fmt.Errorf("invalid USD price %q", raw)
	}
	return v.Int64(), nil
}

func parsePositiveRat(s string) (*big.Rat, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, false
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok || r.Sign() <= 0 {
		return nil, false
	}
	return r, true
}

func truncateDecimalString(s string, maxDecimals int) string {
	s = strings.TrimSpace(s)
	if maxDecimals < 0 {
		return s
	}
	whole, frac, hasDot := strings.Cut(s, ".")
	if !hasDot {
		return whole
	}
	if maxDecimals == 0 {
		return whole
	}
	if len(frac) > maxDecimals {
		frac = frac[:maxDecimals]
	}
	frac = strings.TrimRight(frac, "0")
	if frac == "" {
		return whole
	}
	return whole + "." + frac
}

// canonicalPairToToken maps both Kraken altname and X-prefixed response keys back
// to our canonical lowercase token ticker for batched ticker parsing.
var canonicalPairToToken = map[string]string{
	"XBTUSD":   "btc",
	"XXBTZUSD": "btc",
	"ETHUSD":   "eth",
	"XETHZUSD": "eth",
	"SOLUSD":   "sol",
	"XRPUSD":   "xrp",
	"XXRPZUSD": "xrp",
	"TONUSD":   "ton",
	"AVAXUSD":  "avax",
	"POLUSD":   "pol",
	"LTCUSD":   "ltc",
	"XLTCZUSD": "ltc",
	"XDGUSD":   "doge",
	"XXDGZUSD": "doge",
	"ADAUSD":   "ada",
	"SUIUSD":   "sui",
	"LINKUSD":  "link",
	"AAVEUSD":  "aave",
	"UNIUSD":   "uni",
	"DOTUSD":   "dot",
	"ATOMUSD":  "atom",
	"XLMUSD":   "xlm",
	"XXLMZUSD": "xlm",
	"BCHUSD":   "bch",
	"TRXUSD":   "trx",
	"HBARUSD":  "hbar",
	"BNBUSD":   "bnb",
}

const canonicalTickerPairList = "XBTUSD,ETHUSD,SOLUSD,XRPUSD,TONUSD,AVAXUSD,POLUSD,LTCUSD,XDGUSD,ADAUSD,SUIUSD,LINKUSD,AAVEUSD,UNIUSD,DOTUSD,ATOMUSD,XLMUSD,BCHUSD,TRXUSD,HBARUSD,BNBUSD"

func (p *Processor) prefetchCanonicalTickers(ctx context.Context) bool {
	params := url.Values{}
	params.Set("pair", canonicalTickerPairList)
	var result map[string]tickerEntry
	if err := p.publicGet(ctx, "/0/public/Ticker", params, &result); err != nil || len(result) == 0 {
		return false
	}
	now := time.Now()
	p.tickerMu.Lock()
	if p.tickerCache == nil {
		p.tickerCache = make(map[string]cachedPrice)
	}
	populated := false
	for k, entry := range result {
		tok, ok := canonicalPairToToken[strings.ToUpper(k)]
		if !ok {
			continue
		}
		raw := ""
		if len(entry.Bid) > 0 && strings.TrimSpace(entry.Bid[0]) != "" {
			raw = entry.Bid[0]
		} else if len(entry.Close) > 0 && strings.TrimSpace(entry.Close[0]) != "" {
			raw = entry.Close[0]
		}
		if raw == "" {
			continue
		}
		if mc, err := parseDecimalToMicroCents(raw); err == nil && mc > 0 {
			p.tickerCache[tok] = cachedPrice{microCents: mc, fetchedAt: now}
			populated = true
		}
	}
	p.tickerMu.Unlock()
	return populated
}

const defaultNonStableMinUSDCents = int64(100)

func (p *Processor) nonStableMinimumCents(ctx context.Context, token, methodMin string) int64 {
	minRat, hasMin := parsePositiveRat(methodMin)
	if info, err := p.lookupUSDPair(ctx, token); err == nil {
		if omRat, ok := parsePositiveRat(info.OrderMin); ok && (!hasMin || omRat.Cmp(minRat) > 0) {
			minRat = omRat
			hasMin = true
		}
	}
	spotMC, err := p.SpotPriceUSD(ctx, token)
	if err != nil || spotMC <= 0 || !hasMin {
		return defaultNonStableMinUSDCents
	}
	return coinMinToUSDCents(minRat, spotMC)
}

func (p *Processor) nonStableMinimumCentsCached(token, methodMin string) int64 {
	tok := canonicalToken(token)
	minRat, hasMin := parsePositiveRat(methodMin)
	p.pairMu.RLock()
	if len(p.pairCache) > 0 {
		wantAlt := canonicalUSDPairs[tok]
		for _, info := range p.pairCache {
			if strings.EqualFold(info.AltName, wantAlt) {
				if omRat, ok := parsePositiveRat(info.OrderMin); ok && (!hasMin || omRat.Cmp(minRat) > 0) {
					minRat = omRat
					hasMin = true
				}
				break
			}
		}
	}
	p.pairMu.RUnlock()

	p.tickerMu.RLock()
	cached := p.tickerCache[tok]
	p.tickerMu.RUnlock()
	if cached.microCents <= 0 || !hasMin {
		return defaultNonStableMinUSDCents
	}
	return coinMinToUSDCents(minRat, cached.microCents)
}

func coinMinToUSDCents(coinMin *big.Rat, spotMicroCents int64) int64 {
	if coinMin == nil || coinMin.Sign() <= 0 || spotMicroCents <= 0 {
		return defaultNonStableMinUSDCents
	}
	// cents = ceil(coinMin * spotMicroCents / 1_000_000)
	num := new(big.Int).Mul(coinMin.Num(), big.NewInt(spotMicroCents))
	den := new(big.Int).Mul(coinMin.Denom(), big.NewInt(1_000_000))
	num.Add(num, new(big.Int).Sub(den, big.NewInt(1)))
	cents := new(big.Int).Quo(num, den)
	if !cents.IsInt64() || cents.Int64() < defaultNonStableMinUSDCents {
		return defaultNonStableMinUSDCents
	}
	return cents.Int64()
}
