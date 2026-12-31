package variant

import (
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/mixin"
	"hanzo.ai/commerce/models/stockledger"
	"hanzo.ai/commerce/models/types/productcachedvalues"
	"hanzo.ai/commerce/util/val"
	"hanzo.ai/orm"

	. "hanzo.ai/commerce/types"
)

func init() { orm.Register[Variant]("variant") }

type Variant struct {
	mixin.Model[Variant]
	mixin.Salesforce
	productcachedvalues.ProductCachedValues

	ProductId string `json:"productId"`

	SKU string `json:"sku"`
	UPC string `json:"upc,omitempty"`

	Name string `json:"name"`

	// StockLedger is the stock held for checkouts in progress (package
	// stockledger), kept with Inventory so one swap moves both.
	StockLedger string `json:"-" datastore:",noindex"`

	// StockPolicy is "finite" (counted, sells out at zero) or "made_to_order" (no
	// limit); empty is inferred from stock. A variant's own policy wins over its
	// product's.
	StockPolicy string `json:"stockPolicy,omitempty"`

	// Variant Media
	Header Media   `json:"header"`
	Image  Media   `json:"image"`
	Media  []Media `json:"media"`

	// Is the variant available
	Available bool `json:"available"`

	// Range in which variant is available. If active, it takes precedent over
	// Available bool.
	Availability Availability `json:"availability"`

	// Inventory int `json:"inventory"`
	Sold int `json:"sold"`

	Options []Option `json:"options"`
}

func (v *Variant) Validator() *val.Validator {
	return val.New().Check("ProductId").Exists().
		Check("SKU").Exists().
		Check("Name").Exists()

	// if v.SKU == "" {
	// 	errs = append(errs, binding.Error{
	// 		FieldNames:     []string{"SKU"},
	// 		Classification: "InputError",
	// 		Message:        "Variant does not have a SKU",
	// 	})
	// }

	// if v.Dimensions == "" {
	// 	errs = append(errs, binding.Error{
	// 		FieldNames:     []string{"Dimensions"},
	// 		Classification: "InputError",
	// 		Message:        "Variant has no given dimensions",
	// 	})
	// }
	// return errs
}

// Save keeps the fact that a variant with stock is counted, however it was
// written.
func (v *Variant) Save() ([]datastore.Property, error) {
	if v.Inventory > 0 && v.StockPolicy != stockledger.MadeToOrder {
		v.StockLedger = stockledger.Track(v.StockLedger)
	}
	return datastore.SaveStruct(v)
}

// Count is the stock count, and false when the record has none.
func (v *Variant) Count() (int, bool) {
	return stockledger.Count(v.StockLedger, v.Inventory, v.StockPolicy)
}

// Stated marks the stock counted when a write changes its count: a body that
// repeats what is stored, or names none, states nothing.
func (v *Variant) Stated(body []byte, was int, had bool) {
	if n, ok := stockledger.Stated(body); ok && (!had || n != was) {
		v.StockLedger = stockledger.Track(v.StockLedger)
	}
}

// Replaces keeps what the server holds of the stored record a new body replaces:
// the stock held for checkouts, and the count unless the body names another.
func (v *Variant) Replaces() error {
	was := New(v.Datastore())
	if err := was.Get(v.Key()); err != nil {
		return err
	}
	v.StockLedger, v.Inventory = was.StockLedger, was.Inventory
	return nil
}

func (v *Variant) Defaults() {
	v.Options = make([]Option, 0)
}

func New(db *datastore.Datastore) *Variant {
	v := new(Variant)
	v.Init(db)
	v.Defaults()
	return v
}

func Query(db *datastore.Datastore) datastore.Query {
	return db.Query("variant")
}
