package fitment

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/hanzoai/commerce/util/val"
)

// This file is the fitment's PURE rules: what a verdict means, what evidence
// backs it, what is refused, and which rows a vehicle is eligible for. No
// datastore, no HTTP and no clock but the one passed in, so every rule is
// testable on its own.

// Verdicts: a part's fit for one vehicle is exactly one of these.
const (
	// Verified: it fits, and we hold evidence that says so.
	Verified = "verified"
	// Conditional: it fits only under the stated Conditions (a trim, a
	// production month, a modification).
	Conditional = "conditional"
	// Incompatible: it does not fit.
	Incompatible = "incompatible"
	// Unknown: nobody has established either way. It is the verdict of
	// everything we have no row for, and it is never sold as a fit.
	Unknown = "unknown"
)

// Verdicts lists the four verdicts.
var Verdicts = []string{Verified, Conditional, Incompatible, Unknown}

// ValidVerdict reports whether v is one of the four verdicts.
func ValidVerdict(v string) bool {
	for _, x := range Verdicts {
		if v == x {
			return true
		}
	}
	return false
}

// Evidence kinds: why we believe a verdict.
const (
	// SupplierSpec: the supplier's fitment table, drawing or datasheet.
	SupplierSpec = "supplier_spec"
	// OEMPartMatch: the part's mounting points match the OEM part number the
	// vehicle carries.
	OEMPartMatch = "oem_part_number_match"
	// TestFitPhoto: a photograph of the part test-fitted to the vehicle.
	TestFitPhoto = "test_fit_photo"
	// CustomerConfirmedInstall: a customer reports it installed and fit.
	CustomerConfirmedInstall = "customer_confirmed_install"
	// CustomerReport: a customer's unverified claim, either way.
	CustomerReport = "customer_report"
	// InternalNote: a staff observation that is not a measurement.
	InternalNote = "internal_note"
)

// EvidenceKinds lists every kind.
var EvidenceKinds = []string{SupplierSpec, OEMPartMatch, TestFitPhoto, CustomerConfirmedInstall, CustomerReport, InternalNote}

// ValidKind reports whether k is an evidence kind.
func ValidKind(k string) bool {
	for _, x := range EvidenceKinds {
		if k == x {
			return true
		}
	}
	return false
}

// Verifies reports whether evidence of kind k can back a "verified" verdict:
// the four that establish a fit (a specification, a part-number match, a test
// fit, an installed part). A customer's claim and a staff note are lineage, not
// verification.
func Verifies(k string) bool {
	switch k {
	case SupplierSpec, OEMPartMatch, TestFitPhoto, CustomerConfirmedInstall:
		return true
	}
	return false
}

const (
	// MaxText bounds conditions and notes.
	MaxText = 1000
	// MaxSource bounds an evidence source reference.
	MaxSource = 512
	// MaxEvidence bounds the evidence one fitment keeps, so a row stays a row.
	MaxEvidence = 100
	// MaxRevisions bounds the verdict history one fitment keeps.
	MaxRevisions = 100
	// MaxRef bounds a product, variant or vehicle reference.
	MaxRef = 128
)

// Evidence is one item of lineage: what we saw, where it is recorded, who
// recorded it and when. Seq numbers items from 1 in the order they were added;
// an item is never edited or removed.
type Evidence struct {
	Seq  int    `json:"seq"`
	Kind string `json:"kind"`
	// Source is the reference to the evidence itself: a document URL or id, a
	// photo asset, an order number, an OEM part number.
	Source     string    `json:"source"`
	Note       string    `json:"note,omitempty"`
	RecordedBy string    `json:"recordedBy"`
	RecordedAt time.Time `json:"recordedAt"`
}

// Revision is one assessment of the verdict: the verdict and conditions in force
// from when it was recorded until the next revision. The latest revision is the
// fitment's verdict; the earlier ones are its history.
type Revision struct {
	Seq        int       `json:"seq"`
	Verdict    string    `json:"verdict"`
	Conditions string    `json:"conditions,omitempty"`
	Note       string    `json:"note,omitempty"`
	RecordedBy string    `json:"recordedBy"`
	RecordedAt time.Time `json:"recordedAt"`
}

// problems collects the field errors of one validation; err turns them into the
// one error type the API answers 400 with, a *val.Error naming every field.
type problems []*val.FieldError

func (p problems) add(field, message string) problems {
	return append(p, val.NewFieldError(field, message))
}

func (p problems) err() error {
	if len(p) == 0 {
		return nil
	}
	return val.Invalid(p...)
}

func ref(out problems, field, v string, required bool) problems {
	switch {
	case v == "":
		if required {
			return out.add(field, "is required")
		}
	case len(v) > MaxRef:
		return out.add(field, fmt.Sprintf("must be at most %d characters", MaxRef))
	case strings.ContainsAny(v, ":*/?# \t\r\n") || strings.TrimSpace(v) != v:
		return out.add(field, "must not contain whitespace or any of : * / ? #")
	}
	return out
}

