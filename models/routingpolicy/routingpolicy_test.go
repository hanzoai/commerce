package routingpolicy

import (
	"context"
	"testing"
	"time"

	"hanzo.ai/commerce/util/test/ae"
)

func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx := ae.NewContext()
	t.Cleanup(ctx.Close)
	return ctx
}

func TestRecentDropsExpiredDecisionsWithoutPanic(t *testing.T) {
	ctx := testCtx(t)
	d := db(ctx)

	old := new(Decision)
	old.Init(d)
	old.SetId("expired-1")
	old.Org, old.Processor, old.Country, old.Reason, old.Version = "acme", "square", "US", "country", 1
	old.CreatedAt = time.Now().Add(-15 * 24 * time.Hour)
	if err := old.Put(); err != nil {
		t.Fatalf("put old decision: %v", err)
	}

	if err := Record(ctx, "acme", "square", "US", "country", 2); err != nil {
		t.Fatalf("record fresh decision: %v", err)
	}

	got, err := Recent(ctx, 10)
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	if len(got) != 1 || got[0].Version != 2 {
		t.Fatalf("want 1 fresh decision (v2), got %d: %+v", len(got), got)
	}

	// Second read confirms the expired row was actually deleted from storage.
	got2, err := Recent(ctx, 10)
	if err != nil {
		t.Fatalf("Recent second call: %v", err)
	}
	if len(got2) != 1 {
		t.Fatalf("want 1 decision after prune, got %d", len(got2))
	}
}

func TestForgetOrgDeletesPlacementsWithoutPanic(t *testing.T) {
	ctx := testCtx(t)

	if err := Place(ctx, "acme", "alice", "square"); err != nil {
		t.Fatalf("place alice: %v", err)
	}
	if err := Place(ctx, "acme", "bob", "square"); err != nil {
		t.Fatalf("place bob: %v", err)
	}
	if err := Place(ctx, "other", "carol", "square"); err != nil {
		t.Fatalf("place carol: %v", err)
	}

	n, err := ForgetOrg(ctx, "acme")
	if err != nil {
		t.Fatalf("ForgetOrg: %v", err)
	}
	if n != 2 {
		t.Fatalf("want 2 forgotten placements, got %d", n)
	}
	if _, found, err := Assigned(ctx, "acme", "alice"); err != nil || found {
		t.Fatalf("alice should be forgotten: found=%v err=%v", found, err)
	}
	if _, found, err := Assigned(ctx, "other", "carol"); err != nil || !found {
		t.Fatalf("other org placement must remain: found=%v err=%v", found, err)
	}
}
