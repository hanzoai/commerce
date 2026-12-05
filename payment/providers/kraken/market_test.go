package kraken

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"

	"hanzo.ai/commerce/payment/processor"
)

func TestSpotPriceUSD_CanonicalSubDollarStableAndCache(t *testing.T) {
	var tickerCalls int64
	p, _ := newTestKrakenProcessor(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/0/public/Ticker":
			atomic.AddInt64(&tickerCalls, 1)
			pair := r.URL.Query().Get("pair")
			switch pair {
			case "XBTUSD":
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"error": []string{},
					"result": map[string]interface{}{
						"XXBTZUSD": map[string]interface{}{
							"b": []string{"59268.30000", "1", "1.000"},
							"a": []string{"59268.40000", "1", "1.000"},
							"c": []string{"59268.35000", "0.1"},
						},
					},
				})
			case "XDGUSD":
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"error": []string{},
					"result": map[string]interface{}{
						"XDGUSD": map[string]interface{}{
							"b": []string{"0.057984500", "1000", "1000"},
						},
					},
				})
			case "FOOUSD":
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"error": []string{},
					"result": map[string]interface{}{
						"FOOUSD": map[string]interface{}{
							"b": []string{"12.34567890", "10", "10"},
						},
					},
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"error":  []string{"EQuery:Unknown asset pair"},
					"result": map[string]interface{}{},
				})
			}
		case "/0/public/AssetPairs":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"error": []string{},
				"result": map[string]interface{}{
					"FOOUSD": map[string]interface{}{
						"altname":      "FOOUSD",
						"base":         "FOO",
						"quote":        "ZUSD",
						"ordermin":     "1",
						"lot_decimals": 8,
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	})

	ctx := context.Background()

	// Stablecoins return exact $1.00000000 (100_000_000 micro-cents) with zero HTTP calls.
	for _, st := range []string{"usdc", "usdt", "dai", "pyusd", "rlusd"} {
		mc, err := p.SpotPriceUSD(ctx, st)
		if err != nil || mc != 100_000_000 {
			t.Fatalf("SpotPriceUSD(%s) = (%d, %v), want (100000000, nil)", st, mc, err)
		}
	}
	if got := atomic.LoadInt64(&tickerCalls); got != 0 {
		t.Fatalf("stablecoin spot prices made %d HTTP calls, want 0", got)
	}

	// BTC canonical pair + 30s cache check.
	btc1, err := p.SpotPriceUSD(ctx, "btc")
	if err != nil || btc1 != 5_926_830_000_000 {
		t.Fatalf("SpotPriceUSD(btc) = (%d, %v), want (5926830000000, nil)", btc1, err)
	}
	btc2, err := p.SpotPriceUSD(ctx, "xbt")
	if err != nil || btc2 != btc1 {
		t.Fatalf("cached SpotPriceUSD(xbt) = (%d, %v), want (%d, nil)", btc2, err, btc1)
	}
	if got := atomic.LoadInt64(&tickerCalls); got != 1 {
		t.Fatalf("expected 1 Ticker call after cached xbt lookup, got %d", got)
	}

	// Sub-dollar coin DOGE preserves 8-decimal precision without float drift.
	doge, err := p.SpotPriceUSD(ctx, "doge")
	if err != nil || doge != 5_798_450 {
		t.Fatalf("SpotPriceUSD(doge) = (%d, %v), want (5798450, nil)", doge, err)
	}

	// Dynamic AssetPairs fallback for unknown token ticker.
	foo, err := p.SpotPriceUSD(ctx, "foo")
	if err != nil || foo != 1_234_567_890 {
		t.Fatalf("SpotPriceUSD(foo fallback) = (%d, %v), want (1234567890, nil)", foo, err)
	}
}

