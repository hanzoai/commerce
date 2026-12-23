package depositledger

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"hanzo.ai/commerce/billing/depositwatch"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/cryptopaymentintent"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment/processor"
	_ "hanzo.ai/commerce/payment/providers"
	"hanzo.ai/commerce/payment/routing"
	"hanzo.ai/commerce/secrets"
)

const (
	poolContractPrefix  = "pool:"
	pairDiscoverTimeout = 20 * time.Second
	poolWarmTimeout     = 30 * time.Second
)

// poolProcessorsFromAccounts configures any registered DepositPoolProcessor whose
// policy account is enabled and returns the active pool processors alongside the
// (chain, token) assets they accept deposits on. Core depositledger knows only the
// processor interfaces, never any concrete exchange or custody provider package.
func poolProcessorsFromAccounts(ctx context.Context, accounts []routing.Account) ([]processor.DepositPoolProcessor, []depositwatch.Asset) {
	var pools []processor.DepositPoolProcessor
	var assets []depositwatch.Asset

	for _, a := range accounts {
		if !a.On || strings.TrimSpace(a.SecretRef) == "" {
			continue
		}
		reg, err := processor.Global().Registered(processor.ProcessorType(a.Processor))
		if err != nil {
			continue
		}
		mp, okM := reg.(processor.ManagedAccountProcessor)
		dp, okD := reg.(processor.DepositPoolProcessor)
		if !okM || !okD {
			continue
		}
		if !mp.ConfigureAccount(ctx, a.Endpoint, a.SecretRef, secrets.String) {
			continue
		}

		// Use cached or static pairs synchronously so InstallRuntime/Apply never
		// blocks boot on live exchange HTTP calls; warmDepositPools refreshes
		// dynamic pair discovery asynchronously in the reconciler loop.
		pairs, ep := dp.WatchedPairs()
		if strings.TrimSpace(a.Endpoint) != "" {
			ep = strings.TrimSpace(a.Endpoint)
		}

		sp, hasSpread := dp.(processor.ConversionSpreadProvider)
		for _, p := range pairs {
			var terms depositwatch.Terms
			if hasSpread {
				terms.SlippageBps = int32(sp.SpreadBps(p.Token))
			}
			assets = append(assets, depositwatch.Asset{
				Chain:    p.Chain,
				Token:    p.Token,
				Contract: fmt.Sprintf("%s%s:%s:%s", poolContractPrefix, dp.Type(), p.Chain, p.Token),
				RPCURL:   ep,
				Terms:    terms,
			})
		}
		pools = append(pools, dp)
	}
	return pools, assets
}

func warmDepositPools(ctx context.Context, st *state) {
	if st == nil || len(st.pools) == 0 || ctx.Err() != nil || !st.poolsWarmed.CompareAndSwap(false, true) {
		return
	}
	for _, dp := range st.pools {
		if ctx.Err() != nil {
			return
		}
		var pairs []processor.CryptoAssetPair
		if dyn, ok := dp.(processor.DynamicWatchedPairsProcessor); ok {
			dctx, cancel := context.WithTimeout(ctx, pairDiscoverTimeout)
			pairs, _ = dyn.DiscoverWatchedPairs(dctx)
			cancel()
		}
		if len(pairs) == 0 {
			prefix := fmt.Sprintf("%s%s:", poolContractPrefix, dp.Type())
			for _, a := range st.assets {
				if strings.HasPrefix(a.Contract, prefix) {
					pairs = append(pairs, processor.CryptoAssetPair{Chain: a.Chain, Token: a.Token})
				}
			}
		}
		if len(pairs) == 0 {
			pairs, _ = dp.WatchedPairs()
		}
		wctx, cancel := context.WithTimeout(ctx, poolWarmTimeout)
		_ = dp.WarmPools(wctx, pairs)
		cancel()
	}
}

type poolWatchedPair struct {
	chain string
	token string
	items []depositwatch.Watched
}

func (s *Service) replenishPoolIfDue(ctx context.Context, dp processor.DepositPoolProcessor, force bool) {
	now := s.now()
	last := s.lastReplenishNano.Load()
	if !force && last != 0 && now.Sub(time.Unix(0, last)) < defaultPoolReplenishGap {
		return
	}
	if err := dp.ReplenishPools(ctx); err == nil {
		s.lastReplenishNano.Store(now.UnixNano())
	}
}

func (s *Service) syncPools(ctx context.Context, st *state) (int, error) {
	if s == nil || st == nil || len(st.pools) == 0 || s.store == nil {
		return 0, nil
	}
	allWatched, err := s.prefetchUnresolved(ctx, st)
	if err != nil {
		return 0, err
	}
	return s.syncPoolsWithWatched(ctx, st, allWatched)
}

