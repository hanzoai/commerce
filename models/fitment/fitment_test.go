package fitment

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/util/nscontext"
	"github.com/hanzoai/commerce/util/test/ae"
	"github.com/hanzoai/commerce/util/val"
)

// dbFor builds the datastore from a namespaced CONTEXT, as production does.
func dbFor(ns string) *datastore.Datastore {
	return datastore.New(nscontext.WithNamespace(context.Background(), ns))
}

const vehicleID = "examplar.series-3.g80.saloon.sport.m-sport.eu"

func verifiedInput(product string) Input {
	return Input{
		ProductId: product, VehicleId: vehicleID, Verdict: Verified, Note: "supplier table",
		Evidence: []Evidence{{Kind: SupplierSpec, Source: "https://supplier.example/spec/" + product, Note: "table 4"}},
	}
}

func TestRecordGetRoundTripKeepsLineage(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	db := dbFor("fit-rt")

	f, err := Record(db, verifiedInput("prod1"), "alice", now)
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if f.Id() != "prod1:*:"+vehicleID {
		t.Fatalf("Id = %q", f.Id())
	}
	got, err := Get(db, f.Id())
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Verdict != Verified || got.RecordedBy != "alice" || got.VariantId != "" {
		t.Fatalf("row = %+v", got)
	}
	if len(got.Evidence) != 1 || got.Evidence[0].Seq != 1 || got.Evidence[0].Kind != SupplierSpec ||
		got.Evidence[0].RecordedBy != "alice" || !got.Evidence[0].RecordedAt.Equal(now) ||
		got.Evidence[0].Source != "https://supplier.example/spec/prod1" {
		t.Fatalf("evidence = %+v", got.Evidence)
	}
	if len(got.Revisions) != 1 || got.Revisions[0].Verdict != Verified || got.Revisions[0].Note != "supplier table" {
		t.Fatalf("revisions = %+v", got.Revisions)
	}
}

func TestRecordRefusesWhatTheRulesRefuseAndStoresNothing(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	db := dbFor("fit-refuse")

	for name, in := range map[string]Input{
		"verified without evidence":   {ProductId: "p", VehicleId: vehicleID, Verdict: Verified},
		"conditional w/o condition":   {ProductId: "p", VehicleId: vehicleID, Verdict: Conditional},
		"bad verdict":                 {ProductId: "p", VehicleId: vehicleID, Verdict: "fits"},
		"no vehicle":                  {ProductId: "p", Verdict: Unknown},
		"evidence of an unknown kind": {ProductId: "p", VehicleId: vehicleID, Verdict: Unknown, Evidence: []Evidence{{Kind: "gossip", Source: "x"}}},
	} {
		if _, err := Record(db, in, "alice", now); err == nil {
			t.Errorf("%s: accepted", name)
		} else if _, ok := err.(*val.Error); !ok {
			t.Errorf("%s: err = %v (%T), want *val.Error", name, err, err)
		}
	}
	if rows, _ := ForProduct(db, "p"); len(rows) != 0 {
		t.Fatalf("%d rows stored after refused records", len(rows))
	}
}

func TestRecordTwiceIsExistsAndLeavesTheFirstAlone(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	db := dbFor("fit-twice")

	if _, err := Record(db, verifiedInput("prod1"), "alice", now); err != nil {
		t.Fatal(err)
	}
	again := Input{ProductId: "prod1", VehicleId: vehicleID, Verdict: Unknown}
	if _, err := Record(db, again, "mallory", now); !errors.Is(err, ErrExists) {
		t.Fatalf("second Record = %v, want ErrExists", err)
	}
	f, _ := Get(db, ID("prod1", "", vehicleID))
	if f.Verdict != Verified || f.RecordedBy != "alice" || len(f.Evidence) != 1 {
		t.Fatalf("first record disturbed: %+v", f)
	}
}

// Adding evidence appends: what was recorded before is still there, unchanged,
// in the same place, after a reload from the store.
func TestAddEvidenceIsAppendOnlyAcrossReloads(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	db := dbFor("fit-append")

	f, err := Record(db, verifiedInput("prod1"), "alice", now)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := Get(db, f.Id())

	after, err := AddEvidence(db, f.Id(), Evidence{Kind: TestFitPhoto, Source: "photos/fit-001.jpg", Note: "flush at the wheel arch", Seq: 1, RecordedBy: "mallory"}, "bob", now.Add(time.Hour))
	if err != nil {
		t.Fatalf("AddEvidence: %v", err)
	}
	if len(after.Evidence) != 2 {
		t.Fatalf("evidence = %+v, want 2 items", after.Evidence)
	}

	reloaded, _ := Get(db, f.Id())
	if len(reloaded.Evidence) != 2 {
		t.Fatalf("reloaded evidence = %+v", reloaded.Evidence)
	}
	if !reflect.DeepEqual(reloaded.Evidence[0], before.Evidence[0]) {
		t.Fatalf("the first evidence item changed:\n was %+v\n now %+v", before.Evidence[0], reloaded.Evidence[0])
	}
	second := reloaded.Evidence[1]
	if second.Seq != 2 || second.RecordedBy != "bob" || second.Kind != TestFitPhoto {
		t.Fatalf("second item = %+v (seq and recorder are the server's, not the body's)", second)
	}
	if reloaded.Verdict != Verified || len(reloaded.Revisions) != 1 {
		t.Fatalf("adding evidence touched the verdict: %+v", reloaded)
	}
}

