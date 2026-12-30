package store

import (
	"context"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/page"
)

// checkout asks the buyer to accept these, so no store is paid without them.
var requiredPages = []string{"terms-of-service", "privacy-policy"}

// payable reports whether org's shoppers may pay here: checkout is on and the
// pages they accept by paying are published.
func payable(ctx context.Context, org *organization.Organization) bool {
	if !nativeCheckout(org) {
		return false
	}
	db := datastore.NewNamespaced(org.Namespaced(ctx))
	var all []*page.Page
	if _, err := page.Query(db).GetAll(&all); err != nil {
		return false
	}
	have := map[string]bool{}
	for _, p := range all {
		if p.Published && !p.Deleted {
			have[p.Handle] = true
		}
	}
	for _, handle := range requiredPages {
		if !have[handle] {
			return false
		}
	}
	return true
}
