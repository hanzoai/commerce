package fulfillmentmodel

import (
	"time"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/mixin"
	"github.com/hanzoai/commerce/util/json"
	"github.com/hanzoai/orm"

	. "github.com/hanzoai/commerce/types"
)

func init() { orm.Register[Fulfillment]("fulfillment") }

// FulfillmentLabel is one parcel's carrier tracking: which carrier carries it
// and under which number. A split shipment is one Fulfillment per parcel.
type FulfillmentLabel struct {
	Carrier        string `json:"carrier,omitempty"`
	TrackingNumber string `json:"trackingNumber"`
	TrackingUrl    string `json:"trackingUrl"`
	LabelUrl       string `json:"labelUrl"`
}

type FulfillmentItem struct {
	Title           string `json:"title"`
	SKU             string `json:"sku"`
	Quantity        int    `json:"quantity"`
	LineItemId      string `json:"lineItemId"`
	InventoryItemId string `json:"inventoryItemId"`
}

type Fulfillment struct {
	mixin.Model[Fulfillment]

	OrderId string `json:"orderId"`

	// IdemKey is the idempotency key the parcel was created under (a shipment
	// request retried under the same key is the same parcel). Named IdemKey, not
	// Key: a field named Key shadows Model[T].Key().
	IdemKey string `json:"idempotencyKey,omitempty"`

	ShippingOptionId string     `json:"shippingOptionId"`
	ProviderId       string     `json:"providerId"`
	LocationId       string     `json:"locationId"`
	PackedAt         *time.Time `json:"packedAt,omitempty"`
	ShippedAt        *time.Time `json:"shippedAt,omitempty"`
	DeliveredAt      *time.Time `json:"deliveredAt,omitempty"`
	CanceledAt       *time.Time `json:"canceledAt,omitempty"`

	Items  []FulfillmentItem `json:"items" datastore:"-" orm:"default:[]"`
	Items_ string            `json:"-" datastore:",noindex"`

	Labels  []FulfillmentLabel `json:"labels" datastore:"-" orm:"default:[]"`
	Labels_ string             `json:"-" datastore:",noindex"`

	Metadata  Map    `json:"metadata,omitempty" datastore:"-" orm:"default:{}"`
	Metadata_ string `json:"-" datastore:",noindex"`
}

func (f *Fulfillment) Load(ps []datastore.Property) (err error) {
	if err = datastore.LoadStruct(f, ps); err != nil {
		return err
	}

	if len(f.Items_) > 0 {
		err = json.DecodeBytes([]byte(f.Items_), &f.Items)
	}

	if len(f.Labels_) > 0 {
		err = json.DecodeBytes([]byte(f.Labels_), &f.Labels)
	}

	if len(f.Metadata_) > 0 {
		err = json.DecodeBytes([]byte(f.Metadata_), &f.Metadata)
	}

	return err
}

func (f *Fulfillment) Save() ([]datastore.Property, error) {
	f.Items_ = string(json.EncodeBytes(f.Items))
	f.Labels_ = string(json.EncodeBytes(f.Labels))
	f.Metadata_ = string(json.EncodeBytes(&f.Metadata))

	return datastore.SaveStruct(f)
}

func New(db *datastore.Datastore) *Fulfillment {
	f := new(Fulfillment)
	f.Init(db)
	return f
}

func Query(db *datastore.Datastore) datastore.Query {
	return db.Query("fulfillment")
}