func TestAutoLiquidateUSD_MarketSellIdempotencyOrderMinAndPermissions(t *testing.T) {
	var mu sync.Mutex
	type orderCall struct {
		pair      string
		side      string
		orderType string
		volume    string
		clOrdID   string
	}
	var orders []orderCall
	permDenied := false

	p, _ := newTestKrakenProcessor(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/0/public/AssetPairs":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"error": []string{},
				"result": map[string]interface{}{
					"XXBTZUSD": map[string]interface{}{
						"altname":      "XBTUSD",
						"base":         "XXBT",
						"quote":        "ZUSD",
						"ordermin":     "0.00006",
						"lot_decimals": 8,
					},
					"SUIUSD": map[string]interface{}{
						"altname":      "SUIUSD",
						"base":         "SUI",
						"quote":        "ZUSD",
						"ordermin":     "5",
						"lot_decimals": 5,
					},
					"SOLUSD": map[string]interface{}{
						"altname":      "SOLUSD",
						"base":         "SOL",
						"quote":        "ZUSD",
						"ordermin":     "0.05",
						"lot_decimals": 8,
					},
				},
			})
		case "/0/private/AddOrder":
			body, _ := io.ReadAll(r.Body)
			vals, _ := url.ParseQuery(string(body))
			mu.Lock()
			denied := permDenied
			if !denied {
				orders = append(orders, orderCall{
					pair:      vals.Get("pair"),
					side:      vals.Get("type"),
					orderType: vals.Get("ordertype"),
					volume:    vals.Get("volume"),
					clOrdID:   vals.Get("cl_ord_id"),
				})
			}
			mu.Unlock()
			if denied {
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"error":  []string{"EGeneral:Permission denied"},
					"result": map[string]interface{}{},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"error": []string{},
				"result": map[string]interface{}{
					"descr": map[string]string{"order": "sell " + vals.Get("volume") + " " + vals.Get("pair") + " @ market"},
					"txid":  []string{"OXXXX-12345-ABCDEF"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	})

	ctx := context.Background()

	// 1. Stablecoins never trigger AddOrder.
	for _, st := range []string{"usdc", "usdt", "dai", "pyusd", "rlusd"} {
		res, err := p.AutoLiquidateUSD(ctx, st, "100.00", "REF-STABLE-"+st)
		if err != nil || !res.Skipped {
			t.Fatalf("AutoLiquidateUSD(%s) = (%+v, %v), want skipped", st, res, err)
		}
	}
	if len(orders) != 0 {
		t.Fatalf("stablecoin liquidation placed %d orders, want 0", len(orders))
	}

	// 2. Non-stablecoin BTC triggers exact market sell.
	res, err := p.AutoLiquidateUSD(ctx, "btc", "0.0020204", "REF-BTC-1")
	if err != nil {
		t.Fatalf("AutoLiquidateUSD(btc): %v", err)
	}
	if res.Skipped || res.OrderID != "OXXXX-12345-ABCDEF" || res.Pair != "XBTUSD" || res.Volume != "0.0020204" {
		t.Fatalf("unexpected BTC liquidation result: %+v", res)
	}
	if len(orders) != 1 {
		t.Fatalf("orders = %d, want 1", len(orders))
	}
	o := orders[0]
	if o.pair != "XBTUSD" || o.side != "sell" || o.orderType != "market" || o.volume != "0.0020204" || o.clOrdID == "" {
		t.Fatalf("unexpected AddOrder payload: %+v", o)
	}

	// 3. Replay with same refID is idempotent — NEVER double-sells!
	res2, err := p.AutoLiquidateUSD(ctx, "btc", "0.0020204", "REF-BTC-1")
	if err != nil || res2.OrderID != res.OrderID {
		t.Fatalf("idempotent replay = (%+v, %v), want cached %s", res2, err, res.OrderID)
	}
	if len(orders) != 1 {
		t.Fatalf("idempotent replay placed duplicate order! count=%d", len(orders))
	}

	// 4. Lot decimal truncation (SUI lot_decimals=5).
	resSui, err := p.AutoLiquidateUSD(ctx, "sui", "12.3456789", "REF-SUI-1")
	if err != nil || resSui.Skipped || resSui.Volume != "12.34567" {
		t.Fatalf("SUI lot_decimals truncation = (%+v, %v), want volume 12.34567", resSui, err)
	}

	// 5. Below ordermin returns ErrBelowOrderMin without placing an order.
	resMin, err := p.AutoLiquidateUSD(ctx, "btc", "0.00001", "REF-BTC-DUST")
	if !errors.Is(err, ErrBelowOrderMin) || !resMin.Skipped {
		t.Fatalf("below ordermin = (%+v, %v), want ErrBelowOrderMin", resMin, err)
	}
	if len(orders) != 2 {
		t.Fatalf("below ordermin should not place order, count=%d", len(orders))
	}

	// 6. EGeneral:Permission denied is non-fatal (returns nil error, Skipped=true).
	mu.Lock()
	permDenied = true
	mu.Unlock()
	resPerm, err := p.AutoLiquidateUSD(ctx, "sol", "1.5", "REF-SOL-PERM")
	if err != nil || !resPerm.Skipped || resPerm.Reason != "permission denied" {
		t.Fatalf("permission denied = (%+v, %v), want non-fatal skipped", resPerm, err)
	}

	// 7. Account setting autoSellUSD=false disables auto-sell cleanly.
	restoreAutoSell := processor.SetAccounts(processor.Kraken, []processor.Account{{
		ID:       "exchange",
		Settings: map[string]string{"autoSellUSD": "false"},
	}})
	defer restoreAutoSell()
	resOff, err := p.AutoLiquidateUSD(ctx, "sol", "2.0", "REF-SOL-OFF")
	if err != nil || !resOff.Skipped || resOff.Reason != "auto-sell disabled" {
		t.Fatalf("auto-sell disabled = (%+v, %v), want skipped", resOff, err)
	}
}

