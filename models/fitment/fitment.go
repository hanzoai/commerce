// Package fitment records whether a product (or one variant of it) fits a
// vehicle, and why we believe so.
//
// A fitment is one verdict about one (product, variant, vehicle) triple, with
// lineage: the evidence behind it and the revisions of the verdict itself. Both
// lists are append-only; nothing in this package edits or removes an item once
// it is stored, so "why did we say this fits" always has its answer, and so does
// "when did we stop saying it".
//
// Fitment lives in the org's own namespace beside its products: one org's
// verdicts are invisible to every other org.
package fitment

import (
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/mixin"
	"github.com/hanzoai/commerce/util/json"
	"github.com/hanzoai/orm"

	. "github.com/hanzoai/commerce/types"
)

func init() { orm.Register[Fitment]("fitment", orm.WithStringKey[Fitment]()) }

// ErrExists is returned by Record when the triple already has a fitment: its
// verdict is changed by Assess and its evidence by AddEvidence, never by
// recording it again.
var ErrExists = errors.New("fitment: already recorded")

// ErrNotFound is returned when no fitment has the id.
var ErrNotFound = errors.New("fitment: not found")

// Fitment is the verdict on one (product, variant, vehicle).
type Fitment struct {
	mixin.Model[Fitment]

	ProductId string `json:"productId"`
	// VariantId is empty when the verdict is about the product as a whole.
	VariantId string `json:"variantId,omitempty"`
	VehicleId string `json:"vehicleId"`

	// Verdict and Conditions are the latest revision, kept on the row so they can
	// be filtered on.
	Verdict    string `json:"verdict"`
	Conditions string `json:"conditions,omitempty"`

	// RecordedBy created the fitment.
	RecordedBy string `json:"recordedBy"`

	// Evidence and Revisions are the lineage. Append-only.
	Evidence   []Evidence `json:"evidence" datastore:"-"`
	Evidence_  string     `json:"-" datastore:",noindex"`
	Revisions  []Revision `json:"revisions" datastore:"-"`
	Revisions_ string     `json:"-" datastore:",noindex"`

	Metadata  Map    `json:"metadata,omitempty" datastore:"-"`
	Metadata_ string `json:"-" datastore:",noindex"`
}

func (f *Fitment) Load(ps []datastore.Property) (err error) {
	if err = datastore.LoadStruct(f, ps); err != nil {
		return err
	}
	if len(f.Evidence_) > 0 {
		if err = json.DecodeBytes([]byte(f.Evidence_), &f.Evidence); err != nil {
			return err
		}
	}
	if len(f.Revisions_) > 0 {
		if err = json.DecodeBytes([]byte(f.Revisions_), &f.Revisions); err != nil {
			return err
		}
	}
	if len(f.Metadata_) > 0 {
		err = json.DecodeBytes([]byte(f.Metadata_), &f.Metadata)
	}
	return err
}

func (f *Fitment) Save() ([]datastore.Property, error) {
	f.Evidence_ = string(json.EncodeBytes(&f.Evidence))
	f.Revisions_ = string(json.EncodeBytes(&f.Revisions))
	f.Metadata_ = string(json.EncodeBytes(&f.Metadata))
	return datastore.SaveStruct(f)
}

// Row is the eligibility view of f.
func (f *Fitment) Row() Row {
	return Row{
		ID: f.Id(), ProductId: f.ProductId, VariantId: f.VariantId,
		Verdict: f.Verdict, Conditions: f.Conditions, Evidence: len(f.Evidence),
	}
}

func New(db *datastore.Datastore) *Fitment {
	f := new(Fitment)
	f.Init(db)
	return f
}

func Query(db *datastore.Datastore) datastore.Query {
	return db.Query("fitment")
}

// Input is a new fitment: the triple, the first assessment and the evidence it
// rests on (which may be empty for an unknown).
type Input struct {
	ProductId  string `json:"productId"`
	VariantId  string `json:"variantId,omitempty"`
	VehicleId  string `json:"vehicleId"`
	Verdict    string `json:"verdict"`
	Conditions string `json:"conditions,omitempty"`
	Note       string `json:"note,omitempty"`
	// Evidence items carry kind, source and note; seq, recordedBy and recordedAt
	// are the server's.
	Evidence []Evidence `json:"evidence,omitempty"`
}

