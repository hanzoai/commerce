package movie

import (
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/mixin"
	"hanzo.ai/commerce/util/val"
	"hanzo.ai/orm"

	. "hanzo.ai/commerce/types"
)

var kind = "movie"

var IgnoreFieldMismatch = datastore.IgnoreFieldMismatch

// Prune down since Product Listing has a lot of this info now

func init() { orm.Register[Movie]("movie") }

type Movie struct {
	mixin.Model[Movie]

	// Unique human readable id
	Slug string `json:"slug"`
	EIDR string `json:"eidr,omitempty"`
	IMDB string `json:"imdb,omitempty"`

	// Product Name
	Name string `json:"name"`

	// Product headline
	Headline string `json:"headline" datastore:",noindex"`

	// Product Excerpt
	Excerpt string `json:"excerpt" datastore:",noindex"`

	// Product Description
	Description string `json:"description" datastore:",noindex"`

	// Product Media
	Header      Media   `json:"header"`
	Image       Media   `json:"image"`
	Screenshots []Media `json:"screenshots"`
	Trailers    []Media `json:"trailers"`

	Cast []string `json:"cast"`
	Crew []string `json:"crew"`

	// Is the product available
	Available bool `json:"available"`

	// Is product hidden from users
	Hidden bool `json:"hidden"`
}

func (m *Movie) Validator() *val.Validator {
	return val.New().
		Check("Slug").Exists().
		Check("EIDR").Exists().
		Check("IMDB").Exists()
}

func (m *Movie) Load(ps []datastore.Property) (err error) {
	// Ensure we're initialized
	// A nil ps is the post-load hook db calls on an entity already read: defaults would overwrite it.
	if ps != nil {
		m.Defaults()
	}

	// Load supported properties
	if err = datastore.LoadStruct(m, ps); err != nil {
		return err
	}

	// Deserialize from datastore

	return err
}

func (m *Movie) Save() ([]datastore.Property, error) {

	// Save properties
	return datastore.SaveStruct(m)
}

func (m Movie) DisplayName() string {
	return DisplayTitle(m.Name)
}

func (m Movie) DisplayImage() Media {
	for _, media := range m.Screenshots {
		if media.Type == MediaImage {
			return media
		}
	}
	return Media{}
}

func (m *Movie) Defaults() {
}

func New(db *datastore.Datastore) *Movie {
	m := new(Movie)
	m.Init(db)
	m.Defaults()
	return m
}

func Query(db *datastore.Datastore) datastore.Query {
	return db.Query(kind)
}
