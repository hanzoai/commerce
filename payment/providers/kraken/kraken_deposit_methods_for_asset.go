package kraken

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment/processor"
)

func (p *Processor) depositMethodsForAsset(ctx context.Context, asset string) ([]DepositMethod, error) {
	p.methodMu.RLock()
	cached, ok := p.methodCache[asset]
	p.methodMu.RUnlock()
	if ok && len(cached) > 0 {
		return cached, nil
	}

	form := url.Values{}
	form.Set("asset", asset)

	var methods []DepositMethod
	if err := p.privatePost(ctx, "/0/private/DepositMethods", form, &methods); err != nil {
		return nil, err
	}

	if len(methods) > 0 {
		p.methodMu.Lock()
		p.methodCache[asset] = methods
		p.methodMu.Unlock()
	}
	return methods, nil
}

// matchMethodForChain selects the Kraken deposit method corresponding to chain.
//
// Kraken supports chain-specific methods (e.g. "Arbitrum One", "Polygon",
// "Solana", "Base") as well as Unified EVM Deposit Methods where all EVM
// networks share an "Ethereum" / "ERC-20" / unified method on the account.
func matchMethodForChain(methods []DepositMethod, chain string) (string, bool) {
	if dm, ok := matchDepositMethodForChain(methods, chain); ok {
		return dm.Method, true
	}
	return "", false
}

// explicitChainTokens are method-name substrings that pin a Kraken deposit method
// to a specific chain. Used so the generic "unified" fallback never falsely matches
// a method explicitly scoped to a DIFFERENT chain (e.g. "ETH - Optimism (Unified)"
// must not match "avalanche" or "ethereum").
var explicitChainTokens = []struct {
	chain string
	token string
}{
	{"ethereum", "ethereum"},
	{"base", "base"},
	{"arbitrum", "arbitrum"},
	{"optimism", "optimism"},
	{"polygon", "polygon"},
	{"avalanche", "avalanche"},
	{"solana", "solana"},
	{"solana", "(spl)"},
	{"ton", "ton"},
	{"tron", "trc20"},
	{"tron", "tron"},
	{"stellar", "stellar"},
	{"sui", "sui"},
	{"hedera", "hedera"},
	{"bsc", "bnb chain"},
	{"bsc", "bsc"},
	{"other", "ink"},
	{"other", "unichain"},
	{"other", "robinhood"},
	{"other", "zksync"},
	{"other", "linea"},
	{"other", "sonic"},
	{"other", "sei"},
	{"other", "xdc"},
	{"other", "tempo"},
	{"other", "arc"},
	{"other", "injective"},
	{"other", "algorand"},
	{"other", "canton"},
	{"other", "aleo"},
	{"other", "flare"},
	{"other", "plasma"},
	{"other", "conflux"},
	{"other", "xlayer"},
	{"other", "hyperliquid"},
	{"other", "aptos"},
}

func methodNamedForOtherChain(name, chain string) bool {
	for _, entry := range explicitChainTokens {
		if entry.chain == chain {
			continue
		}
		if strings.Contains(name, entry.token) {
			return true
		}
	}
	return false
}

func matchDepositMethodForChain(methods []DepositMethod, chain string) (DepositMethod, bool) {
	candidates := chainMethodKeywords(chain)
	// First pass: prefer canonical native asset methods over bridged/variant
	// prefixes (such as "USDC.e", "USDT0", "USDCx", muxed, or Hedera EVM).
	for _, allowVariant := range []bool{false, true} {
		for _, kw := range candidates {
			for _, m := range methods {
				name := strings.ToLower(strings.TrimSpace(m.Method))
				if name == "" {
					continue
				}
				// On Bitcoin, never accidentally match Lightning, Bitcoin Cash, or wrapped kBTC.
				if chain == "bitcoin" && (strings.Contains(name, "lightning") || strings.Contains(name, "bitcoin cash") || strings.Contains(name, "kbtc")) {
					continue
				}
				if !allowVariant {
					if strings.Contains(name, ".e") || strings.HasPrefix(name, "usdt0") || strings.HasPrefix(name, "usdcx") {
						continue
					}
					if chain == "stellar" && strings.Contains(name, "muxed") {
						continue
					}
					if chain == "hedera" && strings.Contains(name, "(evm)") {
						continue
					}
				}
				if kw == "unified" && methodNamedForOtherChain(name, chain) {
					continue
				}
				if strings.Contains(name, kw) {
					return m, true
				}
			}
		}
	}
	return DepositMethod{}, false
}

