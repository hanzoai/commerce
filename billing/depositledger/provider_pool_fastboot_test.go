package depositledger

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"hanzo.ai/commerce/billing/depositwatch"
	"hanzo.ai/commerce/payment/processor"
)

type blockingWarmPool struct {
	isoPool
	discoverStarted chan struct{}
	discoverCalls   atomic.Int32
	warmStarted     chan struct{}
	warmCalls       atomic.Int32
	release         chan struct{}
	seenPairs       []processor.CryptoAssetPair
}

func (p *blockingWarmPool) DiscoverWatchedPairs(ctx context.Context) ([]processor.CryptoAssetPair, string) {
	p.discoverCalls.Add(1)
	if p.discoverStarted != nil {
		select {
		case <-p.discoverStarted:
		default:
			close(p.discoverStarted)
		}
	}
	if p.release != nil {
		select {
		case <-p.release:
		case <-ctx.Done():
			return nil, ""
		}
	}
	return []processor.CryptoAssetPair{{Chain: "solana", Token: "usdc"}}, "https://api.kraken.com"
}

func (p *blockingWarmPool) WarmPools(ctx context.Context, pairs []processor.CryptoAssetPair) error {
	p.warmCalls.Add(1)
	p.seenPairs = append([]processor.CryptoAssetPair(nil), pairs...)
	if p.warmStarted != nil {
		select {
		case <-p.warmStarted:
		default:
			close(p.warmStarted)
		}
	}
	if p.release != nil {
		select {
		case <-p.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func TestHydrateDoesNotBlockOnWarmDepositPools(t *testing.T) {
	pool := &blockingWarmPool{
		discoverStarted: make(chan struct{}),
		warmStarted:     make(chan struct{}),
		release:         make(chan struct{}),
	}
	svc := &Service{
		store:    &isoStore{watched: map[string][]depositwatch.Watched{}},
		cursor:   isoCursor{},
		interval: time.Hour,
		reconCfg: reconcilerConfig{maxWorkers: 1, safetyNetInterval: time.Hour},
	}
	st := &state{
		pools:      []processor.DepositPoolProcessor{pool},
		poolByType: map[string]processor.DepositPoolProcessor{string(processor.Kraken): pool},
	}
	svc.st.Store(st)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		svc.hydrate(ctx, st, true)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		cancel()
		close(pool.release)
		t.Fatal("hydrate blocked on warmDepositPools")
	}

	select {
	case <-pool.discoverStarted:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("expected async warmDepositPools to invoke DiscoverWatchedPairs")
	}

	cancel()
	svc.warmWG.Wait()
}

func TestWarmDepositPoolsDiscoversPairsAndSkipsCanceled(t *testing.T) {
	pool := &blockingWarmPool{}
	st := &state{
		pools:      []processor.DepositPoolProcessor{pool},
		poolByType: map[string]processor.DepositPoolProcessor{string(processor.Kraken): pool},
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	warmDepositPools(canceledCtx, st)
	if pool.discoverCalls.Load() != 0 || pool.warmCalls.Load() != 0 || st.poolsWarmed.Load() {
		t.Fatalf("canceled warm mutated state: discover=%d warm=%d warmed=%v",
			pool.discoverCalls.Load(), pool.warmCalls.Load(), st.poolsWarmed.Load())
	}

	warmDepositPools(context.Background(), st)
	if pool.discoverCalls.Load() != 1 || pool.warmCalls.Load() != 1 {
		t.Fatalf("want 1 discover and 1 warm, got %d/%d", pool.discoverCalls.Load(), pool.warmCalls.Load())
	}
	if len(pool.seenPairs) != 1 || pool.seenPairs[0].Chain != "solana" || pool.seenPairs[0].Token != "usdc" {
		t.Fatalf("unexpected pairs passed to WarmPools: %+v", pool.seenPairs)
	}
}
