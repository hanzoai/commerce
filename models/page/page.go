// Package page is a merchant's own written page: a policy, a contact page. The
// storefront serves only published ones and writes none of their words.
package page

import (
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/mixin"
	"hanzo.ai/commerce/util/val"
	"hanzo.ai/orm"
)

func init() { orm.Register[Page]("page") }

type Page struct {
	mixin.Model[Page]

	// Handle is the page's address, e.g. "privacy-policy".
	Handle string `json:"handle"`
	Title  string `json:"title"`
	// Body is plain text; line breaks are kept.
	Body string `datastore:",noindex" json:"body"`
	// Published pages are public. A new page is not.
	Published bool `json:"published"`
}

func (p *Page) Validator() *val.Validator {
	return val.New().
		Check("Handle").Exists().
		Check("Title").Exists().
		Check("Body").Exists()
}

// New creates a Page wired to the given datastore.
func New(db *datastore.Datastore) *Page {
	p := new(Page)
	p.Init(db)
	return p
}

// Query returns a datastore query for pages.
func Query(db *datastore.Datastore) datastore.Query {
	return db.Query("page")
}
