package store

import (
	"errors"
	"strings"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/mixin"
	"github.com/hanzoai/commerce/models/shippingrates"
	"github.com/hanzoai/commerce/models/taxrates"
	"github.com/hanzoai/commerce/models/types/country"
	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/models/types/shipping"
	"github.com/hanzoai/commerce/models/types/weight"
	"github.com/hanzoai/commerce/util/json"
	"github.com/hanzoai/commerce/util/reflect"
	"github.com/hanzoai/commerce/util/val"
	"github.com/hanzoai/orm"

	. "github.com/hanzoai/commerce/types"
)

// Everything is a pointer, which allows fields to be nil. This way when we
// serialize to/from JSON we know what has and has not been set.
type Listing struct {
	// Not customizable
	ProductId string        `json:"productId,omitempty"`
	Slug      string        `json:"slug,omitempty"`
	VariantId string        `json:"variantId,omitempty"`
	SKU       string        `json:"sku,omitempty"`
	Currency  currency.Type `json:"currency,omitempty"`

	// Everything else May be overriden

	Name *string `json:"name"`

	Headline    *string `json:"headline,omitempty"`
	Excerpt     *string `json:"excerpt,omitempty"`
	Description *string `json:"description,omitempty"`

	// Product Media
	HeaderImage *Media   `json:"headerImage,omitempty"`
	Media       *[]Media `json:"media,omitempty"`

	Sold *int `json:"sold"`

	Price     *currency.Cents `json:"price,omitempty"`
	ListPrice *currency.Cents `json:"listPrice,omitempty"`
	Shipping  *currency.Cents `json:"shipping,omitempty"`
	Taxable   *bool           `json:"taxable,omitempty"`

	WeightUnit *weight.Unit `json:"weightUnit,omitempty"`

	Available    *bool         `json:"available,omitempty"`
	Availability *Availability `json:"availability,omitempty"`

	Hidden *bool `json:"hidden,omitempty"`
}

var ListingFields = reflect.FieldNames(Listing{})

type Listings map[string]Listing
type ShippingRateTable map[string]shipping.Rates

func init() { orm.Register[Store]("store") }

type Store struct {
	mixin.Model[Store]

	// Full name of store
	Name string `json:"name"`

	// Unique human readable id for url <slug>.hanzo.aie
	Slug string `json:"slug"`

	// Where this is hosted if not on hanzo.ai
	Domain string `json:"domain"`
	Prefix string `json:"prefix"`

	// Currency for store
	Currency currency.Type `json:"currency"`

	// Countries the store sells to: ISO 3166-1 alpha-2 codes, lower case
	// ("ie"). A storefront serves these and no others, so a store with none set
	// serves no country.
	Countries []string `json:"countries,omitempty"`

	// Taxation information

	Address  Address   `json:"address,omitempty"`
	TaxNexus []Address `json:"taxNexus,omitempty"`

	// Shipping Rate Table, country name to shipping rate
	// ShippingRateTable  ShippingRateTable `json:"shippingRates" datastore:"-"`
	// ShippingRateTable_ string            `json:"-" datastore:",noindex"`

	// Overrides per item
	Listings  Listings `json:"listings" datastore:"-" orm:"default:{}"`
	Listings_ string   `json:"-" datastore:",noindex"`

	Salesforce struct {
		PriceBookId string `json:"PriceBookId"`
	} `json:"-"`

	Email           string `json:"email,omitempty"`
	Phone           string `json:"phone,omitempty"`
	Timezone        string `json:"timezone,omitempty"`
	ReferralBaseUrl string `json:"referralBaseUrl,omitempty"`

	Mailchimp struct {
		ListId string `json:"listId"`
		APIKey string `json:"apiKey"`
	} `json:"mailchimp,omitempty"`
}

// Defaults sets runtime defaults that cannot be expressed as orm tags.
//
// It sets no currency. A store's currency is the org's, chosen when the store is
// provisioned (EnsureDefault); an empty one used to become USD here, so a euro
// shop provisioned without one priced in dollars and nothing said so.
func (s *Store) Defaults() {
	// A nil map is writable NOWHERE: the first listing upsert on a brand-new store
	// panicked into 500 "assignment to entry in nil map", so a store could be created
	// and then never receive its first listing — the one write that makes a storefront
	// non-empty. `orm:"default:{}"` only covers the DB round-trip; a freshly
	// constructed Store never went through it. Make the zero value usable.
	if s.Listings == nil {
		s.Listings = Listings{}
	}
}

