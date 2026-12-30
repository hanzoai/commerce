// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
)

// The documented install is the one that happens.
func TestTheInstallNamesEveryTopic(t *testing.T) {
	doc, err := os.ReadFile("doc.go")
	if err != nil {
		t.Fatal(err)
	}
	named := strings.Fields(string(doc))
	for _, topic := range shopify.Topics {
		if !slices.Contains(named, topic) {
			t.Errorf("%s is subscribed and not in the install", topic)
		}
	}
}

// Two servers on one database: one of them imports, the other stands aside.
func TestOneImportAtATimeAcrossServers(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	history(e, 3)
	e.shop.BulkPolls = 1
	ctx := context.Background()

	started, release := make(chan struct{}), make(chan struct{})
	first := shopify.NewDriver(e.net.Client())
	var once sync.Once
	first.Sleep = func(time.Duration) {
		once.Do(func() {
			close(started)
			<-release
		})
	}
	a, b := hub.NewEngine(), hub.NewEngine()
	a.RegisterDriver(first)
	b.RegisterDriver(shopify.NewDriver(e.net.Client()))

	done := make(chan error)
	go func() {
		_, err := a.ReconcileSource(ctx, roOrg, e.src.SourceId)
		done <- err
	}()
	<-started // a is now waiting on Shopify, holding the lease
	if _, err := b.ReconcileSource(ctx, roOrg, e.src.SourceId); !errors.Is(err, hub.ErrReconciling) {
		t.Fatalf("a second server ran alongside: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := e.shop.Count("bulkOperationRunQuery"); got != 2 {
		t.Fatalf("bulk operations = %d, want one for customers and one for orders", got)
	}
	// Let go, the other server takes it.
	if _, err := b.ReconcileSource(ctx, roOrg, e.src.SourceId); err != nil {
		t.Fatalf("after release: %v", err)
	}
}
