// Package walletfunding describes optional ways to acquire a deposit asset in
// the payer's own wallet. It never creates a deposit or initiates a payment.
package walletfunding

import "strings"

// Route opens a new quote, with no payer, amount or billing address attached.
// The destination is the asset a payer needs for a subsequent payment.
type Route struct {
	Provider         string `json:"provider"`
	Kind             string `json:"kind"`
	SourceChain      string `json:"sourceChain"`
	SourceToken      string `json:"sourceToken"`
	DestinationChain string `json:"destinationChain"`
	DestinationToken string `json:"destinationToken"`
	URL              string `json:"url"`
}

const (
	baseUSDC   = "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913"
	solanaUSDC = "EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v"
)

// BitpontUSDC only serves the native mainnet token. A configured test token,
// wrapped asset, or provider pool can have the same ticker.
func BitpontUSDC(chain, contract string) []Route {
	route := func(kind, fromChain, fromToken, url string) Route {
		return Route{
			Provider: "bitpont", Kind: kind, SourceChain: fromChain, SourceToken: fromToken,
			DestinationChain: chain, DestinationToken: "usdc", URL: url,
		}
	}
	switch {
	case chain == "base" && strings.EqualFold(contract, baseUSDC):
		return []Route{
			route("swap", "base", "eth", "https://www.bitpont.com/swap/base/eth/usdc/"),
			route("bridge", "ethereum", "usdc", "https://www.bitpont.com/bridge/ethereum/usdc/base/usdc/"),
		}
	case chain == "solana" && contract == solanaUSDC:
		return []Route{
			route("swap", "solana", "sol", "https://www.bitpont.com/swap/sol/usdc/"),
			route("bridge", "base", "usdc", "https://www.bitpont.com/bridge/base/usdc/solana/usdc/"),
		}
	default:
		return nil
	}
}
