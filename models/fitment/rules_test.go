package fitment

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hanzoai/commerce/util/val"
)

var now = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

func ev(kind string) Evidence {
	return Evidence{Kind: kind, Source: "doc-1", RecordedBy: "alice"}
}

func problemFields(t *testing.T, err error) string {
	t.Helper()
	e, ok := err.(*val.Error)
	if !ok {
		t.Fatalf("err = %v (%T), want *val.Error", err, err)
	}
	f := make([]string, len(e.Fields))
	for i, x := range e.Fields {
		f[i] = x.(*val.FieldError).Field
	}
	return strings.Join(f, ",")
}

func TestValidateAssessment(t *testing.T) {
	cases := []struct {
		name       string
		verdict    string
		conditions string
		evidence   []Evidence
		bad        string // problem fields, "" for accepted
	}{
		{"verified with a supplier spec", Verified, "", []Evidence{ev(SupplierSpec)}, ""},
		{"verified with an oem match", Verified, "", []Evidence{ev(OEMPartMatch)}, ""},
		{"verified with a test fit", Verified, "", []Evidence{ev(TestFitPhoto)}, ""},
		{"verified with a customer install", Verified, "", []Evidence{ev(CustomerConfirmedInstall)}, ""},
		{"verified with a verifying item among others", Verified, "", []Evidence{ev(InternalNote), ev(SupplierSpec)}, ""},
		{"verified with no evidence", Verified, "", nil, "evidence"},
		{"verified with only a customer report", Verified, "", []Evidence{ev(CustomerReport)}, "evidence"},
		{"verified with only an internal note", Verified, "", []Evidence{ev(InternalNote)}, "evidence"},
		{"verified carrying conditions", Verified, "trim only", []Evidence{ev(SupplierSpec)}, "conditions"},
		{"conditional with a condition", Conditional, "only with the parking-sensor cutouts", []Evidence{ev(SupplierSpec)}, ""},
		{"conditional without a condition", Conditional, "  ", []Evidence{ev(SupplierSpec)}, "conditions"},
		{"incompatible with a reason", Incompatible, "", []Evidence{ev(InternalNote)}, ""},
		{"incompatible with no reason", Incompatible, "", nil, "evidence"},
		{"incompatible carrying conditions", Incompatible, "x", []Evidence{ev(InternalNote)}, "conditions"},
		{"unknown needs nothing", Unknown, "", nil, ""},
		{"unknown carrying conditions", Unknown, "x", nil, "conditions"},
		{"not a verdict", "fits", "", nil, "verdict"},
		{"empty verdict", "", "", nil, "verdict"},
		{"oversized conditions", Conditional, strings.Repeat("x", MaxText+1), nil, "conditions"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := ValidateAssessment(c.verdict, c.conditions, c.evidence)
			if c.bad == "" {
				if err != nil {
					t.Fatalf("ValidateAssessment = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("ValidateAssessment = nil, want a problem with %s", c.bad)
			}
			if !strings.Contains(problemFields(t, err), c.bad) {
				t.Fatalf("problems = %v, want one on %s", err, c.bad)
			}
		})
	}
}

func TestVerifiesIsExactlyTheFourFitEstablishingKinds(t *testing.T) {
	want := map[string]bool{
		SupplierSpec: true, OEMPartMatch: true, TestFitPhoto: true, CustomerConfirmedInstall: true,
		CustomerReport: false, InternalNote: false,
	}
	if len(want) != len(EvidenceKinds) {
		t.Fatalf("EvidenceKinds = %v, table covers %d", EvidenceKinds, len(want))
	}
	for k, v := range want {
		if !ValidKind(k) || Verifies(k) != v {
			t.Errorf("kind %s: valid=%v verifies=%v, want verifies=%v", k, ValidKind(k), Verifies(k), v)
		}
	}
	if Verifies("made_up") || ValidKind("made_up") {
		t.Errorf("an unknown kind verifies")
	}
}

func TestValidateEvidence(t *testing.T) {
	good := ev(TestFitPhoto)
	if err := ValidateEvidence(good); err != nil {
		t.Fatalf("good evidence refused: %v", err)
	}
	for name, mut := range map[string]func(*Evidence){
		"kind":       func(e *Evidence) { e.Kind = "gossip" },
		"source":     func(e *Evidence) { e.Source = "  " },
		"recordedBy": func(e *Evidence) { e.RecordedBy = "" },
	} {
		e := good
		mut(&e)
		err := ValidateEvidence(e)
		if err == nil || problemFields(t, err) != name {
			t.Errorf("%s: err = %v, want a problem on %s only", name, err, name)
		}
	}
	long := good
	long.Source = strings.Repeat("x", MaxSource+1)
	if err := ValidateEvidence(long); err == nil {
		t.Errorf("oversized source accepted")
	}
}

func TestValidateSubject(t *testing.T) {
	if err := ValidateSubject("prod1", "", "examplar.series-3.g80"); err != nil {
		t.Fatalf("product-level subject refused: %v", err)
	}
	if err := ValidateSubject("prod1", "var1", "examplar.series-3.g80"); err != nil {
		t.Fatalf("variant-level subject refused: %v", err)
	}
	if got := problemFields(t, ValidateSubject("", "", "")); got != "productId,vehicleId" {
		t.Fatalf("problems on %s, want productId,vehicleId", got)
	}
	for _, bad := range []string{"a:b", "a*b", "*", "a b", "a/b", " a", "a?"} {
		if err := ValidateSubject(bad, "", "v"); err == nil {
			t.Errorf("productId %q accepted", bad)
		}
	}
}

func TestIDIsOneRowPerTriple(t *testing.T) {
	if got, want := ID("p", "", "v.g80"), "p:*:v.g80"; got != want {
		t.Fatalf("ID = %q, want %q", got, want)
	}
	if ID("p", "a", "v") == ID("p", "b", "v") || ID("p", "a", "v") == ID("p", "", "v") {
		t.Fatalf("distinct triples share an id")
	}
}

// AppendEvidence never rewrites what was recorded: it returns a longer copy and
// leaves the slice it was given, and every item in it, exactly as they were.
func TestAppendEvidenceNeverRewritesHistory(t *testing.T) {
	t0 := now.Add(-48 * time.Hour)
	first, err := AppendEvidence(nil, Evidence{Kind: SupplierSpec, Source: "spec-A", RecordedBy: "alice"}, t0)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := append([]Evidence(nil), first...)

	second, err := AppendEvidence(first, Evidence{Kind: TestFitPhoto, Source: "photo-B", RecordedBy: "bob", Seq: 99, RecordedAt: time.Unix(0, 0)}, now)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, snapshot) {
		t.Fatalf("the slice passed in changed: %+v, was %+v", first, snapshot)
	}
	if len(second) != 2 || second[0] != snapshot[0] {
		t.Fatalf("history rewritten: %+v", second)
	}
	// Seq and time are the server's: a client's are ignored.
	if second[1].Seq != 2 || !second[1].RecordedAt.Equal(now) || second[1].RecordedBy != "bob" {
		t.Fatalf("second item = %+v", second[1])
	}
	if second[0].Seq != 1 || !second[0].RecordedAt.Equal(t0) {
		t.Fatalf("first item = %+v", second[0])
	}
	if err := CheckAppendOnly(first, second); err != nil {
		t.Fatalf("CheckAppendOnly(grown) = %v", err)
	}
	// Appending to a copy never aliases the original's backing array.
	third, _ := AppendEvidence(first, ev(InternalNote), now)
	if second[1] == third[1] && second[1].Kind != third[1].Kind {
		t.Fatalf("two appends to one history share storage")
	}
	if second[1].Kind != TestFitPhoto {
		t.Fatalf("a later append overwrote an earlier one: %+v", second[1])
	}
}

