package variant

import (
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/mixin"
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
