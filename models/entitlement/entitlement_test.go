package entitlement

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/util/test/ae"
)

func TestMain(m *testing.M) {
	ctx := ae.NewContext()
	defer ctx.Close()
	code := m.Run()
	os.Exit(code)
}

// webhookOrg seeds an org for webhook tests
func webhookOrg(t *testing.T, ctx context.Context, name string, live bool) *organization.Organization {
	t.Helper()
	o := organization.New(datastore.New(ctx))
	o.Name = name
	if err := o.GetOrCreate("Name=", name); err != nil {
		t.Fatalf("seed org %q: %v", name, err)
	}
	o.Live = live
	o.MustUpdate()
	return o
}

func TestEntitlement_GrantIdempotent(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	// Seed org
	webhookOrg(t, ctx, "ent-grant", true)

	org := "ent-grant"
	user := "sub_123"
	plan := "founders-edition"
	order := "sq_order_abc"

	// First grant creates the row
	e1, created1, err := Grant(ctx, org, user, plan, order)
	if err != nil {
		t.Fatalf("first grant: %v", err)
	}
	if !created1 {
		t.Fatal("expected created=true on first grant")
	}
	if !e1.Active {
		t.Fatal("expected Active=true")
	}
	if e1.Org != org || e1.User != user || e1.Plan != plan || e1.Order != order {
		t.Fatalf("unexpected fields: %+v", e1)
	}

	// Second grant with same key is idempotent
	e2, created2, err := Grant(ctx, org, user, plan, order)
	if err != nil {
		t.Fatalf("second grant: %v", err)
	}
	if created2 {
		t.Fatal("expected created=false on duplicate grant")
	}
	if e2.Id() != e1.Id() {
		t.Fatal("expected same row returned")
	}
	if !e2.Active {
		t.Fatal("expected Active=true after idempotent grant")
	}

	// Third grant reactivates if revoked
	e2.Active = false
	e2.RevokedAt = time.Now().UTC().Format(time.RFC3339)
	e2.MustUpdate()

	e3, created3, err := Grant(ctx, org, user, plan, order)
	if err != nil {
		t.Fatalf("third grant: %v", err)
	}
	if created3 {
		t.Fatal("expected created=false on reactivation")
	}
	if !e3.Active {
		t.Fatal("expected Active=true after reactivation")
	}
	if e3.RevokedAt != "" {
		t.Fatal("expected RevokedAt cleared on reactivation")
	}
}

func TestEntitlement_RevokeFullRefund(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	webhookOrg(t, ctx, "ent-revoke", true)

	org := "ent-revoke"
	user := "sub_456"
	plan := "founders-edition"
	order := "sq_order_xyz"

	// Grant first
	if _, _, err := Grant(ctx, org, user, plan, order); err != nil {
		t.Fatalf("grant: %v", err)
	}

	// Verify active
	active, err := IsActive(ctx, org, user, plan)
	if err != nil || !active {
		t.Fatalf("expected active before revoke: active=%v err=%v", active, err)
	}

	// Revoke on completed full refund
	e, err := Revoke(ctx, org, user, order)
	if err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if e.Active {
		t.Fatal("expected Active=false after revoke")
	}
	if e.RevokedAt == "" {
		t.Fatal("expected RevokedAt set")
	}

	// Verify inactive
	active, err = IsActive(ctx, org, user, plan)
	if err != nil || active {
		t.Fatalf("expected inactive after revoke: active=%v err=%v", active, err)
	}

	// Revoke again is idempotent
	e2, err := Revoke(ctx, org, user, order)
	if err != nil {
		t.Fatalf("second revoke: %v", err)
	}
	if e2.Id() != e.Id() {
		t.Fatal("expected same row")
	}
	if e2.Active {
		t.Fatal("expected still inactive")
	}
}

func TestEntitlement_RevokeByOrder(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	webhookOrg(t, ctx, "ent-revoke-order", true)

	org := "ent-revoke-order"
	user := "sub_789"
	order := "sq_order_multi"

	// Grant two plans from same order
	for _, plan := range []string{"founders-edition", "some-other-plan"} {
		if _, _, err := Grant(ctx, org, user, plan, order); err != nil {
			t.Fatalf("grant %s: %v", plan, err)
		}
	}

	// Revoke by order
	count, err := RevokeByOrder(ctx, order)
	if err != nil {
		t.Fatalf("revoke by order: %v", err)
	}
	if count != 2 {
		t.Fatalf("expected 2 revoked, got %d", count)
	}

	// Both should be inactive
	for _, plan := range []string{"founders-edition", "some-other-plan"} {
		active, err := IsActive(ctx, org, user, plan)
		if err != nil || active {
			t.Fatalf("expected inactive after RevokeByOrder %s: active=%v err=%v", plan, active, err)
		}
	}
}

func TestEntitlement_FindByOrder(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	webhookOrg(t, ctx, "ent-find", true)

	org := "ent-find"
	user := "sub_find"
	order := "sq_order_find"

	for _, plan := range []string{"founders-edition", "plan-a", "plan-b"} {
		if _, _, err := Grant(ctx, org, user, plan, order); err != nil {
			t.Fatalf("grant %s: %v", plan, err)
		}
	}

	rows, err := FindByOrder(ctx, order)
	if err != nil {
		t.Fatalf("find by order: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("expected 3 rows, got %d", len(rows))
	}
	for _, r := range rows {
		if r.Order != order || r.User != user || r.Org != org {
			t.Fatalf("unexpected row: %+v", r)
		}
	}
}

func TestEntitlement_HasFoundersEdition(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	webhookOrg(t, ctx, "ent-has-fe", true)

	org := "ent-has-fe"
	user := "sub_hasfe"

	// Not granted yet
	has, err := HasFoundersEdition(ctx, org, user)
	if err != nil || has {
		t.Fatalf("expected false before grant: has=%v err=%v", has, err)
	}

	// Grant
	if _, _, err := Grant(ctx, org, user, "founders-edition", "sq_order_fe"); err != nil {
		t.Fatalf("grant: %v", err)
	}

	has, err = HasFoundersEdition(ctx, org, user)
	if err != nil || !has {
		t.Fatalf("expected true after grant: has=%v err=%v", has, err)
	}
}