func isUSDStableToken(token string) bool {
	switch strings.ToLower(strings.TrimSpace(token)) {
	case "usdc", "usdt", "rlusd", "dai", "pyusd":
		return true
	default:
		return false
	}
}

// CachedMinimumUSDCents returns Kraken's deposit minimum in USD cents for (chain, token)
// using cached DepositMethods (and cached spot/ordermin for non-stablecoins), or 0.
func (p *Processor) CachedMinimumUSDCents(chain, token string) int64 {
	asset := krakenAsset(token, chain)
	p.methodMu.RLock()
	methods := p.methodCache[asset]
	p.methodMu.RUnlock()
	if len(methods) == 0 {
		return 0
	}
	dm, ok := matchDepositMethodForChain(methods, strings.ToLower(strings.TrimSpace(chain)))
	if !ok {
		return 0
	}
	if isUSDStableToken(token) {
		return int64(parseDecimalToCents(dm.Minimum))
	}
	return p.nonStableMinimumCentsCached(token, dm.Minimum)
}

// MinimumUSDCents resolves Kraken's deposit minimum in USD cents for (chain, token).
// For USD stablecoins it parses the method minimum directly; for non-stablecoins it
// converts max(method minimum, pair ordermin) to USD cents using the live spot bid
// (with a $1.00 floor whenever a valid deposit method exists).
func (p *Processor) MinimumUSDCents(ctx context.Context, chain, token string) int64 {
	if !p.IsAvailable(ctx) {
		return 0
	}
	asset := krakenAsset(token, chain)
	methods, err := p.depositMethodsForAsset(ctx, asset)
	if err != nil || len(methods) == 0 {
		return 0
	}
	dm, ok := matchDepositMethodForChain(methods, strings.ToLower(strings.TrimSpace(chain)))
	if !ok {
		return 0
	}
	if isUSDStableToken(token) {
		return int64(parseDecimalToCents(dm.Minimum))
	}
	return p.nonStableMinimumCents(ctx, token, dm.Minimum)
}

func chainMethodKeywords(chain string) []string {
	switch chain {
	case "ethereum":
		return []string{"ethereum (erc20)", "ethereum (erc-20)", "erc-20", "erc20", "ether (hex)", "ethereum", "unified", "ether"}
	case "base":
		return []string{"base", "unified"}
	case "arbitrum":
		return []string{"arbitrum one", "arbitrum", "unified"}
	case "optimism":
		return []string{"optimism", "op mainnet", "unified"}
	case "polygon":
		return []string{"polygon", "matic", "unified"}
	case "avalanche":
		return []string{"avalanche", "avax", "c-chain", "unified"}
	case "solana":
		return []string{"solana", "spl"}
	case "bitcoin":
		return []string{"bitcoin"}
	case "ton":
		return []string{"ton"}
	case "xrpl":
		return []string{"ripple", "xrp", "xrpl"}
	case "litecoin":
		return []string{"litecoin", "ltc"}
	case "dogecoin":
		return []string{"dogecoin", "doge", "xdg"}
	case "cardano":
		return []string{"cardano", "ada"}
	case "sui":
		return []string{"sui"}
	case "polkadot":
		return []string{"polkadot", "dot"}
	case "cosmos":
		return []string{"cosmos", "atom"}
	case "stellar":
		return []string{"stellar xlm", "stellar", "xlm"}
	case "bitcoincash":
		return []string{"bitcoin cash", "bch"}
	case "tron":
		return []string{"trc20", "tron", "trx"}
	case "hedera":
		return []string{"hbar - hedera", "hedera", "hbar"}
	case "bsc":
		return []string{"bnb chain", "bnb", "bsc", "bep20", "bep-20"}
	default:
		return []string{chain}
	}
}