func (s *Service) syncPoolsWithWatched(ctx context.Context, st *state, allWatched map[string][]depositwatch.Watched) (int, error) {
	if s == nil || st == nil || len(st.pools) == 0 || s.store == nil {
		return 0, nil
	}

	warmDepositPools(ctx, st)

	totalCredited := 0
	var errs []error
	for _, dp := range st.pools {
		byToken, err := s.collectPoolTokens(ctx, st, dp, allWatched)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if len(byToken) == 0 {
			continue
		}
		s.replenishPoolIfDue(ctx, dp, false)
		for token, pairs := range byToken {
			n, perr := s.syncPoolToken(ctx, dp, token, pairs, s.store)
			totalCredited += n
			if perr != nil {
				errs = append(errs, perr)
			}
		}
	}
	return totalCredited, errors.Join(errs...)
}

func (s *Service) collectPoolTokens(ctx context.Context, st *state, dp processor.DepositPoolProcessor, allWatched map[string][]depositwatch.Watched) (map[string][]poolWatchedPair, error) {
	byToken := make(map[string][]poolWatchedPair)
	seenPair := make(map[string]bool)
	contractPrefix := fmt.Sprintf("%s%s:", poolContractPrefix, dp.Type())

	for _, a := range st.assets {
		key := strings.ToLower(strings.TrimSpace(a.Chain)) + ":" + strings.ToLower(strings.TrimSpace(a.Token))
		if seenPair[key] {
			continue
		}
		seenPair[key] = true
		var watched []depositwatch.Watched
		if allWatched != nil {
			watched = allWatched[key]
		} else {
			var err error
			watched, err = s.store.Watched(ctx, a.Chain, a.Token)
			if err != nil {
				return nil, err
			}
		}
		var owned []depositwatch.Watched
		for _, w := range watched {
			if !isUnresolvedStatus(w.Status) {
				continue
			}
			if dp.OwnsWallet(w.Wallet) || strings.HasPrefix(a.Contract, contractPrefix) {
				owned = append(owned, w)
			}
		}
		if len(owned) > 0 {
			tok := strings.ToLower(strings.TrimSpace(a.Token))
			byToken[tok] = append(byToken[tok], poolWatchedPair{
				chain: a.Chain,
				token: a.Token,
				items: owned,
			})
		}
	}
	return byToken, nil
}

