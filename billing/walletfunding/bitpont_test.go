package walletfunding

import (
	"strings"
	"testing"
)

func TestNativeUSDCRoutes(t *testing.T) {
	for _, tc := range []struct {
		chain, contract, sell, origin, swap, bridge string
	}{
		{"base", "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913", "eth", "ethereum", "swap/base/eth/usdc/", "bridge/ethereum/usdc/base/usdc/"},
		{"solana", solanaUSDC, "sol", "base", "swap/sol/usdc/", "bridge/base/usdc/solana/usdc/"},
	} {
		got := BitpontUSDC(tc.chain, tc.contract)
		if len(got) != 2 {
			t.Fatalf("%s: got %d routes", tc.chain, len(got))
		}
		for _, route := range got {
			if route.DestinationChain != tc.chain || route.DestinationToken != "usdc" || route.Provider != "bitpont" {
				t.Errorf("unexpected destination or provider: %+v", route)
			}
		}
		const base = "https://www.bitpont.com/"
		if r := got[0]; r.Kind != "swap" || r.SourceChain != tc.chain || r.SourceToken != tc.sell || r.URL != base+tc.swap {
			t.Errorf("wrong swap: %+v", r)
		}
		if r := got[1]; r.Kind != "bridge" || r.SourceChain != tc.origin || r.SourceToken != "usdc" || r.URL != base+tc.bridge {
			t.Errorf("wrong bridge: %+v", r)
		}
	}
}

func TestUnknownUSDCDoesNotOfferFunding(t *testing.T) {
	for _, tc := range [][2]string{
		{"solana", strings.ToLower(solanaUSDC)}, {"solana", baseUSDC},
		{"base", "pool:usdc"}, {"base", ""}, {"base-sepolia", baseUSDC}, {"ethereum", baseUSDC},
	} {
		if got := BitpontUSDC(tc[0], tc[1]); len(got) != 0 {
			t.Errorf("unexpected funding for %v", tc)
		}
	}
}
