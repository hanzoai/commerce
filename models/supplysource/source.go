// Package supplysource states who makes a variant to order and how long it
// takes. A variant with an active made-to-order source is produced after it is
// sold, by a supplier (a models/company with Supplier set), rather than drawn
// from stock (models/inventorylevel); every order line of it gets a production
// job (models/productionjob).
//
// It is a row of its own, not fields on models/variant, because the fact is
// about a pair (variant, supplier): a part can be made by more than one
// workshop, and the variant is a hot catalog row that should not grow with each
// one.
package supplysource

import (
	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/mixin"
	"github.com/hanzoai/orm"
)

func init() { orm.Register[SupplySource]("supply-source") }

// SupplySource says that SupplierId makes VariantId.
type SupplySource struct {
	mixin.Model[SupplySource]

	VariantId string `json:"variantId"`

	// SupplierId is a models/company with Supplier set.
	SupplierId string `json:"supplierId"`

	// SupplierSKU is the supplier's own code for the part, for the shop floor.
	SupplierSKU string `json:"supplierSku,omitempty"`

	// MadeToOrder marks the variant as produced after it is sold. A source that
	// is not made to order only records who supplies stock.
	MadeToOrder bool `json:"madeToOrder"`

	// LeadTimeDays is the days from the start of production to ready. Zero reads
	// the supplier's own LeadTimeDays (LeadTime).
	LeadTimeDays int `json:"leadTimeDays,omitempty"`

	// Disabled withdraws the source without deleting it, so the jobs that came
	// from it keep their history. Named for the unset state: a row written
	// before this field existed is active.
	Disabled bool `json:"disabled,omitempty"`
}

// Active reports whether the source is one new orders are produced through.
func (s *SupplySource) Active() bool { return !s.Disabled }

// LeadTime is the lead time in days a job from this source plans for: its own,
// else the supplier's default, never negative.
func (s *SupplySource) LeadTime(supplierDefault int) int {
	if s.LeadTimeDays > 0 {
		return s.LeadTimeDays
	}
	return max(supplierDefault, 0)
}

func (s *SupplySource) Load(ps []datastore.Property) error {
	return datastore.LoadStruct(s, ps)
}

func (s *SupplySource) Save() ([]datastore.Property, error) {
	return datastore.SaveStruct(s)
}

func New(db *datastore.Datastore) *SupplySource {
	s := new(SupplySource)
	s.Init(db)
	return s
}

func Query(db *datastore.Datastore) datastore.Query {
	return db.Query("supply-source")
}