// syncPoolToken reconciles ONE (provider, token) coalesced work unit against
// its unresolved intents only. Zero-work fast path when pairs is empty.
func (s *Service) syncPoolToken(ctx context.Context, dp processor.DepositPoolProcessor, token string, pairs []poolWatchedPair, targetStore depositwatch.Store) (int, error) {
	if dp == nil || len(pairs) == 0 || targetStore == nil {
		return 0, nil
	}
	deposits, err := dp.ListInboundDeposits(ctx, "", token)
	if err != nil {
		return 0, fmt.Errorf("%s:%s: %w", dp.Type(), token, err)
	}
	if len(deposits) == 0 {
		return 0, nil
	}

	sp, hasSpread := dp.(processor.ConversionSpreadProvider)
	pricer, hasPricer := dp.(processor.SpotPricer)
	liquidator, hasLiquidator := dp.(processor.AutoLiquidator)

	creditedCount := 0
	var errs []error
	for _, pair := range pairs {
		reqConf := cryptopaymentintent.RequiredConfirmationsForChain(cryptopaymentintent.Chain(pair.chain))
		isStable := isDefaultStableToken(pair.token)
		spreadBps := 0
		if hasSpread {
			isStable = sp.IsStablecoin(pair.token)
			spreadBps = sp.SpreadBps(pair.token)
		} else if !isStable {
			spreadBps = 100
		}

		for _, w := range pair.items {
			if !isUnresolvedStatus(w.Status) {
				continue
			}
			for _, d := range deposits {
				if !strings.EqualFold(strings.TrimSpace(d.Address), strings.TrimSpace(w.Address)) {
					continue
				}
				if w.Tag != "" && d.Tag != "" && !strings.EqualFold(strings.TrimSpace(d.Tag), strings.TrimSpace(w.Tag)) {
					continue
				}
				if d.Timestamp > 0 && !w.CreatedAt.IsZero() && time.Unix(d.Timestamp, 0).Before(w.CreatedAt.Add(-10*time.Minute)) {
					continue
				}
				if w.Status == cryptopaymentintent.Succeeded && sameTxHash(w.TxHash, d.TxHash) {
					continue
				}
				if !d.Confirmed {
					_ = targetStore.Sight(ctx, depositwatch.Sighting{
						Org:           w.Org,
						IntentID:      w.IntentID,
						TxHash:        d.TxHash,
						Block:         uint64(d.Timestamp),
						Confirmations: 1,
					})
					continue
				}

				amountStr := strings.TrimSpace(d.Amount)
				var netCents int64
				var pegRate string
				if isStable {
					cents, perr := currency.USD.Parse(amountStr)
					if perr != nil || cents <= 0 {
						continue
					}
					netCents = int64(cents)
					pegRate = "1.00"
				} else {
					if !hasPricer {
						log.Warn("deposit pool %s: cannot price non-stablecoin %s without SpotPricer (ref=%s)", dp.Type(), pair.token, d.RefID)
						continue
					}
					spotMicroCents, serr := pricer.SpotPriceUSD(ctx, pair.token)
					if serr != nil || spotMicroCents <= 0 {
						log.Warn("deposit pool %s: spot price unavailable for %s (ref=%s): %v", dp.Type(), pair.token, d.RefID, serr)
						continue
					}
					units, decimals, uerr := parseDecimalUnits(amountStr)
					if uerr != nil {
						continue
					}
					cents, cerr := depositwatch.AmountCents(units, decimals, spotMicroCents, depositwatch.Terms{
						SlippageBps: int32(spreadBps),
					})
					if cerr != nil || cents <= 0 {
						continue
					}
					netCents = cents
					pegRate = depositwatch.RateString(spotMicroCents)
				}

				dedup := fmt.Sprintf("%s:%s:%s:%s", dp.Type(), pair.chain, d.RefID, d.TxHash)
				wrote, err := targetStore.Credit(ctx, depositwatch.Credit{
					DedupKey:      dedup,
					Provider:      string(dp.Type()),
					Org:           w.Org,
					Test:          w.Test,
					IntentID:      w.IntentID,
					Subject:       w.Subject,
					Chain:         pair.chain,
					Token:         pair.token,
					TxHash:        d.TxHash,
					Block:         uint64(d.Timestamp),
					Confirmations: reqConf,
					Units:         amountStr,
					AmountCents:   netCents,
					PegRate:       pegRate,
				})
				if err != nil {
					errs = append(errs, err)
					continue
				}
				if wrote {
					creditedCount++
					// After the customer credit is durably committed, auto-liquidate
					// settled non-stablecoins to USD on the exchange. Failures are
					// logged cleanly and never rollback or fail the customer credit.
					if !isStable && hasLiquidator {
						liqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
						res, lerr := liquidator.AutoLiquidateUSD(liqCtx, pair.token, amountStr, d.RefID)
						cancel()
						if lerr != nil {
							log.Warn("deposit pool auto-liquidate (%s %s %s ref=%s): %v",
								dp.Type(), pair.token, amountStr, d.RefID, lerr)
						} else if !res.Skipped {
							log.Info("deposit pool auto-liquidated (%s %s %s -> %s txid=%s ref=%s)",
								dp.Type(), pair.token, res.Volume, res.Pair, res.OrderID, d.RefID)
						}
					}
				}
			}
		}
	}
	return creditedCount, errors.Join(errs...)
}

func isDefaultStableToken(token string) bool {
	switch strings.ToLower(strings.TrimSpace(token)) {
	case "usdc", "usdt", "rlusd", "dai", "pyusd":
		return true
	default:
		return false
	}
}

// parseDecimalUnits converts a positive decimal coin amount string (e.g. "0.00170425",
// "25", "100.5") into an exact (baseUnits, decimals) pair with decimals >= 2 suitable
// for depositwatch.AmountCents.
func parseDecimalUnits(raw string) (*big.Int, int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, 0, fmt.Errorf("empty decimal amount")
	}
	if strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	if strings.HasPrefix(s, "-") {
		return nil, 0, fmt.Errorf("negative decimal amount %q", raw)
	}
	whole, frac, _ := strings.Cut(s, ".")
	if whole == "" {
		whole = "0"
	}
	decimals := len(frac)
	if decimals < 2 {
		frac += strings.Repeat("0", 2-decimals)
		decimals = 2
	}
	if decimals > 18 {
		frac = frac[:18]
		decimals = 18
	}
	units, ok := new(big.Int).SetString(whole+frac, 10)
	if !ok || units.Sign() <= 0 {
		return nil, 0, fmt.Errorf("invalid decimal amount %q", raw)
	}
	return units, decimals, nil
}