// ValidateSubject refuses a fitment that does not name a product and a vehicle.
// variantId may be empty: the verdict is then about the product as a whole.
func ValidateSubject(productId, variantId, vehicleId string) error {
	var out problems
	out = ref(out, "productId", productId, true)
	out = ref(out, "variantId", variantId, false)
	out = ref(out, "vehicleId", vehicleId, true)
	return out.err()
}

// ID is the stable id of the fitment of one product (and optionally one of its
// variants) to one vehicle: "<productId>:<variantId or *>:<vehicleId>". There
// is one fitment per triple, so a part is never both verified and incompatible
// for a car under two rows.
func ID(productId, variantId, vehicleId string) string {
	if variantId == "" {
		variantId = "*"
	}
	return productId + ":" + variantId + ":" + vehicleId
}

// ValidateEvidence refuses an evidence item that names no known kind, points at
// no source or is oversized. RecordedBy is the server's, not the client's, and
// is required here so a lineage item can never be anonymous.
func ValidateEvidence(e Evidence) error {
	var out problems
	if !ValidKind(e.Kind) {
		out = out.add("kind", "must be one of "+strings.Join(EvidenceKinds, ", "))
	}
	switch s := strings.TrimSpace(e.Source); {
	case s == "":
		out = out.add("source", "is required: say where the evidence is")
	case len(s) > MaxSource:
		out = out.add("source", fmt.Sprintf("must be at most %d characters", MaxSource))
	}
	if len(e.Note) > MaxText {
		out = out.add("note", fmt.Sprintf("must be at most %d characters", MaxText))
	}
	if strings.TrimSpace(e.RecordedBy) == "" {
		out = out.add("recordedBy", "is required")
	}
	return out.err()
}

// ValidateAssessment refuses a verdict the evidence does not support:
//
//   - verdict must be one of the four;
//   - conditional needs conditions, and no other verdict carries any (a fit
//     with conditions IS conditional);
//   - verified needs at least one item of a verifying kind;
//   - incompatible needs at least one item of any kind (a part is not condemned
//     without saying why);
//   - unknown needs nothing.
func ValidateAssessment(verdict, conditions string, evidence []Evidence) error {
	return assessment(verdict, conditions, evidence).err()
}

func assessment(verdict, conditions string, evidence []Evidence) problems {
	var out problems
	conditions = strings.TrimSpace(conditions)
	if !ValidVerdict(verdict) {
		out = out.add("verdict", "must be one of "+strings.Join(Verdicts, ", "))
		return out
	}
	if len(conditions) > MaxText {
		out = out.add("conditions", fmt.Sprintf("must be at most %d characters", MaxText))
	}
	switch verdict {
	case Conditional:
		if conditions == "" {
			out = out.add("conditions", "are required for a conditional fit: say under what conditions it fits")
		}
	default:
		if conditions != "" {
			out = out.add("conditions", "are only allowed on a conditional fit")
		}
	}
	switch verdict {
	case Verified:
		if !hasVerifying(evidence) {
			out = out.add("evidence", "a verified fit needs at least one item of kind "+strings.Join(verifyingKinds(), ", "))
		}
	case Incompatible:
		if len(evidence) == 0 {
			out = out.add("evidence", "an incompatible verdict needs at least one evidence item saying why")
		}
	}
	return out
}

func hasVerifying(evidence []Evidence) bool {
	for _, e := range evidence {
		if Verifies(e.Kind) {
			return true
		}
	}
	return false
}

func verifyingKinds() []string {
	var out []string
	for _, k := range EvidenceKinds {
		if Verifies(k) {
			out = append(out, k)
		}
	}
	return out
}

// AppendEvidence returns the evidence with e added as the next item, numbered
// and stamped. It copies: the slice it was given, and every item in it, is left
// exactly as it was, so adding evidence never rewrites what was recorded.
func AppendEvidence(evidence []Evidence, e Evidence, now time.Time) ([]Evidence, error) {
	if len(evidence) >= MaxEvidence {
		return nil, problems{}.add("evidence", fmt.Sprintf("a fitment keeps at most %d items", MaxEvidence)).err()
	}
	e.Source = strings.TrimSpace(e.Source)
	e.Seq = len(evidence) + 1
	e.RecordedAt = now.UTC()
	if err := ValidateEvidence(e); err != nil {
		return nil, err
	}
	out := make([]Evidence, 0, len(evidence)+1)
	out = append(out, evidence...)
	return append(out, e), nil
}

