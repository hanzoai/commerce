// Package vehicle is the canonical automotive reference a fitment verdict is
// about: one row per distinct make / model / generation / body / trim / bumper
// variant / market, under a stable human-readable id (see ID).
//
// It is tenant data like a product: a shop's vehicles live in its own org
// namespace and no other org can read them.
package vehicle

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

func init() { orm.Register[Vehicle]("vehicle", orm.WithStringKey[Vehicle]()) }

// ErrExists is returned by Create when the vehicle id is already taken.
var ErrExists = errors.New("vehicle: already exists")

// ErrNotFound is returned when no vehicle has the id.
var ErrNotFound = errors.New("vehicle: not found")

// Vehicle is one car a part may or may not fit. Its id is ID(Spec()), so the
// same car described twice is the same row; the identity fields never change
// after creation, only the year span can be corrected.
type Vehicle struct {
	mixin.Model[Vehicle]

	Make string `json:"make"`
	// CarModel, not Model: a field named Model would redeclare the embedded
	// mixin.Model. It is "model" on the wire.
	CarModel      string `json:"model"`
	Generation    string `json:"generation"`
	BodyStyle     string `json:"bodyStyle,omitempty"`
	Trim          string `json:"trim,omitempty"`
	BumperVariant string `json:"bumperVariant,omitempty"`
	Market        string `json:"market,omitempty"`
	YearFrom      int    `json:"yearFrom"`
	YearTo        int    `json:"yearTo,omitempty"`

	Metadata  Map    `json:"metadata,omitempty" datastore:"-"`
	Metadata_ string `json:"-" datastore:",noindex"`
}

func (v *Vehicle) Load(ps []datastore.Property) (err error) {
	if err = datastore.LoadStruct(v, ps); err != nil {
		return err
	}
	if len(v.Metadata_) > 0 {
		err = json.DecodeBytes([]byte(v.Metadata_), &v.Metadata)
	}
	return err
}

func (v *Vehicle) Save() ([]datastore.Property, error) {
	v.Metadata_ = string(json.EncodeBytes(&v.Metadata))
	return datastore.SaveStruct(v)
}

// Spec is the row's identity and span.
func (v *Vehicle) Spec() Spec {
	return Spec{
		Make: v.Make, Model: v.CarModel, Generation: v.Generation, BodyStyle: v.BodyStyle,
		Trim: v.Trim, BumperVariant: v.BumperVariant, Market: v.Market,
		YearFrom: v.YearFrom, YearTo: v.YearTo,
	}
}

func (v *Vehicle) setSpec(s Spec) {
	v.Make, v.CarModel, v.Generation, v.BodyStyle = s.Make, s.Model, s.Generation, s.BodyStyle
	v.Trim, v.BumperVariant, v.Market = s.Trim, s.BumperVariant, s.Market
	v.YearFrom, v.YearTo = s.YearFrom, s.YearTo
}

func New(db *datastore.Datastore) *Vehicle {
	v := new(Vehicle)
	v.Init(db)
	return v
}

func Query(db *datastore.Datastore) datastore.Query {
	return db.Query("vehicle")
}

// Create validates s and inserts it under ID(s). It never overwrites: a vehicle
// that exists is ErrExists, whichever writer got there first. A refused spec is
// a Problems error.
func Create(db *datastore.Datastore, s Spec, now time.Time) (*Vehicle, error) {
	if err := Validate(s, now); err != nil {
		return nil, err
	}
	s = Normalize(s)
	v := New(db)
	v.SetId(ID(s))
	v.setSpec(s)
	ok, err := v.Swap()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrExists
	}
	return v, nil
}

// Get reads one vehicle by id in db's namespace.
func Get(db *datastore.Datastore, id string) (*Vehicle, error) {
	v := New(db)
	switch err := v.Get(db.NewKey(v.Kind(), id, 0, nil)); {
	case err == nil:
		return v, nil
	case errors.Is(err, datastore.ErrNoSuchEntity):
		return nil, ErrNotFound
	default:
		return nil, err
	}
}

// List returns every vehicle in db's namespace ordered by id.
func List(db *datastore.Datastore) ([]*Vehicle, error) {
	var rows []*Vehicle
	if _, err := Query(db).GetAll(&rows); err != nil {
		return nil, err
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Id() < rows[j].Id() })
	return rows, nil
}

// SetYears corrects a vehicle's model-year span. It is the only change a
// vehicle takes: every other field is its identity. The span is validated with
// the identity the row already has, and the write is a swap, so it never puts
// back a span another writer changed meanwhile.
func SetYears(db *datastore.Datastore, id string, from, to int, now time.Time) (*Vehicle, error) {
	for range mixin.Rounds() {
		v, err := Get(db, id)
		if err != nil {
			return nil, err
		}
		s := v.Spec()
		s.YearFrom, s.YearTo = from, to
		if err := Validate(s, now); err != nil {
			return nil, err
		}
		v.YearFrom, v.YearTo = from, to
		ok, err := v.Swap()
		if err != nil {
			return nil, err
		}
		if ok {
			return v, nil
		}
	}
	return nil, fmt.Errorf("vehicle %s changed under %d reads in a row", id, mixin.Swaps)
}