func TestSpreadBps_DefaultsAccountSettingsAndStablecoins(t *testing.T) {
	p := NewProcessor(Config{})
	if got := p.SpreadBps("usdc"); got != 0 {
		t.Fatalf("SpreadBps(usdc) = %d, want 0", got)
	}
	if got := p.SpreadBps("btc"); got != 100 {
		t.Fatalf("default SpreadBps(btc) = %d, want 100", got)
	}
	seeded, _, ok := p.SeedAccountFromEnv(map[string]string{
		"KRAKEN_NONSTABLE_SPREAD_BPS": "150",
		"KRAKEN_AUTO_SELL_USD":        "false",
	}, nil)
	if !ok || seeded.Settings["nonStableSpreadBps"] != "150" || seeded.Settings["autoSellUSD"] != "false" {
		t.Fatalf("SeedAccountFromEnv = (%+v, %v), want nonStableSpreadBps=150 and autoSellUSD=false", seeded, ok)
	}
	restore := processor.SetAccounts(processor.Kraken, []processor.Account{{
		ID:       seeded.ID,
		Settings: seeded.Settings,
	}})
	defer restore()
	if got := p.SpreadBps("eth"); got != 150 {
		t.Fatalf("account setting SpreadBps(eth) = %d, want 150", got)
	}
	if got := p.SpreadBps("usdt"); got != 0 {
		t.Fatalf("stablecoin SpreadBps(usdt) with setting = %d, want 0", got)
	}
	if p.AutoSellEnabled() {
		t.Fatalf("AutoSellEnabled() = true, want false when account setting autoSellUSD=false")
	}
}

func TestDiscoverWatchedPairs_AndMethodMatchingAndSmartWarmPools(t *testing.T) {
	var addrCalls []string
	var mu sync.Mutex

	p, _ := newTestKrakenProcessor(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		vals, _ := url.ParseQuery(string(body))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/0/private/DepositMethods":
			asset := vals.Get("asset")
			var methods []DepositMethod
			switch asset {
			case "XBT":
				methods = []DepositMethod{
					{Method: "Bitcoin Lightning", GenAddress: false},
					{Method: "kBTC - Ethereum (Unified)", GenAddress: true},
					{Method: "Bitcoin", GenAddress: true},
				}
			case "XETH":
				methods = []DepositMethod{
					{Method: "ETH - Optimism (Unified)", GenAddress: true},
					{Method: "Ether (Hex)", GenAddress: true},
					{Method: "ETH - Base (Unified)", GenAddress: true},
				}
			case "SOL":
				methods = []DepositMethod{{Method: "Solana", GenAddress: true}}
			case "XXLM":
				methods = []DepositMethod{
					{Method: "Stellar XLM (muxed)", GenAddress: true},
					{Method: "Stellar XLM", GenAddress: true},
				}
			case "HBAR":
				methods = []DepositMethod{
					{Method: "HBAR - Hedera (EVM)", GenAddress: true},
					{Method: "HBAR - Hedera", GenAddress: true},
				}
			case "USDC":
				methods = []DepositMethod{
					{Method: "USDC - Base (Unified)", GenAddress: true},
					{Method: "USDC (SPL)", GenAddress: true},
				}
			default:
				methods = nil
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"error": []string{}, "result": methods})
		case "/0/private/DepositAddresses":
			mu.Lock()
			addrCalls = append(addrCalls, vals.Get("asset")+":"+vals.Get("method"))
			mu.Unlock()
			addrs := make([]DepositAddress, DefaultAddressPoolSize)
			for i := range addrs {
				addrs[i] = DepositAddress{Address: "addr-" + vals.Get("asset") + "-" + string(rune('0'+i)), New: true}
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"error": []string{}, "result": addrs})
		default:
			http.NotFound(w, r)
		}
	})

	ctx := context.Background()
	pairs, _ := p.DiscoverWatchedPairs(ctx)
	has := func(chain, token string) bool {
		for _, pair := range pairs {
			if pair.Chain == chain && pair.Token == token {
				return true
			}
		}
		return false
	}

	if !has("bitcoin", "btc") || !has("ethereum", "eth") || !has("base", "eth") || !has("optimism", "eth") || !has("solana", "sol") || !has("stellar", "xlm") || !has("hedera", "hbar") || !has("base", "usdc") || !has("solana", "usdc") {
		t.Fatalf("missing expected discovered pairs: %+v", pairs)
	}
	// XETH had NO polygon/arbitrum method, and DOGE/ADA returned empty methods — must be excluded!
	if has("polygon", "eth") || has("arbitrum", "eth") || has("dogecoin", "doge") || has("cardano", "ada") {
		t.Fatalf("unexpected unsupported pair leaked into discovered list: %+v", pairs)
	}

	// Verify exact method selection for tricky live Kraken names:
	if m, err := p.resolveDepositMethod(ctx, "ethereum", "eth", "XETH"); err != nil || m != "Ether (Hex)" {
		t.Fatalf("resolveDepositMethod(ethereum, eth) = (%q, %v), want Ether (Hex)", m, err)
	}
	if m, err := p.resolveDepositMethod(ctx, "bitcoin", "btc", "XBT"); err != nil || m != "Bitcoin" {
		t.Fatalf("resolveDepositMethod(bitcoin, btc) = (%q, %v), want Bitcoin", m, err)
	}
	if m, err := p.resolveDepositMethod(ctx, "stellar", "xlm", "XXLM"); err != nil || m != "Stellar XLM" {
		t.Fatalf("resolveDepositMethod(stellar, xlm) = (%q, %v), want Stellar XLM", m, err)
	}
	if m, err := p.resolveDepositMethod(ctx, "hedera", "hbar", "HBAR"); err != nil || m != "HBAR - Hedera" {
		t.Fatalf("resolveDepositMethod(hedera, hbar) = (%q, %v), want HBAR - Hedera", m, err)
	}

	// Smart WarmPools: only warms core families (evm, solana, bitcoin), NOT stellar/hedera!
	if err := p.WarmPools(ctx, pairs); err != nil {
		t.Fatalf("WarmPools: %v", err)
	}
	if len(addrCalls) != 3 {
		t.Fatalf("WarmPools called DepositAddresses %d times (%v), want exactly 3 core families (evm, solana, bitcoin)", len(addrCalls), addrCalls)
	}
}