// AppendRevision validates the assessment against the evidence in hand and
// returns the history with it added as the latest revision. Like AppendEvidence
// it copies, never edits.
func AppendRevision(revisions []Revision, evidence []Evidence, verdict, conditions, note, by string, now time.Time) ([]Revision, error) {
	if len(revisions) >= MaxRevisions && !retracts(revisions, verdict) {
		return nil, problems{}.add("revisions", fmt.Sprintf("a fitment keeps at most %d revisions; only a revision that withdraws a fit (verified or conditional to incompatible or unknown) is still accepted", MaxRevisions)).err()
	}
	out := assessment(verdict, conditions, evidence)
	if strings.TrimSpace(by) == "" {
		out = out.add("recordedBy", "is required")
	}
	if len(note) > MaxText {
		out = out.add("note", fmt.Sprintf("must be at most %d characters", MaxText))
	}
	if err := out.err(); err != nil {
		return nil, err
	}
	next := make([]Revision, 0, len(revisions)+1)
	next = append(next, revisions...)
	return append(next, Revision{
		Seq: len(revisions) + 1, Verdict: verdict, Conditions: strings.TrimSpace(conditions),
		Note: note, RecordedBy: by, RecordedAt: now.UTC(),
	}), nil
}

// retracts reports whether verdict withdraws the fit the latest revision grants:
// from verified or conditional to incompatible or unknown. A wrong "fits" is the
// harmful error, so it stays correctable at the revision cap; since the verdict
// it leaves is then not a fit, the history grows by at most one past the cap this
// way.
func retracts(revisions []Revision, verdict string) bool {
	if len(revisions) == 0 {
		return false
	}
	switch revisions[len(revisions)-1].Verdict {
	case Verified, Conditional:
		return verdict == Incompatible || verdict == Unknown
	}
	return false
}

// CheckAppendOnly reports whether next only adds to prev: every item of prev is
// in next, unchanged, in the same place. The write path checks it before it
// stores, so no code path can store evidence that edits or drops history.
func CheckAppendOnly(prev, next []Evidence) error {
	if len(next) < len(prev) {
		return fmt.Errorf("fitment: evidence shrank from %d to %d items", len(prev), len(next))
	}
	for i := range prev {
		if prev[i] != next[i] {
			return fmt.Errorf("fitment: evidence item %d was edited", prev[i].Seq)
		}
	}
	return nil
}

// Row is what eligibility reads of a stored fitment.
type Row struct {
	ID         string `json:"id"`
	ProductId  string `json:"productId"`
	VariantId  string `json:"variantId,omitempty"`
	Verdict    string `json:"verdict"`
	Conditions string `json:"conditions,omitempty"`
	Evidence   int    `json:"evidence"`
	// ExceptVariants, on a product-level row, lists the variants that have a
	// fitment of their own for the vehicle which is not eligible: the product
	// fits except those.
	ExceptVariants []string `json:"exceptVariants,omitempty"`
}

// Eligible is the structured eligibility step that runs BEFORE any ranking: of
// every fitment row for ONE vehicle, the ones a customer may be offered.
//
//   - verified and conditional rows are eligible; a conditional one carries its
//     conditions;
//   - incompatible rows never are;
//   - unknown rows are left out unless includeUnknown;
//   - a variant's own row beats its product's row: a product-level "verified"
//     lists as exceptions the variants whose own row is not eligible, and a
//     variant row that IS eligible stands on its own whatever the product row
//     says.
//
// The result is ordered by product id, then variant id (the product-level row
// first), and is the same for the same rows in any order.
func Eligible(rows []Row, includeUnknown bool) []Row {
	ok := func(r Row) bool {
		switch r.Verdict {
		case Verified, Conditional:
			return true
		case Unknown:
			return includeUnknown
		}
		return false
	}
	except := map[string][]string{}
	for _, r := range rows {
		if r.VariantId != "" && !ok(r) {
			except[r.ProductId] = append(except[r.ProductId], r.VariantId)
		}
	}
	out := make([]Row, 0, len(rows))
	for _, r := range rows {
		if !ok(r) {
			continue
		}
		if r.VariantId == "" && len(except[r.ProductId]) > 0 {
			ex := append([]string(nil), except[r.ProductId]...)
			sort.Strings(ex)
			r.ExceptVariants = ex
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].ProductId != out[j].ProductId {
			return out[i].ProductId < out[j].ProductId
		}
		return out[i].VariantId < out[j].VariantId
	})
	return out
}

// Resolve answers "does this product (or variant) fit this vehicle" from the
// rows stored for the vehicle: the variant's own row if there is one, else the
// product-level row, else unknown. found is false when no row answered.
func Resolve(rows []Row, productId, variantId string) (r Row, found bool) {
	var product *Row
	for i := range rows {
		x := rows[i]
		if x.ProductId != productId {
			continue
		}
		if x.VariantId == "" {
			product = &rows[i]
		} else if variantId != "" && x.VariantId == variantId {
			return x, true
		}
	}
	if product != nil {
		return *product, true
	}
	return Row{ProductId: productId, VariantId: variantId, Verdict: Unknown}, false
}
