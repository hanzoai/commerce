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

	"github.com/hanzoai/commerce/billing/depositledger"
	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/payment/processor"
	"github.com/hanzoai/commerce/payment/providers/kraken"
	"github.com/hanzoai/commerce/payment/routing"
	"github.com/hanzoai/commerce/util/test/ae"
)

// TestAgentDiscoveryCatalogAndCheckout_KrakenWithoutStripe verifies that when
// Stripe is disabled by policy (COMMERCE_DISABLED_PROCESSORS=stripe) and Kraken
// is enabled:
//  1. ReadDiscovery returns non-empty Payment ["stablecoin", "crypto"].
//  2. ReadCatalog returns Payment options for Kraken stablecoin (base first) and crypto.
//  3. CompleteCheckout with type="stablecoin" (network="base") and type="crypto"
//     (network="bitcoin", token="btc") both mint live Kraken deposit addresses
//     with exact quote fields and status="awaiting_payment" — zero Stripe required.
func TestAgentDiscoveryCatalogAndCheckout_KrakenWithoutStripe(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()

	// Disable Stripe globally just like production COMMERCE_DISABLED_PROCESSORS=stripe.
	t.Setenv("COMMERCE_DISABLED_PROCESSORS", "stripe")

	var mu sync.Mutex
	var seq int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/0/public/Ticker":
			pair := r.URL.Query().Get("pair")
			bids := map[string]string{"XBTUSD": "50000.00000", "ETHUSD": "2000.00000"}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"error":  []string{},
				"result": map[string]interface{}{pair: map[string]interface{}{"b": []string{bids[pair]}}},
			})
		case "/0/public/AssetPairs":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"error": []string{},
				"result": map[string]interface{}{
					"XXBTZUSD": map[string]interface{}{"altname": "XBTUSD", "base": "XXBT", "quote": "ZUSD", "ordermin": "0.00006", "lot_decimals": 8},
				},
			})
		case "/0/private/DepositMethods":
			body, _ := io.ReadAll(r.Body)
			vals, _ := url.ParseQuery(string(body))
			var methods []kraken.DepositMethod
			switch vals.Get("asset") {
			case "USDC":
				methods = []kraken.DepositMethod{
					{Method: "USDC - Ethereum (Unified)", GenAddress: true, Minimum: "2.50"},
					{Method: "USDC - Base (Unified)", GenAddress: true, Minimum: "2.50"},
					{Method: "USDC (SPL)", GenAddress: true, Minimum: "0.40"},
				}
			case "XBT":
				methods = []kraken.DepositMethod{{Method: "Bitcoin", GenAddress: true, Minimum: "0.0001"}}
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"error": []string{}, "result": methods})
		case "/0/private/DepositAddresses":
			body, _ := io.ReadAll(r.Body)
			vals, _ := url.ParseQuery(string(body))
			mu.Lock()
			seq++
			id := seq
			mu.Unlock()
			addr := fmt.Sprintf("0x%040x", id)
			if vals.Get("asset") == "XBT" {
				addr = fmt.Sprintf("bc1qagentbtc%029d", id)
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"error":  []string{},
				"result": []kraken.DepositAddress{{Address: addr, New: true}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	secret := base64.StdEncoding.EncodeToString([]byte("test-kraken-secret-key-agent-checkout-without-stripe!!"))
	useSecrets(t, mapSecrets{
		"/orgs/hanzo/commerce-secrets/KRAKEN_API_KEY":    "test-kraken-key",
		"/orgs/hanzo/commerce-secrets/KRAKEN_API_SECRET": secret,
	})
	kp := kraken.NewProcessor(kraken.Config{APIKey: "test-kraken-key", APISecret: secret, APIURL: srv.URL})
	processor.Register(kp)
	t.Cleanup(func() { processor.Register(kraken.NewProcessor(kraken.Config{})) })

	krakenAcct := routing.Account{
		Processor: "kraken",
		ID:        "exchange",
		Endpoint:  srv.URL,
		SecretRef: "/orgs/hanzo/commerce-secrets",
		On:        true,
	}
	pol := routing.Default()
	setOn(&pol, "kraken", true)
	pol.Accounts = []routing.Account{{Processor: "kraken", ID: "exchange", SecretRef: "/orgs/hanzo/commerce-secrets", On: true}}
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

	ctx := context.Background()

	// 1. ReadDiscovery returns ["stablecoin", "crypto"] (NEVER empty!).
	disc := ReadDiscovery(ctx)
	if len(disc.Payment) != 2 || disc.Payment[0] != "stablecoin" || disc.Payment[1] != "crypto" {
		t.Fatalf("ReadDiscovery.Payment = %v, want [stablecoin crypto]", disc.Payment)
	}

	org := organization.New(datastore.New(c))
	org.Name = "hanzo"
	org.Live = true
	if err := org.Create(); err != nil {
		t.Fatalf("create org: %v", err)
	}

	// 2. ReadCatalog returns Kraken stablecoin (Base first) + crypto options.
	cat, err := ReadCatalog(ctx, org, "api.hanzo.ai")
	if err != nil {
		t.Fatalf("ReadCatalog: %v", err)
	}
	var stableOpt, cryptoOpt *PaymentOption
	for i := range cat.Payment {
		switch cat.Payment[i].Type {
		case "stablecoin":
			stableOpt = &cat.Payment[i]
		case "crypto":
			cryptoOpt = &cat.Payment[i]
		}
	}
	if stableOpt == nil || stableOpt.Processor != "kraken" || stableOpt.Currency != "usdc" || len(stableOpt.Networks) == 0 || stableOpt.Networks[0] != "base" {
		t.Fatalf("ReadCatalog stablecoin option = %+v, want kraken/usdc with base first", stableOpt)
	}
	if cryptoOpt == nil || cryptoOpt.Processor != "kraken" || len(cryptoOpt.Networks) == 0 {
		t.Fatalf("ReadCatalog crypto option = %+v, want kraken crypto networks", cryptoOpt)
	}

	// 3. Checkout completion with type="stablecoin", network="base" mints Kraken Base USDC address.
	co1, f := CreateCheckout(ctx, org, "hanzo/agent-1", "api.hanzo.ai", []ItemIn{{Kind: "credit", UsdCents: 2500}})
	if f != nil {
		t.Fatalf("CreateCheckout 1: %v", f)
	}
	res1 := CompleteCheckout(ctx, org, "hanzo/agent-1", "api.hanzo.ai", co1.ID, "idem-stable-1", PaymentIn{Type: "stablecoin", Network: "base"})
	if res1.Status != 202 || res1.View == nil || res1.View.Next == nil {
		t.Fatalf("CompleteCheckout(stablecoin) = status=%d view=%+v", res1.Status, res1.View)
	}
	n1 := res1.View.Next
	if n1.DepositAddress == "" || n1.Network != "base" || n1.Token != "usdc" || n1.Status != "awaiting_payment" || n1.ExpectedAmount != "25.00" || n1.SpreadBps != 0 {
		t.Fatalf("unexpected stablecoin NextAction: %+v", n1)
	}

	// 4. Checkout completion with type="crypto", network="bitcoin", token="btc" quotes +1% spread and mints BTC address.
	co2, f := CreateCheckout(ctx, org, "hanzo/agent-2", "api.hanzo.ai", []ItemIn{{Kind: "credit", UsdCents: 10000}})
	if f != nil {
		t.Fatalf("CreateCheckout 2: %v", f)
	}
	res2 := CompleteCheckout(ctx, org, "hanzo/agent-2", "api.hanzo.ai", co2.ID, "idem-btc-1", PaymentIn{Type: "crypto", Network: "bitcoin", Token: "btc"})
	if res2.Status != 202 || res2.View == nil || res2.View.Next == nil {
		t.Fatalf("CompleteCheckout(btc) = status=%d view=%+v", res2.Status, res2.View)
	}
	n2 := res2.View.Next
	if n2.DepositAddress == "" || n2.Network != "bitcoin" || n2.Token != "btc" || n2.Status != "awaiting_payment" || n2.SpreadBps != 100 || n2.SpotRate != "50000.00000000" || n2.ExpectedAmount != "0.0020204" {
		t.Fatalf("unexpected BTC NextAction: %+v", n2)
	}
}