func TestAddEvidenceRefusesABadItem(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	db := dbFor("fit-badev")

	f, _ := Record(db, verifiedInput("prod1"), "alice", now)
	if _, err := AddEvidence(db, f.Id(), Evidence{Kind: "gossip", Source: "x"}, "bob", now); err == nil {
		t.Fatalf("evidence of an unknown kind accepted")
	}
	if _, err := AddEvidence(db, f.Id(), Evidence{Kind: TestFitPhoto}, "bob", now); err == nil {
		t.Fatalf("evidence with no source accepted")
	}
	if _, err := AddEvidence(db, "nope:*:x", Evidence{Kind: TestFitPhoto, Source: "x"}, "bob", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("evidence on a missing fitment = %v, want ErrNotFound", err)
	}
	if got, _ := Get(db, f.Id()); len(got.Evidence) != 1 {
		t.Fatalf("a refused item was stored: %+v", got.Evidence)
	}
}

// Two writers adding evidence to one fitment at once both land: neither's item
// replaces the other's, and the numbering has no gaps or repeats.
func TestConcurrentEvidenceAllLands(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	db := dbFor("fit-conc")

	f, err := Record(db, verifiedInput("prod1"), "alice", now)
	if err != nil {
		t.Fatal(err)
	}
	// Id() lazily writes the model's key, so read it once here: the writers share
	// the id, never the model.
	id := f.Id()
	const n = 8
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e := Evidence{Kind: CustomerConfirmedInstall, Source: "order-" + string(rune('A'+i))}
			if _, err := AddEvidence(db, id, e, "bob", now); err != nil {
				t.Errorf("AddEvidence %d: %v", i, err)
			}
		}()
	}
	wg.Wait()

	got, _ := Get(db, id)
	if len(got.Evidence) != n+1 {
		t.Fatalf("%d evidence items, want %d", len(got.Evidence), n+1)
	}
	seen := map[string]bool{}
	for i, e := range got.Evidence {
		if e.Seq != i+1 {
			t.Fatalf("item %d has seq %d", i, e.Seq)
		}
		seen[e.Source] = true
	}
	if len(seen) != n+1 {
		t.Fatalf("sources = %v, want %d distinct", seen, n+1)
	}
	if got.Evidence[0].Kind != SupplierSpec {
		t.Fatalf("the original evidence was displaced: %+v", got.Evidence[0])
	}
}

func TestAssessRecordsARevisionAndKeepsTheHistory(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	db := dbFor("fit-assess")

	f, _ := Record(db, verifiedInput("prod1"), "alice", now)
	got, err := Assess(db, f.Id(), Conditional, "only with parking-sensor cutouts", "customer fit report", "bob", now.Add(time.Hour))
	if err != nil {
		t.Fatalf("Assess: %v", err)
	}
	if got.Verdict != Conditional || got.Conditions != "only with parking-sensor cutouts" {
		t.Fatalf("verdict = %s %q", got.Verdict, got.Conditions)
	}
	reloaded, _ := Get(db, f.Id())
	if len(reloaded.Revisions) != 2 || reloaded.Revisions[0].Verdict != Verified || reloaded.Revisions[0].RecordedBy != "alice" ||
		reloaded.Revisions[1].Verdict != Conditional || reloaded.Revisions[1].RecordedBy != "bob" {
		t.Fatalf("revisions = %+v", reloaded.Revisions)
	}
	if len(reloaded.Evidence) != 1 {
		t.Fatalf("assessing touched the evidence: %+v", reloaded.Evidence)
	}
}