func (s *Store) Load(ps []datastore.Property) (err error) {
	// Apply defaults only when loading actual properties (appengine path).
	// When ps is nil (SQLite callPostLoad hook), the struct was already
	// populated by unmarshalForDB — calling Defaults() here would overwrite
	// a stored empty Currency with "usd", masking the org-level currency.
	if ps != nil {
		s.Defaults()
	}

	// Load supported properties
	if err = datastore.LoadStruct(s, ps); err != nil {
		return err
	}

	// Deserialize from datastore
	if len(s.Listings_) > 0 {
		err = json.DecodeBytes([]byte(s.Listings_), &s.Listings)
	}

	// if len(s.ShippingRateTable_) > 0 {
	// 	err = json.DecodeBytes([]byte(s.ShippingRateTable_), &s.ShippingRateTable)
	// }

	return err
}

func (s *Store) Save() (ps []datastore.Property, err error) {
	// Serialize unsupported properties
	s.Listings_ = string(json.EncodeBytes(&s.Listings))
	// s.ShippingRateTable_ = string(json.EncodeBytes(&s.ShippingRateTable))

	// Save properties
	return datastore.SaveStruct(s)
}

func (s *Store) Validator() *val.Validator {
	return val.New()
}

// Add a new listing to the listings map
func (s *Store) AddListing(id string, listing Listing) {
	listing.Currency = s.Currency
	s.Listings[id] = listing
}

// Lookup finds a store's listings by an item's keys (KeysOf): a listing stored
// under one of them first, else the first, by stored key, that names one of
// them as its slug or SKU. Listings are stored under a product's slug (api/store
// SetListing) or an item's id, so every reader finds them here, the one way
// (one exception, api/checkout catalogPrice: LLM.md "Listings, one way",
// hanzo-inc/cloud#1175). A Lookup reads the listings as they are when it is
// made: make one per read, and use it for every item that read applies
// listings to.
type Lookup struct {
	store *Store
	// named is, for each slug or SKU a listing names, the least stored key of a
	// listing naming it.
	named map[string]string
}

// Lookup indexes this store's listings, once, for a read.
func (s *Store) Lookup() *Lookup {
	named := map[string]string{}
	for at, l := range s.Listings {
		for _, k := range []string{l.Slug, l.SKU} {
			if prev, ok := named[k]; k != "" && (!ok || at < prev) {
				named[k] = at
			}
		}
	}
	return &Lookup{store: s, named: named}
}

// Key is the key the listing for an item with these keys is stored under.
func (l *Lookup) Key(keys ...string) (string, bool) {
	for _, k := range keys {
		if _, ok := l.store.Listings[k]; ok && k != "" {
			return k, true
		}
	}
	at, found := "", false
	for _, k := range keys {
		if named, ok := l.named[k]; ok && k != "" && (!found || named < at) {
			at, found = named, true
		}
	}
	return at, found
}

// identity is what names a listing's item, the Listing fields marked "Not
// customizable": applying a listing never rewrites them, so an item is still
// the item it was, under the keys it was found by.
var identity = map[string]bool{"ProductId": true, "Slug": true, "VariantId": true, "SKU": true}

// Apply applies the store's listing for a product, variant or bundle to it,
// then prices it in the store's currency. An item with no listing is left as it
// is.
func (l *Lookup) Apply(item mixin.Entity) {
	at, ok := l.Key(KeysOf(item)...)
	if !ok {
		return
	}
	ev := reflect.Indirect(reflect.ValueOf(item))

	// Set every field the listing sets (non-zero) that the item has, with the
	// same type, but its identity: a listing's Availability is not a product's.
	lv := reflect.ValueOf(l.store.Listings[at])
	for _, name := range ListingFields {
		if identity[name] {
			continue
		}
		field := ev.FieldByName(name)
		val := reflect.Indirect(lv.FieldByName(name))
		if val.IsValid() && !reflect.IsZero(val) && field.IsValid() && field.CanSet() &&
			val.Type().AssignableTo(field.Type()) {
			field.Set(val)
		}
	}

	// A bundle carries no currency of its own.
	if field := ev.FieldByName("Currency"); field.IsValid() && field.CanSet() {
		field.Set(reflect.ValueOf(l.store.Currency))
	}
}