func krakenAsset(token, chain string) string {
	switch strings.ToLower(strings.TrimSpace(token)) {
	case "usdc":
		return "USDC"
	case "usdt":
		return "USDT"
	case "rlusd":
		return "RLUSD"
	case "dai":
		return "DAI"
	case "pyusd":
		return "PYUSD"
	case "btc", "xbt":
		return "XBT"
	case "eth":
		return "XETH"
	case "sol":
		return "SOL"
	case "ton":
		return "TON"
	case "xrp":
		return "XXRP"
	case "matic", "pol":
		return "POL"
	case "avax":
		return "AVAX"
	case "ltc":
		return "XLTC"
	case "doge", "xdg":
		return "XDG"
	case "ada":
		return "ADA"
	case "sui":
		return "SUI"
	case "link":
		return "LINK"
	case "aave":
		return "AAVE"
	case "uni":
		return "UNI"
	case "dot":
		return "DOT"
	case "atom":
		return "ATOM"
	case "xlm":
		return "XXLM"
	case "bch":
		return "BCH"
	case "trx":
		return "TRX"
	case "hbar":
		return "HBAR"
	case "bnb":
		return "BNB"
	case "":
		switch chain {
		case "bitcoin":
			return "XBT"
		case "solana":
			return "SOL"
		case "ton":
			return "TON"
		case "xrpl":
			return "XXRP"
		case "litecoin":
			return "XLTC"
		case "dogecoin":
			return "XDG"
		case "cardano":
			return "ADA"
		case "sui":
			return "SUI"
		case "polkadot":
			return "DOT"
		case "cosmos":
			return "ATOM"
		case "stellar":
			return "XXLM"
		case "bitcoincash":
			return "BCH"
		case "tron":
			return "TRX"
		case "hedera":
			return "HBAR"
		case "avalanche":
			return "AVAX"
		case "bsc":
			return "BNB"
		default:
			return "USDC"
		}
	default:
		return strings.ToUpper(strings.TrimSpace(token))
	}
}

func isChainSupported(chain string) bool {
	for _, c := range supportedChains {
		if c == chain {
			return true
		}
	}
	return false
}

func pickDepositAddress(addrs []DepositAddress) (DepositAddress, bool) {
	return pickFreeAddress(addrs, nil)
}

// pickFreeAddress chooses a deposit address, a newly generated one before a reused one,
// and only one that free says is bound to no open payment (nil free accepts any).
func pickFreeAddress(addrs []DepositAddress, free func(string) bool) (DepositAddress, bool) {
	ok := func(a DepositAddress) bool {
		return strings.TrimSpace(a.Address) != "" && (free == nil || free(strings.TrimSpace(a.Address)))
	}
	for _, a := range addrs {
		if a.New && ok(a) {
			return a, true
		}
	}
	for _, a := range addrs {
		if ok(a) {
			return a, true
		}
	}
	return DepositAddress{}, false
}

func (p *Processor) nextNonce() string {
	globalNonceMu.Lock()
	defer globalNonceMu.Unlock()
	now := time.Now().UnixNano()
	if now <= globalLastNonce {
		now = globalLastNonce + 1
	}
	globalLastNonce = now
	return strconv.FormatInt(now, 10)
}

func bumpNonceAfterInvalid() {
	globalNonceMu.Lock()
	defer globalNonceMu.Unlock()
	target := time.Now().UnixNano() + int64(time.Millisecond)
	if target <= globalLastNonce {
		target = globalLastNonce + int64(time.Millisecond)
	}
	globalLastNonce = target
}

