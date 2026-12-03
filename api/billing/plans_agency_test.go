package billing

import (
	"testing"

	"github.com/hanzoai/commerce/models/plan"
	"github.com/hanzoai/commerce/util/test/ae"
)

func TestAgencyStarterAndBuild_SeededIntoExistingAuthorityWithoutMutatingExisting(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	db := plan.AuthorityDB(ctx)
	var preAgency []*plan.Plan
	for _, r := range SeedRows() {
		if r.Slug == "agency-starter" || r.Slug == "agency-build" {
			continue
		}
		preAgency = append(preAgency, r)
	}
	if _, _, err := plan.Seed(db, preAgency); err != nil {
		t.Fatalf("pre-seed: %v", err)
	}

	// Simulate admin-edited advisory & dedicated prices that must never be mutated.
	adv := plan.New(db)
	if ok, err := adv.Query().Filter("Slug=", "advisory").Get(); err != nil || !ok {
		t.Fatalf("load advisory: ok=%v err=%v", ok, err)
	}
	adv.Name, adv.AdminEdited = "Agency", true
	if err := adv.Update(); err != nil {
		t.Fatalf("update advisory: %v", err)
	}

	created, _, err := SeedPlans(ctx)
	if err != nil {
		t.Fatalf("SeedPlans on existing authority: %v", err)
	}
	if created != 2 {
		t.Fatalf("created = %d, want 2 (agency-starter + agency-build)", created)
	}

	plans, err := ReadPlans(ctx, "pay.hanzo.ai", "agency", nil)
	if err != nil {
		t.Fatalf("ReadPlans: %v", err)
	}
	got := map[string]PlanView{}
	for _, p := range plans {
		got[p.Slug] = p
	}
	for slug, want := range map[string]struct {
		name  string
		price int64
	}{
		"agency-starter": {"Agency Starter", 99500},
		"agency-build":   {"Agency Build", 149500},
		"advisory":       {"Agency", 499900},
		"dedicated":      {"Dedicated Team", 999900},
	} {
		p, ok := got[slug]
		if !ok {
			t.Fatalf("missing plan %q in ReadPlans", slug)
		}
		if p.Name != want.name || p.Price != want.price || p.Interval != "month" {
			t.Errorf("%s = (%q, %d, %q), want (%q, %d, month)", slug, p.Name, p.Price, p.Interval, want.name, want.price)
		}
	}

	// Re-running SeedPlans is idempotent.
	created2, _, err := SeedPlans(ctx)
	if err != nil || created2 != 0 {
		t.Fatalf("second SeedPlans: created=%d err=%v, want 0", created2, err)
	}

	// Archiving agency-starter must not be resurrected on subsequent boot.
	row := plan.New(db)
	if ok, err := row.Query().Filter("Slug=", "agency-starter").Get(); err != nil || !ok {
		t.Fatalf("load agency-starter: ok=%v err=%v", ok, err)
	}
	row.Status = plan.StatusArchived
	if err := row.Update(); err != nil {
		t.Fatalf("archive agency-starter: %v", err)
	}
	created3, _, err := SeedPlans(ctx)
	if err != nil || created3 != 0 {
		t.Fatalf("third SeedPlans after archive: created=%d err=%v, want 0", created3, err)
	}
	row2 := plan.New(db)
	if ok, err := row2.Query().Filter("Slug=", "agency-starter").Get(); err != nil || !ok || row2.Status != plan.StatusArchived {
		t.Fatalf("archived agency-starter must stay archived: ok=%v status=%q err=%v", ok, row2.Status, err)
	}
}