func TestCheckAppendOnlyCatchesEditsAndLoss(t *testing.T) {
	prev, _ := AppendEvidence(nil, ev(SupplierSpec), now)
	prev, _ = AppendEvidence(prev, ev(TestFitPhoto), now)

	edited := append([]Evidence(nil), prev...)
	edited[0].Source = "something else"
	if CheckAppendOnly(prev, edited) == nil {
		t.Errorf("an edited item passed")
	}
	if CheckAppendOnly(prev, prev[:1]) == nil {
		t.Errorf("a dropped item passed")
	}
	reordered := []Evidence{prev[1], prev[0]}
	if CheckAppendOnly(prev, reordered) == nil {
		t.Errorf("a reordered history passed")
	}
	if err := CheckAppendOnly(prev, prev); err != nil {
		t.Errorf("an unchanged history failed: %v", err)
	}
}

func TestAppendEvidenceRefusesBadItemsAndBoundsTheRow(t *testing.T) {
	if _, err := AppendEvidence(nil, Evidence{Kind: "gossip", Source: "x", RecordedBy: "a"}, now); err == nil {
		t.Errorf("unknown kind accepted")
	}
	full := make([]Evidence, MaxEvidence)
	if _, err := AppendEvidence(full, ev(InternalNote), now); err == nil {
		t.Errorf("evidence past MaxEvidence accepted")
	}
}

