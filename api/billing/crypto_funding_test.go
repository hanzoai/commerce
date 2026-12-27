package billing

import (
	"encoding/json"
	"testing"

	"hanzo.ai/commerce/billing/depositwatch"
)

func TestBitpontFundingRequiresAnOfferedAndWatchedPair(t *testing.T) {
	base := CryptoAsset{Chain: "base", Token: "usdc", Stablecoin: true}
	watched := []depositwatch.Asset{{
		Chain: "Base", Token: "USDC", Contract: "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913",
	}}
	if got := bitpontFunding([]CryptoAsset{base}, watched); len(got) != 2 {
		t.Fatalf("want two routes, got %v", got)
	}
	for _, assets := range [][]CryptoAsset{
		nil,
		{{Chain: "base", Token: "usdt", Stablecoin: true}},
		{{Chain: "solana", Token: "usdc", Stablecoin: true}},
	} {
		if got := bitpontFunding(assets, watched); len(got) > 0 {
			t.Fatalf("unexpected routes for %v", assets)
		}
	}
	if got := bitpontFunding([]CryptoAsset{base}, nil); len(got) > 0 {
		t.Fatal("no watcher should mean no funding suggestions")
	}
}

func TestWalletFundingAbsentByDefault(t *testing.T) {
	data, err := json.Marshal(CryptoOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["walletFunding"]; ok {
		t.Fatal("unexpected walletFunding key on the default menu")
	}
}