// KeysOf is the keys an item's listing is found by: its stored id, slug and
// SKU, each "" when it has none. The id is read without item.Id(): a variant
// decoded from its product's JSON has no datastore, and Id() would allocate a
// key through it.
func KeysOf(item mixin.Entity) []string {
	v := reflect.Indirect(reflect.ValueOf(item))
	return []string{stringField(v, "Id_"), stringField(v, "Slug"), stringField(v, "SKU")}
}

// stringField is v's string field name, or "" when it has none.
func stringField(v reflect.Value, name string) string {
	f := v.FieldByName(name)
	if !f.IsValid() || f.Kind().String() != "string" {
		return ""
	}
	return f.String()
}

// ErrBadCountry is returned for a country that is not an ISO 3166-1 alpha-2
// code of models/types/country (the 249 assigned; uk, eu, zz are not).
var ErrBadCountry = errors.New("store: countries must be ISO 3166-1 alpha-2 codes")

// NormalizeCountries lower-cases the store's countries and drops repeats, in
// order, or returns ErrBadCountry and leaves them as they were.
func (s *Store) NormalizeCountries() error {
	out := make([]string, 0, len(s.Countries))
	seen := map[string]bool{}
	for _, c := range s.Countries {
		c = strings.ToLower(strings.TrimSpace(c))
		if _, ok := country.ByISO()[strings.ToUpper(c)]; len(c) != 2 || !ok {
			return ErrBadCountry
		}
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	s.Countries = out
	return nil
}

// Return TaxRates
func (s Store) GetTaxRates() (*taxrates.TaxRates, error) {
	tr := taxrates.New(s.Datastore())
	if ok, err := tr.Query().Filter("StoreId=", s.Id()).Get(); !ok {
		return nil, err
	}

	return tr, nil
}

// Return ShippingRates
func (s Store) GetShippingRates() (*shippingrates.ShippingRates, error) {
	sr := shippingrates.New(s.Datastore())
	if ok, err := sr.Query().Filter("StoreId=", s.Id()).Get(); !ok {
		return nil, err
	}

	return sr, nil
}

func New(db *datastore.Datastore) *Store {
	s := new(Store)
	s.Init(db)
	s.Defaults()
	return s
}

// DefaultSlug is the stable slug of the store every org gets on first use. It is
// safe to reuse across tenants because each org's merchant rows live in its OWN
// namespaced store (datastore.NewNamespaced), so the slug never collides.
const DefaultSlug = "default"

// ErrNoCurrency refuses a store with no currency: one provisioned for an org that
// has none configured, or one written without it.
var ErrNoCurrency = errors.New("store: a store needs a currency, and the organization has none configured")

// EnsureDefault returns the org's default store, creating it on first use. This is
// the ONE canonical way an org gets its commerce store: idempotent (keyed by the
// stable DefaultSlug), org-scoped (db MUST be a per-org datastore.NewNamespaced),
// and carrying NO payment credentials — binding Square/Stripe stays a separate
// business step. It replaces the long-dead commented-out provisioning in
// util/provision: a store is lazily provisioned at the first authenticated
// GET /v1/store/current instead of eagerly at org creation.
//
// cur is the org's configured currency and becomes the store's. With none, the
// store is refused (ErrNoCurrency) before anything is written: there is no
// currency a store could honestly be given instead.
func EnsureDefault(db *datastore.Datastore, cur currency.Type) (*Store, error) {
	if cur == "" {
		return nil, ErrNoCurrency
	}
	s := New(db)
	s.Currency = cur
	s.Name = "Default Store"
	s.Slug = DefaultSlug
	if err := s.GetOrCreate("Slug=", DefaultSlug); err != nil {
		return nil, err
	}
	return s, nil
}

func Query(db *datastore.Datastore) datastore.Query {
	return db.Query("store")
}
