package depositledger

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hanzoai/commerce/billing/depositwatch"
	"github.com/hanzoai/commerce/models/cryptopaymentintent"
	"github.com/hanzoai/commerce/payment/processor"
	"github.com/hanzoai/commerce/payment/routing"
)

type isoReader struct {
	err   error
	delay time.Duration
}

func (r *isoReader) BlockNumber(ctx context.Context) (uint64, error) {
	if r.delay > 0 {
		select {
		case <-time.After(r.delay):
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	return 0, r.err
}
func (r *isoReader) TransfersTo(context.Context, []string, uint64, uint64) ([]depositwatch.Transfer, error) {
	return nil, r.err
}
func (r *isoReader) Decimals(context.Context) (int, error) { return 6, nil }
func (r *isoReader) Symbol(context.Context) (string, error) {
	return "USDC", nil
}

type isoPool struct {
	processor.DepositPoolProcessor
	depositsByToken map[string][]processor.InboundDeposit
	errByToken      map[string]error
	listCalls       atomic.Int32
}

func (p *isoPool) Type() processor.ProcessorType    { return processor.Kraken }
func (p *isoPool) IsAvailable(context.Context) bool { return true }
func (p *isoPool) WatchedPairs() ([]processor.CryptoAssetPair, string) {
	return []processor.CryptoAssetPair{
		{Chain: "base", Token: "usdc"},
		{Chain: "tron", Token: "trx"},
	}, "https://api.kraken.com"
}
func (p *isoPool) OwnsWallet(walletID string) bool {
	return strings.HasPrefix(walletID, "kraken:")
}
func (p *isoPool) WarmPools(context.Context, []processor.CryptoAssetPair) error { return nil }
func (p *isoPool) ReplenishPools(context.Context) error                         { return nil }
func (p *isoPool) RetireAddress(context.Context, string, string, string) error  { return nil }
func (p *isoPool) CachedMinimumCents(string, string) int64                      { return 0 }
func (p *isoPool) ListInboundDeposits(_ context.Context, _, token string) ([]processor.InboundDeposit, error) {
	p.listCalls.Add(1)
	if err := p.errByToken[token]; err != nil {
		return nil, err
	}
	return p.depositsByToken[token], nil
}

type isoStore struct {
	watched map[string][]depositwatch.Watched
	credits []depositwatch.Credit
}

func (s *isoStore) Watched(_ context.Context, chain, token string) ([]depositwatch.Watched, error) {
	return s.watched[chain+":"+token], nil
}
func (s *isoStore) Sight(context.Context, depositwatch.Sighting) error                  { return nil }
func (s *isoStore) Unsight(context.Context, depositwatch.Sighting) error                { return nil }
func (s *isoStore) RecordUnattributed(context.Context, depositwatch.Unattributed) error { return nil }
func (s *isoStore) Credit(_ context.Context, c depositwatch.Credit) (bool, error) {
	s.credits = append(s.credits, c)
	return true, nil
}

type isoCursor struct{}

func (isoCursor) Last(context.Context, string) (uint64, error) { return 100, nil }
func (isoCursor) Save(context.Context, string, uint64) error   { return nil }

func TestApplyEnvRPCOverrides(t *testing.T) {
	t.Setenv("CRYPTO_DEPOSIT_RPC_BASE", "https://base-rpc.publicnode.com")
	t.Setenv("CRYPTO_DEPOSIT_RPC_ETHEREUM", "https://ethereum-rpc.publicnode.com")

	in := []routing.Account{
		{Processor: "mpc", ID: "base-usdc", On: true, Network: "base", Asset: "usdc", Endpoint: "https://mainnet.base.org"},
		{Processor: "mpc", ID: "eth-usdc", On: true, Network: "ethereum", Asset: "usdc", Endpoint: "https://eth.drpc.org"},
		{Processor: "mpc", ID: "sol-usdc", On: true, Network: "solana", Asset: "usdc", Endpoint: "https://solana-rpc.publicnode.com"},
	}

	got := applyEnvRPCOverrides(in)
	if got[0].Endpoint != "https://base-rpc.publicnode.com" {
		t.Fatalf("base endpoint = %q, want publicnode override", got[0].Endpoint)
	}
	if got[1].Endpoint != "https://ethereum-rpc.publicnode.com" {
		t.Fatalf("ethereum endpoint = %q, want publicnode override", got[1].Endpoint)
	}
	if got[2].Endpoint != "https://solana-rpc.publicnode.com" {
		t.Fatalf("solana endpoint = %q, want unchanged", got[2].Endpoint)
	}
	if in[0].Endpoint != "https://mainnet.base.org" {
		t.Fatal("applyEnvRPCOverrides mutated caller slice")
	}
}

func TestSyncOnce_PoolSyncIsolatedFromBrokenRPCAndTokenErrors(t *testing.T) {
	pool := &isoPool{
		errByToken: map[string]error{"trx": errors.New("kraken temporary error on trx")},
		depositsByToken: map[string][]processor.InboundDeposit{
			"usdc": {{
				RefID:     "ref-1",
				TxHash:    "0xabc",
				Address:   "0x73620912b0d78dff6c79cd4efd92bb037cb6e773",
				Amount:    "250.00",
				Confirmed: true,
				Timestamp: time.Now().Unix(),
			}},
		},
	}

	store := &isoStore{
		watched: map[string][]depositwatch.Watched{
			"base:usdc": {{
				Org:       "hanzo",
				IntentID:  "QkJu6VmAXYOT8",
				Subject:   "hanzo",
				Address:   "0x73620912b0d78dff6c79cd4efd92bb037cb6e773",
				Wallet:    "kraken:base:usdc:0x73620912b0d78dff6c79cd4efd92bb037cb6e773",
				Status:    cryptopaymentintent.Pending,
				CreatedAt: time.Now().Add(-5 * time.Minute),
			}},
			"tron:trx": {{
				Org:       "alifarajii98",
				IntentID:  "jYQcjqvyw79SP",
				Subject:   "alifarajii98",
				Address:   "TQochPi5rXxoM7bgcM4wm57pEGxeSWhETC",
				Wallet:    "kraken:tron:trx:TQochPi5rXxoM7bgcM4wm57pEGxeSWhETC",
				Status:    cryptopaymentintent.Pending,
				CreatedAt: time.Now().Add(-5 * time.Minute),
			}},
		},
	}

	brokenRPC := &isoReader{err: errors.New("husdindex: rpc eth_getLogs error -32011: request limit reached"), delay: 100 * time.Millisecond}
	asset := depositwatch.Asset{Chain: "base", Token: "usdc", Contract: "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913", RPCURL: "https://mainnet.base.org"}
	w := depositwatch.New([]depositwatch.Bound{{Asset: asset, Reader: brokenRPC}}, store, isoCursor{})

	svc := &Service{store: store, cursor: isoCursor{}}
	svc.st.Store(&state{
		assets: []depositwatch.Asset{
			asset,
			{Chain: "tron", Token: "trx", Contract: "pool:kraken:tron:trx"},
		},
		watcher: w,
		pools:   []processor.DepositPoolProcessor{pool},
	})

	n, err := svc.SyncOnce(context.Background())
	if err == nil {
		t.Fatal("expected joined error from broken RPC + failing trx token")
	}
	if !strings.Contains(err.Error(), "-32011") || !strings.Contains(err.Error(), "trx") {
		t.Fatalf("expected both RPC error and token error in joined err, got: %v", err)
	}
	if n != 1 || len(store.credits) != 1 {
		t.Fatalf("expected 1 usdc deposit credited despite broken RPC and trx error, got n=%d credits=%d", n, len(store.credits))
	}
	if store.credits[0].AmountCents != 25000 || store.credits[0].IntentID != "QkJu6VmAXYOT8" {
		t.Fatalf("unexpected credit: %+v", store.credits[0])
	}
}
