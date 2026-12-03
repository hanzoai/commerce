package store

import (
	"errors"
	"sort"
	"strings"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/mixin"
	"github.com/hanzoai/commerce/models/shippingrates"
	"github.com/hanzoai/commerce/models/taxrates"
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

// Listing finds this store's listing for an item by any of its keys (id, slug,
// SKU): one stored under a key first, else one that names the item's slug or
// SKU. Listings are stored under a product's slug (api/store SetListing) or an
// item's id, so every reader looks them up here, the one way.
func (s *Store) Listing(keys ...string) (Listing, bool) {
	for _, k := range keys {
		if l, ok := s.Listings[k]; ok && k != "" {
			return l, true
		}
	}
	stored := make([]string, 0, len(s.Listings))
	for k := range s.Listings {
		stored = append(stored, k)
	}
	sort.Strings(stored)
	for _, at := range stored {
		l := s.Listings[at]
		for _, k := range keys {
			if k != "" && (k == l.Slug || k == l.SKU) {
				return l, true
			}
		}
	}
	return Listing{}, false
}

// UpdateFromListing applies this store's listing for a product, variant or
// bundle to it, then prices it in the store's currency. An item with no listing
// is left as it is.
func (s *Store) UpdateFromListing(entity mixin.Entity) {
	// The stored id, read without entity.Id(): a variant decoded from its
	// product's JSON has no datastore, and Id() would allocate a key through it.
	ev := reflect.Indirect(reflect.ValueOf(entity))
	listing, ok := s.Listing(stringField(ev, "Id_"), stringField(ev, "Slug"), stringField(ev, "SKU"))
	if !ok {
		return
	}

	// Set every field the listing sets (non-zero) that the item has, with the
	// same type: a listing's Availability is not a product's.
	lv := reflect.ValueOf(listing)
	for _, name := range ListingFields {
		field := ev.FieldByName(name)
		val := reflect.Indirect(lv.FieldByName(name))
		if val.IsValid() && !reflect.IsZero(val) && field.IsValid() && field.CanSet() &&
			val.Type().AssignableTo(field.Type()) {
			field.Set(val)
		}
	}

	// A bundle carries no currency of its own.
	if field := ev.FieldByName("Currency"); field.IsValid() && field.CanSet() {
		field.Set(reflect.ValueOf(s.Currency))
	}
}

// stringField is v's string field name, or "" when it has none.
func stringField(v reflect.Value, name string) string {
	f := v.FieldByName(name)
	if !f.IsValid() || f.Kind().String() != "string" {
		return ""
	}
	return f.String()
}

// ErrBadCountry is returned for a country that is not an ISO 3166-1 alpha-2 code.
var ErrBadCountry = errors.New("store: countries must be ISO 3166-1 alpha-2 codes")

// countries is every officially assigned ISO 3166-1 alpha-2 code (249), lower
// case. Reserved and retired codes (uk, eu, su, xk, zz…) are not countries a
// store can sell to.
var countries = func() map[string]bool {
	m := map[string]bool{}
	for _, c := range strings.Fields(
		"ad ae af ag ai al am ao aq ar as at au aw ax az " +
			"ba bb bd be bf bg bh bi bj bl bm bn bo bq br bs bt bv bw by bz " +
			"ca cc cd cf cg ch ci ck cl cm cn co cr cu cv cw cx cy cz " +
			"de dj dk dm do dz " +
			"ec ee eg eh er es et " +
			"fi fj fk fm fo fr " +
			"ga gb gd ge gf gg gh gi gl gm gn gp gq gr gs gt gu gw gy " +
			"hk hm hn hr ht hu " +
			"id ie il im in io iq ir is it " +
			"je jm jo jp " +
			"ke kg kh ki km kn kp kr kw ky kz " +
			"la lb lc li lk lr ls lt lu lv ly " +
			"ma mc md me mf mg mh mk ml mm mn mo mp mq mr ms mt mu mv mw mx my mz " +
			"na nc ne nf ng ni nl no np nr nu nz " +
			"om " +
			"pa pe pf pg ph pk pl pm pn pr ps pt pw py " +
			"qa " +
			"re ro rs ru rw " +
			"sa sb sc sd se sg sh si sj sk sl sm sn so sr ss st sv sx sy sz " +
			"tc td tf tg th tj tk tl tm tn to tr tt tv tw tz " +
			"ua ug um us uy uz " +
			"va vc ve vg vi vn vu " +
			"wf ws " +
			"ye yt " +
			"za zm zw ") {
		m[c] = true
	}
	return m
}()

// NormalizeCountries lower-cases the store's countries and drops repeats, in
// order, or returns ErrBadCountry and leaves them as they were.
func (s *Store) NormalizeCountries() error {
	out := make([]string, 0, len(s.Countries))
	seen := map[string]bool{}
	for _, c := range s.Countries {
		c = strings.ToLower(strings.TrimSpace(c))
		if !countries[c] {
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