func TestAssessIsCheckedAgainstTheEvidenceHeld(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	db := dbFor("fit-assess-ev")

	f, err := Record(db, Input{ProductId: "prod1", VehicleId: vehicleID, Verdict: Unknown,
		Evidence: []Evidence{{Kind: CustomerReport, Source: "ticket-77"}}}, "alice", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Assess(db, f.Id(), Verified, "", "", "bob", now); err == nil {
		t.Fatalf("verified on a customer report alone accepted")
	}
	if _, err := AddEvidence(db, f.Id(), Evidence{Kind: OEMPartMatch, Source: "OEM 51118069383"}, "bob", now); err != nil {
		t.Fatal(err)
	}
	got, err := Assess(db, f.Id(), Verified, "", "", "bob", now)
	if err != nil || got.Verdict != Verified {
		t.Fatalf("verified with an oem match: %v %+v", err, got)
	}
	if _, err := Assess(db, f.Id(), "fits", "", "", "bob", now); err == nil {
		t.Fatalf("a made-up verdict accepted")
	}
	if got, _ := Get(db, f.Id()); got.Verdict != Verified || len(got.Revisions) != 2 {
		t.Fatalf("a refused assessment was stored: %+v", got.Revisions)
	}
}

func TestEligibleForReadsOnlyThisVehiclesFitmentInOrder(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	db := dbFor("fit-eligible")

	other := "examplar.series-3.f30"
	mustRecord := func(in Input) {
		t.Helper()
		if _, err := Record(db, in, "alice", now); err != nil {
			t.Fatalf("Record %+v: %v", in, err)
		}
	}
	mustRecord(verifiedInput("pc"))
	mustRecord(verifiedInput("pa"))
	mustRecord(Input{ProductId: "pb", VehicleId: vehicleID, Verdict: Conditional, Conditions: "after 03/2022",
		Evidence: []Evidence{{Kind: SupplierSpec, Source: "spec-b"}}})
	mustRecord(Input{ProductId: "pd", VehicleId: vehicleID, Verdict: Incompatible,
		Evidence: []Evidence{{Kind: TestFitPhoto, Source: "photos/misfit.jpg"}}})
	mustRecord(Input{ProductId: "pe", VehicleId: vehicleID, Verdict: Unknown})
	mustRecord(Input{ProductId: "pa", VariantId: "matte", VehicleId: vehicleID, Verdict: Incompatible,
		Evidence: []Evidence{{Kind: InternalNote, Source: "bench"}}})
	mustRecord(Input{ProductId: "pz", VehicleId: other, Verdict: Verified, Evidence: []Evidence{{Kind: SupplierSpec, Source: "z"}}})

	rows, err := EligibleFor(db, vehicleID, false)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rows {
		got = append(got, r.ProductId+"/"+r.VariantId+"/"+r.Verdict)
	}
	want := []string{"pa//verified", "pb//conditional", "pc//verified"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("eligible = %v, want %v", got, want)
	}
	if !reflect.DeepEqual(rows[0].ExceptVariants, []string{"matte"}) || rows[1].Conditions != "after 03/2022" {
		t.Fatalf("rows = %+v", rows)
	}

	withUnknown, _ := EligibleFor(db, vehicleID, true)
	if len(withUnknown) != 4 || withUnknown[3].ProductId != "pe" {
		t.Fatalf("with unknown = %+v", withUnknown)
	}
}

// One org's fitment is invisible to another: by id, by vehicle, by product, in
// eligibility, and one org cannot add evidence to or reassess another's.
func TestTenantBoundary(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	a, b := dbFor("fit-org-a"), dbFor("fit-org-b")

	f, err := Record(a, verifiedInput("prod1"), "alice", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Get(b, f.Id()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("org B Get = %v, want ErrNotFound", err)
	}
	if rows, err := ForVehicle(b, vehicleID, ""); err != nil || len(rows) != 0 {
		t.Fatalf("org B ForVehicle = %d rows, err %v", len(rows), err)
	}
	if rows, err := ForProduct(b, "prod1"); err != nil || len(rows) != 0 {
		t.Fatalf("org B ForProduct = %d rows, err %v", len(rows), err)
	}
	if rows, err := EligibleFor(b, vehicleID, true); err != nil || len(rows) != 0 {
		t.Fatalf("org B EligibleFor = %d rows, err %v", len(rows), err)
	}
	if _, err := AddEvidence(b, f.Id(), Evidence{Kind: TestFitPhoto, Source: "x"}, "mallory", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("org B AddEvidence on org A's fitment = %v, want ErrNotFound", err)
	}
	if _, err := Assess(b, f.Id(), Incompatible, "", "", "mallory", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("org B Assess on org A's fitment = %v, want ErrNotFound", err)
	}
	// B can record the same triple for itself; A's row is untouched by it.
	if _, err := Record(b, Input{ProductId: "prod1", VehicleId: vehicleID, Verdict: Unknown}, "carol", now); err != nil {
		t.Fatalf("org B could not record its own: %v", err)
	}
	got, _ := Get(a, f.Id())
	if got.Verdict != Verified || got.RecordedBy != "alice" || len(got.Evidence) != 1 || len(got.Revisions) != 1 {
		t.Fatalf("org A's fitment changed: %+v", got)
	}
}