func TestAppendRevisionChecksTheEvidenceHeldAndKeepsHistory(t *testing.T) {
	spec, _ := AppendEvidence(nil, ev(SupplierSpec), now)

	// Verified is refused until a verifying item is held.
	if _, err := AppendRevision(nil, nil, Verified, "", "", "alice", now); err == nil {
		t.Fatalf("verified with no evidence accepted")
	}
	r1, err := AppendRevision(nil, spec, Verified, "", "first look", "alice", now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	r2, err := AppendRevision(r1, spec, Conditional, "  only with sensor cutouts ", "", "bob", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(r1) != 1 || r1[0].Verdict != Verified {
		t.Fatalf("the history passed in changed: %+v", r1)
	}
	if len(r2) != 2 || r2[0] != r1[0] || r2[1].Seq != 2 || r2[1].Conditions != "only with sensor cutouts" || r2[1].RecordedBy != "bob" {
		t.Fatalf("revisions = %+v", r2)
	}
	if _, err := AppendRevision(r2, spec, Unknown, "", "", "  ", now); err == nil {
		t.Errorf("an anonymous revision accepted")
	}
}

func rows() []Row {
	return []Row{
		{ID: "p3:*:v", ProductId: "p3", Verdict: Unknown},
		{ID: "p2:*:v", ProductId: "p2", Verdict: Incompatible},
		{ID: "p1:b:v", ProductId: "p1", VariantId: "b", Verdict: Conditional, Conditions: "trim only"},
		{ID: "p1:*:v", ProductId: "p1", Verdict: Verified},
		{ID: "p1:a:v", ProductId: "p1", VariantId: "a", Verdict: Incompatible},
		{ID: "p0:*:v", ProductId: "p0", Verdict: Conditional, Conditions: "after 03/2022"},
	}
}

func ids(rs []Row) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.ID
	}
	return out
}

func TestEligibleKeepsFitsDropsIncompatibleAndUnknown(t *testing.T) {
	got := Eligible(rows(), false)
	want := []string{"p0:*:v", "p1:*:v", "p1:b:v"}
	if !reflect.DeepEqual(ids(got), want) {
		t.Fatalf("eligible = %v, want %v", ids(got), want)
	}
	if got[0].Conditions != "after 03/2022" || got[2].Conditions != "trim only" {
		t.Fatalf("conditions lost: %+v", got)
	}
	for _, r := range got {
		if r.Verdict == Incompatible || r.Verdict == Unknown {
			t.Fatalf("%s listed as eligible", r.ID)
		}
	}
}

func TestEligibleListsVariantsAProductFitsExcept(t *testing.T) {
	got := Eligible(rows(), false)
	var p1 Row
	for _, r := range got {
		if r.ID == "p1:*:v" {
			p1 = r
		}
	}
	if !reflect.DeepEqual(p1.ExceptVariants, []string{"a"}) {
		t.Fatalf("p1 exceptVariants = %v, want [a]", p1.ExceptVariants)
	}
}

func TestEligibleIncludesUnknownOnlyWhenAsked(t *testing.T) {
	got := Eligible(rows(), true)
	want := []string{"p0:*:v", "p1:*:v", "p1:b:v", "p3:*:v"}
	if !reflect.DeepEqual(ids(got), want) {
		t.Fatalf("eligible+unknown = %v, want %v", ids(got), want)
	}
	for _, r := range got {
		if r.Verdict == Incompatible {
			t.Fatalf("incompatible %s listed even with unknown included", r.ID)
		}
	}
}

func TestEligibleOrderDoesNotDependOnInputOrder(t *testing.T) {
	in := rows()
	want := Eligible(in, true)
	for i := 0; i < len(in); i++ {
		rot := append(append([]Row(nil), in[i:]...), in[:i]...)
		if got := Eligible(rot, true); !reflect.DeepEqual(got, want) {
			t.Fatalf("rotation %d: %v, want %v", i, ids(got), ids(want))
		}
	}
	rev := make([]Row, len(in))
	for i := range in {
		rev[len(in)-1-i] = in[i]
	}
	if got := Eligible(rev, true); !reflect.DeepEqual(got, want) {
		t.Fatalf("reversed: %v, want %v", ids(got), ids(want))
	}
}