func TestMinimumUSDCents_NonStablecoinUsesMaxOfDepositMinAndOrderMin(t *testing.T) {
	p, _ := newTestKrakenProcessor(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		vals, _ := url.ParseQuery(string(body))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/0/private/DepositMethods":
			switch vals.Get("asset") {
			case "XBT":
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"error":  []string{},
					"result": []DepositMethod{{Method: "Bitcoin", GenAddress: true, Minimum: "0.0001"}},
				})
			case "SOL":
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"error":  []string{},
					"result": []DepositMethod{{Method: "Solana", GenAddress: true, Minimum: "0.01"}},
				})
			}
		case "/0/public/AssetPairs":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"error": []string{},
				"result": map[string]interface{}{
					"XXBTZUSD": map[string]interface{}{"altname": "XBTUSD", "base": "XXBT", "quote": "ZUSD", "ordermin": "0.00006", "lot_decimals": 8},
					"SOLUSD":   map[string]interface{}{"altname": "SOLUSD", "base": "SOL", "quote": "ZUSD", "ordermin": "0.05", "lot_decimals": 8},
				},
			})
		case "/0/public/Ticker":
			pair := r.URL.Query().Get("pair")
			bids := map[string]string{"XBTUSD": "60000.00", "SOLUSD": "100.00"}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"error":  []string{},
				"result": map[string]interface{}{pair: map[string]interface{}{"b": []string{bids[pair]}}},
			})
		}
	})

	ctx := context.Background()
	// BTC: deposit min 0.0001 > ordermin 0.00006 -> 0.0001 * $60,000 = $6.00 (600 cents)
	if got := p.MinimumUSDCents(ctx, "bitcoin", "btc"); got != 600 {
		t.Fatalf("MinimumUSDCents(bitcoin, btc) = %d, want 600", got)
	}
	// SOL: ordermin 0.05 > deposit min 0.01 -> 0.05 * $100 = $5.00 (500 cents)
	if got := p.MinimumUSDCents(ctx, "solana", "sol"); got != 500 {
		t.Fatalf("MinimumUSDCents(solana, sol) = %d, want 500", got)
	}
	// Cached lookup returns the exact same minimums without hitting network.
	if got := p.CachedMinimumUSDCents("bitcoin", "btc"); got != 600 {
		t.Fatalf("CachedMinimumUSDCents(bitcoin, btc) = %d, want 600", got)
	}
	if got := p.CachedMinimumUSDCents("solana", "sol"); got != 500 {
		t.Fatalf("CachedMinimumUSDCents(solana, sol) = %d, want 500", got)
	}
}