// Record validates in and inserts the fitment for its triple, by, at now. It
// never overwrites: a triple that already has one is ErrExists. The caller
// checks that the product, variant and vehicle exist (they are other models).
func Record(db *datastore.Datastore, in Input, by string, now time.Time) (*Fitment, error) {
	if err := ValidateSubject(in.ProductId, in.VariantId, in.VehicleId); err != nil {
		return nil, err
	}
	evidence := []Evidence{}
	for _, e := range in.Evidence {
		e.RecordedBy = by
		var err error
		if evidence, err = AppendEvidence(evidence, e, now); err != nil {
			return nil, err
		}
	}
	revisions, err := AppendRevision(nil, evidence, in.Verdict, in.Conditions, in.Note, by, now)
	if err != nil {
		return nil, err
	}

	f := New(db)
	f.SetId(ID(in.ProductId, in.VariantId, in.VehicleId))
	f.ProductId, f.VariantId, f.VehicleId = in.ProductId, in.VariantId, in.VehicleId
	f.Verdict, f.Conditions = revisions[0].Verdict, revisions[0].Conditions
	f.RecordedBy = by
	f.Evidence, f.Revisions = evidence, revisions
	ok, err := f.Swap()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrExists
	}
	return f, nil
}

// Get reads one fitment by id in db's namespace.
func Get(db *datastore.Datastore, id string) (*Fitment, error) {
	f := New(db)
	switch err := f.Get(db.NewKey(f.Kind(), id, 0, nil)); {
	case err == nil:
		return f, nil
	case errors.Is(err, datastore.ErrNoSuchEntity):
		return nil, ErrNotFound
	default:
		return nil, err
	}
}

// modify reads the fitment, lets change alter it, checks the lineage only grew,
// and writes by swap: a writer that lost reads again, so two writers adding
// evidence at once both land and neither's item replaces the other's.
func modify(db *datastore.Datastore, id string, change func(*Fitment) error) (*Fitment, error) {
	for range mixin.Rounds() {
		f, err := Get(db, id)
		if err != nil {
			return nil, err
		}
		prevEvidence := append([]Evidence(nil), f.Evidence...)
		prevRevisions := append([]Revision(nil), f.Revisions...)
		if err := change(f); err != nil {
			return nil, err
		}
		if err := CheckAppendOnly(prevEvidence, f.Evidence); err != nil {
			return nil, err
		}
		if len(f.Revisions) < len(prevRevisions) {
			return nil, fmt.Errorf("fitment: revisions shrank from %d to %d", len(prevRevisions), len(f.Revisions))
		}
		for i := range prevRevisions {
			if prevRevisions[i] != f.Revisions[i] {
				return nil, fmt.Errorf("fitment: revision %d was edited", prevRevisions[i].Seq)
			}
		}
		ok, err := f.Swap()
		if err != nil {
			return nil, err
		}
		if ok {
			return f, nil
		}
	}
	return nil, fmt.Errorf("fitment %s changed under %d reads in a row", id, mixin.Swaps)
}

// AddEvidence appends one evidence item (kind, source, note) to a fitment, by,
// at now. The verdict is not touched: evidence supports a verdict, Assess
// changes it.
func AddEvidence(db *datastore.Datastore, id string, e Evidence, by string, now time.Time) (*Fitment, error) {
	e.RecordedBy = by
	return modify(db, id, func(f *Fitment) error {
		next, err := AppendEvidence(f.Evidence, e, now)
		if err != nil {
			return err
		}
		f.Evidence = next
		return nil
	})
}

// Assess records a new verdict for a fitment, by, at now, checked against the
// evidence it already holds. The earlier verdicts stay in Revisions.
func Assess(db *datastore.Datastore, id, verdict, conditions, note, by string, now time.Time) (*Fitment, error) {
	return modify(db, id, func(f *Fitment) error {
		next, err := AppendRevision(f.Revisions, f.Evidence, verdict, conditions, note, by, now)
		if err != nil {
			return err
		}
		f.Revisions = next
		f.Verdict, f.Conditions = next[len(next)-1].Verdict, next[len(next)-1].Conditions
		return nil
	})
}

// ForVehicle returns every fitment recorded for a vehicle in db's namespace,
// ordered by id. verdict, when not empty, keeps only that verdict.
func ForVehicle(db *datastore.Datastore, vehicleId, verdict string) ([]*Fitment, error) {
	q := Query(db).Filter("VehicleId=", vehicleId)
	if verdict != "" {
		q = q.Filter("Verdict=", verdict)
	}
	var rows []*Fitment
	if _, err := q.GetAll(&rows); err != nil {
		return nil, err
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Id() < rows[j].Id() })
	return rows, nil
}

// ForProduct returns every fitment recorded for a product (all its variants and
// vehicles) in db's namespace, ordered by id.
func ForProduct(db *datastore.Datastore, productId string) ([]*Fitment, error) {
	var rows []*Fitment
	if _, err := Query(db).Filter("ProductId=", productId).GetAll(&rows); err != nil {
		return nil, err
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Id() < rows[j].Id() })
	return rows, nil
}

// EligibleFor is Eligible over the stored fitment of one vehicle.
func EligibleFor(db *datastore.Datastore, vehicleId string, includeUnknown bool) ([]Row, error) {
	fits, err := ForVehicle(db, vehicleId, "")
	if err != nil {
		return nil, err
	}
	rows := make([]Row, len(fits))
	for i, f := range fits {
		rows[i] = f.Row()
	}
	return Eligible(rows, includeUnknown), nil
}