func TestEligibleAVariantStandsOnItsOwnRowWhateverTheProductSays(t *testing.T) {
	got := Eligible([]Row{
		{ID: "p:*:v", ProductId: "p", Verdict: Incompatible},
		{ID: "p:a:v", ProductId: "p", VariantId: "a", Verdict: Verified},
	}, false)
	if !reflect.DeepEqual(ids(got), []string{"p:a:v"}) {
		t.Fatalf("eligible = %v, want [p:a:v]", ids(got))
	}
}

func TestEligibleOfNothingIsEmptyNotNil(t *testing.T) {
	if got := Eligible(nil, true); got == nil || len(got) != 0 {
		t.Fatalf("Eligible(nil) = %#v, want an empty non-nil slice", got)
	}
}

func TestResolve(t *testing.T) {
	rs := rows()
	cases := []struct {
		product, variant string
		verdict, id      string
		found            bool
	}{
		{"p1", "", Verified, "p1:*:v", true},
		{"p1", "a", Incompatible, "p1:a:v", true}, // the variant's own row wins
		{"p1", "b", Conditional, "p1:b:v", true},  // likewise
		{"p1", "zzz", Verified, "p1:*:v", true},   // no row of its own: the product's
		{"p2", "x", Incompatible, "p2:*:v", true}, // product-level incompatible covers its variants
		{"nope", "", Unknown, "", false},          // nothing recorded: unknown
		{"p0", "v1", Conditional, "p0:*:v", true}, // ditto
	}
	for _, c := range cases {
		r, found := Resolve(rs, c.product, c.variant)
		if r.Verdict != c.verdict || r.ID != c.id || found != c.found {
			t.Errorf("Resolve(%s,%s) = %s %q found=%v, want %s %q found=%v", c.product, c.variant, r.Verdict, r.ID, found, c.verdict, c.id, c.found)
		}
	}
}

func TestAppendEvidenceTrimsTheSource(t *testing.T) {
	got, err := AppendEvidence(nil, Evidence{Kind: SupplierSpec, Source: "  spec-A \n", RecordedBy: "alice"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Source != "spec-A" {
		t.Fatalf("source = %q, want it trimmed", got[0].Source)
	}
}

// At the revision cap a wrong "fits" must still be withdrawable; nothing else is
// accepted, so the history grows by at most one past the cap.
func TestAppendRevisionAtTheCapStillWithdrawsAFit(t *testing.T) {
	spec, _ := AppendEvidence(nil, ev(SupplierSpec), now)
	var revs []Revision
	for i := 0; i < MaxRevisions; i++ {
		verdict, cond := Verified, ""
		if i%2 == 1 {
			verdict, cond = Conditional, "c"
		}
		var err error
		if revs, err = AppendRevision(revs, spec, verdict, cond, "", "alice", now); err != nil {
			t.Fatalf("revision %d: %v", i, err)
		}
	}
	if len(revs) != MaxRevisions {
		t.Fatalf("setup: %d revisions", len(revs))
	}
	// Latest is Conditional. Another fit is refused at the cap...
	if _, err := AppendRevision(revs, spec, Verified, "", "", "alice", now); err == nil {
		t.Fatalf("a new fit accepted at the cap")
	}
	// ...but withdrawing it is not.
	out, err := AppendRevision(revs, spec, Incompatible, "", "wrong: it does not fit", "bob", now)
	if err != nil {
		t.Fatalf("withdrawing a fit at the cap refused: %v", err)
	}
	if len(out) != MaxRevisions+1 || out[MaxRevisions].Verdict != Incompatible || out[0] != revs[0] {
		t.Fatalf("revisions = %d, last %+v", len(out), out[len(out)-1])
	}
	// Once withdrawn, nothing more is accepted at the cap.
	if _, err := AppendRevision(out, spec, Unknown, "", "", "bob", now); err == nil {
		t.Fatalf("a further revision accepted past the cap")
	}
	if _, err := AppendRevision(out, spec, Verified, "", "", "bob", now); err == nil {
		t.Fatalf("a fit accepted past the cap")
	}
}
