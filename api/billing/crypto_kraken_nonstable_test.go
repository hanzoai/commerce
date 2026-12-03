package billing

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/hanzoai/commerce/billing/bucket"
	"github.com/hanzoai/commerce/billing/depositledger"
	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/cryptopaymentintent"
	"github.com/hanzoai/commerce/models/organization"
	txutil "github.com/hanzoai/commerce/models/transaction/util"
	"github.com/hanzoai/commerce/payment/processor"
	"github.com/hanzoai/commerce/payment/providers/kraken"
	"github.com/hanzoai/commerce/payment/routing"
	"github.com/hanzoai/commerce/util/nscontext"
	"github.com/hanzoai/commerce/util/test/ae"
)

// TestKrakenNonStablecoin_QuoteSettleAndAutoLiquidateEndToEnd verifies the full
// non-stablecoin crypto deposit lifecycle through Kraken:
//  1. GetCryptoOptions exposes Kraken non-stablecoins (BTC, ETH, SOL, XRP, etc.)
//     with stablecoin=false, spreadBps=100 alongside stablecoins (USDC) with
//     stablecoin=true, spreadBps=0.
//  2. CreateCryptoDeposit for a non-stablecoin (BTC) quotes exact +1% gross-up
//     coin units at Kraken's live spot bid and persists spreadBps/spotRate/expectedAmount.
//  3. Settling the BTC deposit credits exact net USD cents (spotBid * units * (1 - 1%))
//     with ExchangeRate=RateString(spotBid), triggers exactly ONE market sell via
//     POST /0/private/AddOrder, and never double-sells on replay.
//  4. Tagged Kraken chains (XRPL) mint address + tag via Kraken without hitting the
//     direct-RPC pooled refusal.
//  5. Stablecoin deposits (USDC) credit 1:1 with 0 bps and trigger ZERO AddOrder calls.
//  6. EGeneral:Permission denied on AddOrder is non-fatal: customer balance is still
//     durably credited with zero rollback.
func TestKrakenNonStablecoin_QuoteSettleAndAutoLiquidateEndToEnd(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()

	type addOrderReq struct {
		pair      string
		side      string
		orderType string
		volume    string
		clOrdID   string
	}

	var mu sync.Mutex
	var seq int
	depositsByAsset := map[string][]kraken.DepositRecord{}
	var addOrders []addOrderReq
	denyAddOrder := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/0/public/Ticker":
			pair := r.URL.Query().Get("pair")
			bids := map[string]string{
				"XBTUSD": "50000.00000",
				"ETHUSD": "2000.00000",
				"SOLUSD": "100.00000",
				"XRPUSD": "0.50000",
			}
			bid, ok := bids[pair]
			if !ok {
				_ = json.NewEncoder(w).Encode(map[string]interface{}{"error": []string{"EQuery:Unknown asset pair"}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"error": []string{},
				"result": map[string]interface{}{
					pair: map[string]interface{}{"b": []string{bid, "1", "1"}},
				},
			})

		case "/0/public/AssetPairs":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"error": []string{},
				"result": map[string]interface{}{
					"XXBTZUSD": map[string]interface{}{"altname": "XBTUSD", "base": "XXBT", "quote": "ZUSD", "ordermin": "0.00006", "lot_decimals": 8},
					"XETHZUSD": map[string]interface{}{"altname": "ETHUSD", "base": "XETH", "quote": "ZUSD", "ordermin": "0.002", "lot_decimals": 8},
					"SOLUSD":   map[string]interface{}{"altname": "SOLUSD", "base": "SOL", "quote": "ZUSD", "ordermin": "0.05", "lot_decimals": 8},
					"XXRPZUSD": map[string]interface{}{"altname": "XRPUSD", "base": "XXRP", "quote": "ZUSD", "ordermin": "4", "lot_decimals": 8},
				},
			})

		case "/0/private/DepositMethods":
			body, _ := io.ReadAll(r.Body)
			vals, _ := url.ParseQuery(string(body))
			var methods []kraken.DepositMethod
			switch vals.Get("asset") {
			case "USDC":
				methods = []kraken.DepositMethod{{Method: "USDC - Base (Unified)", GenAddress: true, Minimum: "2.50"}}
			case "XBT":
				methods = []kraken.DepositMethod{{Method: "Bitcoin", GenAddress: true}}
			case "XETH":
				methods = []kraken.DepositMethod{{Method: "Ether (Hex)", GenAddress: true}}
			case "SOL":
				methods = []kraken.DepositMethod{{Method: "Solana", GenAddress: true}}
			case "XXRP":
				methods = []kraken.DepositMethod{{Method: "Ripple XRP", GenAddress: true}}
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"error": []string{}, "result": methods})

		case "/0/private/DepositAddresses":
			body, _ := io.ReadAll(r.Body)
			vals, _ := url.ParseQuery(string(body))
			mu.Lock()
			seq++
			id := seq
			mu.Unlock()
			asset := vals.Get("asset")
			var addr kraken.DepositAddress
			switch asset {
			case "XBT":
				addr = kraken.DepositAddress{Address: fmt.Sprintf("bc1qtestbtc%030d", id), New: true}
			case "SOL":
				addr = kraken.DepositAddress{Address: fmt.Sprintf("So1TestAddr%030d", id), New: true}
			case "XXRP":
				addr = kraken.DepositAddress{Address: "rKrakenSharedXRPAccount123456789", Tag: fmt.Sprintf("%d", 10000+id), New: true}
			default:
				addr = kraken.DepositAddress{Address: fmt.Sprintf("0x%040x", id), New: true}
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"error": []string{}, "result": []kraken.DepositAddress{addr}})

		case "/0/private/DepositStatus":
			body, _ := io.ReadAll(r.Body)
			vals, _ := url.ParseQuery(string(body))
			mu.Lock()
			recs := append([]kraken.DepositRecord(nil), depositsByAsset[vals.Get("asset")]...)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"error": []string{}, "result": recs})

		case "/0/private/AddOrder":
			body, _ := io.ReadAll(r.Body)
			vals, _ := url.ParseQuery(string(body))
			mu.Lock()
			denied := denyAddOrder
			if !denied {
				addOrders = append(addOrders, addOrderReq{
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
					"txid": []string{fmt.Sprintf("OKRAKEN-SELL-%d", len(addOrders))},
				},
			})

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	secret := base64.StdEncoding.EncodeToString([]byte("test-kraken-secret-key-nonstable-end-to-end-test!!"))
	useSecrets(t, mapSecrets{
		"/orgs/hanzo/commerce-secrets/KRAKEN_API_KEY":    "test-kraken-key",
		"/orgs/hanzo/commerce-secrets/KRAKEN_API_SECRET": secret,
	})
	kp := kraken.NewProcessor(kraken.Config{
		APIKey:    "test-kraken-key",
		APISecret: secret,
		APIURL:    srv.URL,
	})
	processor.Register(kp)
	t.Cleanup(func() {
		processor.Register(kraken.NewProcessor(kraken.Config{}))
	})

	krakenAcct := routing.Account{
		Processor: "kraken",
		ID:        "exchange",
		Endpoint:  srv.URL,
		SecretRef: "/orgs/hanzo/commerce-secrets",
		On:        true,
	}
	pol := routing.Default()
	setOn(&pol, "kraken", true)
	pol.Accounts = []routing.Account{{
		Processor: "kraken",
		ID:        "exchange",
		SecretRef: "/orgs/hanzo/commerce-secrets",
		On:        true,
	}}
	pol.CryptoRails = []routing.CryptoRoute{{Asset: "*", Processor: "kraken"}}
	if _, f := WriteRouting(c, "", pol, "test", ""); f != nil {
		t.Fatalf("WriteRouting: %v", f.Err)
	}

	svc, err := depositledger.New([]routing.Account{krakenAcct})
	if err != nil {
		t.Fatalf("depositledger.New: %v", err)
	}
	svc.Start()
	depositledger.SetDefault(svc)
	t.Cleanup(func() {
		svc.Stop()
		depositledger.SetDefault(nil)
	})

	// 1. Verify /v1/billing/crypto/options surfaces non-stablecoins with spreadBps=100 and USDC with spreadBps=0.
	opts, err := GetCryptoOptions(context.Background())
	if err != nil {
		t.Fatalf("GetCryptoOptions: %v", err)
	}
	findAsset := func(chain, token string) (CryptoAsset, bool) {
		for _, a := range opts.Assets {
			if a.Chain == chain && a.Token == token {
				return a, true
			}
		}
		return CryptoAsset{}, false
	}
	if a, ok := findAsset("bitcoin", "btc"); !ok || a.Stablecoin || a.SpreadBps != 100 {
		t.Fatalf("options bitcoin/btc = (%+v, %v), want stablecoin=false spreadBps=100", a, ok)
	}
	if a, ok := findAsset("solana", "sol"); !ok || a.Stablecoin || a.SpreadBps != 100 {
		t.Fatalf("options solana/sol = (%+v, %v), want stablecoin=false spreadBps=100", a, ok)
	}
	if a, ok := findAsset("xrpl", "xrp"); !ok || a.Stablecoin || a.SpreadBps != 100 {
		t.Fatalf("options xrpl/xrp = (%+v, %v), want stablecoin=false spreadBps=100", a, ok)
	}
	if a, ok := findAsset("base", "usdc"); !ok || !a.Stablecoin || a.SpreadBps != 0 {
		t.Fatalf("options base/usdc = (%+v, %v), want stablecoin=true spreadBps=0", a, ok)
	}

	org := organization.New(datastore.New(c))
	org.Name = "hanzo"
	org.Live = true
	if err := org.Create(); err != nil {
		t.Fatalf("create org: %v", err)
	}

	// 2. Quote $100.00 in BTC at $50,000.00 bid + 100 bps spread:
	//    grossCents = ceil(10000 * 10000 / 9900) = 10102
	//    expectedUnits = ceil(10102 / 5000000) = 0.0020204 BTC
	btcDep, err := CreateCryptoDeposit(context.Background(), org, "hanzo/alice", "bitcoin", "btc", 10000)
	if err != nil {
		t.Fatalf("CreateCryptoDeposit(btc): %v", err)
	}
	if btcDep.SpreadBps != 100 {
		t.Fatalf("btcDep.SpreadBps = %d, want 100", btcDep.SpreadBps)
	}
	if btcDep.SpotRate != "50000.00000000" {
		t.Fatalf("btcDep.SpotRate = %q, want 50000.00000000", btcDep.SpotRate)
	}
	if btcDep.ExpectedAmount != "0.0020204" {
		t.Fatalf("btcDep.ExpectedAmount = %q, want 0.0020204", btcDep.ExpectedAmount)
	}

	// GET readback preserves quote fields.
	readBack, err := GetCryptoDeposit(context.Background(), org, "hanzo/alice", btcDep.ID)
	if err != nil {
		t.Fatalf("GetCryptoDeposit: %v", err)
	}
	if readBack.SpreadBps != 100 || readBack.SpotRate != "50000.00000000" || readBack.ExpectedAmount != "0.0020204" {
		t.Fatalf("readBack quote mismatch: %+v", readBack)
	}

	// 3. Settle BTC deposit: credits exact 10000 cents ($100.00) and triggers 1 market sell.
	mu.Lock()
	depositsByAsset["XBT"] = append(depositsByAsset["XBT"], kraken.DepositRecord{
		Method: "Bitcoin",
		Asset:  "XBT",
		RefID:  "KRAKEN-BTC-REF-1",
		TxID:   "btctxhash0001",
		Info:   btcDep.DepositAddress,
		Amount: "0.0020204",
		Status: "Success",
		Time:   time.Now().Unix(),
	})
	mu.Unlock()

	credited, err := svc.SyncOnce(context.Background())
	if err != nil || credited != 1 {
		t.Fatalf("SyncOnce(btc) = (%d, %v), want (1, nil)", credited, err)
	}

	// Verify exact net credit on intent and ledger.
	orgDB := datastore.New(nscontext.WithNamespace(c, org.Name))
	btcIntent := cryptopaymentintent.New(orgDB)
	if err := btcIntent.GetById(btcDep.ID); err != nil {
		t.Fatalf("reload btcIntent: %v", err)
	}
	if btcIntent.Status != cryptopaymentintent.Succeeded || btcIntent.SettlementAmount != 10000 || btcIntent.ExchangeRate != "50000.00000000" {
		t.Fatalf("btcIntent = status=%s settlement=%d rate=%q, want succeeded/10000/50000.00000000",
			btcIntent.Status, btcIntent.SettlementAmount, btcIntent.ExchangeRate)
	}
	rawAlice, err := txutil.GetRawByCurrency(orgDB.Context, "hanzo/alice", "iam-user", "usd", false)
	if err != nil {
		t.Fatalf("read alice balance: %v", err)
	}
	if got := int64(bucket.Compute(rawAlice, "hanzo/alice", time.Now()).Balance); got != 10000 {
		t.Fatalf("alice balance after BTC = %d, want 10000", got)
	}

	mu.Lock()
	if len(addOrders) != 1 {
		t.Fatalf("addOrders count = %d, want 1", len(addOrders))
	}
	ao := addOrders[0]
	mu.Unlock()
	if ao.pair != "XBTUSD" || ao.side != "sell" || ao.orderType != "market" || ao.volume != "0.0020204" || ao.clOrdID == "" {
		t.Fatalf("unexpected AddOrder on BTC settlement: %+v", ao)
	}

	// Replay SyncOnce: 0 additional credits and 0 additional AddOrders.
	credited2, err := svc.SyncOnce(context.Background())
	if err != nil || credited2 != 0 {
		t.Fatalf("replay SyncOnce = (%d, %v), want (0, nil)", credited2, err)
	}
	mu.Lock()
	if len(addOrders) != 1 {
		t.Fatalf("replay placed duplicate AddOrder! count=%d", len(addOrders))
	}
	mu.Unlock()

	// 4. XRPL tagged Kraken deposit works (address + tag minted from Kraken).
	xrpDep, err := CreateCryptoDeposit(context.Background(), org, "hanzo/bob", "xrpl", "xrp", 5000)
	if err != nil {
		t.Fatalf("CreateCryptoDeposit(xrpl/xrp): %v", err)
	}
	if xrpDep.DepositAddress == "" || xrpDep.AddressTag == "" || xrpDep.SpreadBps != 100 || xrpDep.SpotRate != "0.50000000" {
		t.Fatalf("unexpected XRPL Kraken deposit: %+v", xrpDep)
	}

	// 5. Stablecoin deposit (USDC) has 0 bps and triggers ZERO AddOrder calls.
	usdcDep, err := CreateCryptoDeposit(context.Background(), org, "hanzo/carol", "base", "usdc", 2500)
	if err != nil {
		t.Fatalf("CreateCryptoDeposit(usdc): %v", err)
	}
	if usdcDep.SpreadBps != 0 || usdcDep.SpotRate != "" || usdcDep.ExpectedAmount != "" {
		t.Fatalf("stablecoin deposit should not have non-stable quote fields: %+v", usdcDep)
	}
	mu.Lock()
	depositsByAsset["USDC"] = append(depositsByAsset["USDC"], kraken.DepositRecord{
		Method: "USDC - Base (Unified)",
		Asset:  "USDC",
		RefID:  "KRAKEN-USDC-REF-1",
		TxID:   "0xusdctx0001",
		Info:   usdcDep.DepositAddress,
		Amount: "25.00",
		Status: "Success",
		Time:   time.Now().Unix(),
	})
	mu.Unlock()

	creditedUSDC, err := svc.SyncOnce(context.Background())
	if err != nil || creditedUSDC != 1 {
		t.Fatalf("SyncOnce(usdc) = (%d, %v), want (1, nil)", creditedUSDC, err)
	}
	mu.Lock()
	if len(addOrders) != 1 {
		t.Fatalf("USDC settlement must NEVER call AddOrder! count=%d", len(addOrders))
	}
	mu.Unlock()

	// 6. Permission denied on AddOrder is non-fatal: SOL credit still commits cleanly.
	solDep, err := CreateCryptoDeposit(context.Background(), org, "hanzo/dave", "solana", "sol", 10000)
	if err != nil {
		t.Fatalf("CreateCryptoDeposit(sol): %v", err)
	}
	mu.Lock()
	denyAddOrder = true
	depositsByAsset["SOL"] = append(depositsByAsset["SOL"], kraken.DepositRecord{
		Method: "Solana",
		Asset:  "SOL",
		RefID:  "KRAKEN-SOL-REF-PERM",
		TxID:   "soltxperm0001",
		Info:   solDep.DepositAddress,
		Amount: "1.0102",
		Status: "Success",
		Time:   time.Now().Unix(),
	})
	mu.Unlock()

	creditedSOL, err := svc.SyncOnce(context.Background())
	if err != nil || creditedSOL != 1 {
		t.Fatalf("SyncOnce(sol with permission denied) = (%d, %v), want (1, nil)", creditedSOL, err)
	}
	rawDave, err := txutil.GetRawByCurrency(orgDB.Context, "hanzo/dave", "iam-user", "usd", false)
	if err != nil {
		t.Fatalf("read dave balance: %v", err)
	}
	if got := int64(bucket.Compute(rawDave, "hanzo/dave", time.Now()).Balance); got != 10000 {
		t.Fatalf("dave balance after SOL (with permission denied on AddOrder) = %d, want 10000", got)
	}
}