// signKrakenRequest computes the Kraken API-Sign header value:
//
//	base64(HMAC-SHA512(uriPath + SHA256(nonce + postData), base64Decode(secret)))
func signKrakenRequest(uriPath, nonce, postData string, secret []byte) string {
	sha := sha256.Sum256([]byte(nonce + postData))
	mac := hmac.New(sha512.New, secret)
	mac.Write([]byte(uriPath))
	mac.Write(sha[:])
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func (p *Processor) publicGet(ctx context.Context, uriPath string, params url.Values, out interface{}) error {
	u := p.baseURL + uriPath
	if len(params) > 0 {
		u += "?" + params.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return processor.NewPaymentError(processor.Kraken, "REQUEST_ERROR", "failed to build kraken public request", err)
	}
	req.Header.Set("User-Agent", "HanzoCommerce/1.0")

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return processor.NewPaymentError(processor.Kraken, "NETWORK_ERROR", "kraken public API request failed", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return processor.NewPaymentError(processor.Kraken, "READ_ERROR", "failed to read kraken public response", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return processor.NewPaymentError(processor.Kraken, fmt.Sprintf("HTTP_%d", resp.StatusCode),
			fmt.Sprintf("kraken HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body))), nil)
	}

	var env krakenEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return processor.NewPaymentError(processor.Kraken, "PARSE_ERROR", "invalid JSON from kraken public API", err)
	}
	if len(env.Error) > 0 {
		joined := strings.Join(env.Error, "; ")
		return processor.NewPaymentError(processor.Kraken, "API_ERROR",
			fmt.Sprintf("kraken error: %s", joined), errors.New(joined))
	}
	if out != nil && len(env.Result) > 0 {
		if err := json.Unmarshal(env.Result, out); err != nil {
			return processor.NewPaymentError(processor.Kraken, "RESULT_PARSE_ERROR",
				"failed to decode kraken public result payload", err)
		}
	}
	return nil
}

func (p *Processor) privatePost(ctx context.Context, uriPath string, form url.Values, out interface{}) error {
	err := p.privatePostOnce(ctx, uriPath, form, out)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "invalid nonce") {
		bumpNonceAfterInvalid()
		select {
		case <-ctx.Done():
			return err
		case <-time.After(100 * time.Millisecond):
		}
		return p.privatePostOnce(ctx, uriPath, form, out)
	}
	return err
}

func (p *Processor) privatePostOnce(ctx context.Context, uriPath string, form url.Values, out interface{}) error {
	vals := url.Values{}
	for k, vs := range form {
		for _, v := range vs {
			vals.Add(k, v)
		}
	}
	nonce := p.nextNonce()
	vals.Set("nonce", nonce)
	if p.otp != "" && vals.Get("otp") == "" {
		vals.Set("otp", p.otp)
	}

	postData := vals.Encode()
	sig := signKrakenRequest(uriPath, nonce, postData, p.apiSecret)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+uriPath, strings.NewReader(postData))
	if err != nil {
		return processor.NewPaymentError(processor.Kraken, "REQUEST_ERROR", "failed to build kraken request", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("API-Key", p.apiKey)
	req.Header.Set("API-Sign", sig)
	req.Header.Set("User-Agent", "HanzoCommerce/1.0")

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return processor.NewPaymentError(processor.Kraken, "NETWORK_ERROR", "kraken API request failed", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return processor.NewPaymentError(processor.Kraken, "READ_ERROR", "failed to read kraken response", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return processor.NewPaymentError(processor.Kraken, fmt.Sprintf("HTTP_%d", resp.StatusCode),
			fmt.Sprintf("kraken HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body))), nil)
	}

	var env krakenEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return processor.NewPaymentError(processor.Kraken, "PARSE_ERROR", "invalid JSON from kraken", err)
	}
	if len(env.Error) > 0 {
		joined := strings.Join(env.Error, "; ")
		return processor.NewPaymentError(processor.Kraken, "API_ERROR",
			fmt.Sprintf("kraken error: %s", joined), errors.New(joined))
	}

	if out != nil && len(env.Result) > 0 {
		if err := json.Unmarshal(env.Result, out); err != nil {
			return processor.NewPaymentError(processor.Kraken, "RESULT_PARSE_ERROR",
				"failed to decode kraken result payload", err)
		}
	}
	return nil
}

func parseDecimalToCents(s string) currency.Cents {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	cents, err := currency.USD.Parse(s)
	if err != nil {
		return 0
	}
	return cents
}

var (
	_ processor.PaymentProcessor = (*Processor)(nil)
	_ processor.CryptoProcessor  = (*Processor)(nil)
)
