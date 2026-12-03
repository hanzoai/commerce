// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"errors"
	"net/http"

	"github.com/zap-proto/zip"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/middleware"
	"github.com/hanzoai/commerce/models/store"
	"github.com/hanzoai/commerce/models/types/currency"
)

// getCurrent returns the authenticated org's default store. It resolves the store
// from the org's OWN namespaced datastore (NOT the shared system DB) and lazily
// provisions it on first use. The admin dashboard and the content storefront edge
// both call GET /store/current to resolve the active store id; reading the shared
// system DB always returned the phantom "default", which the storefront edge treats
// as unconfigured — so it skipped publishing every org's product Listing.headerImage.
//
// Every answer is the truth about this org's store: 401 with no org, 409
// currency_required when there is no currency to provision one in, 503
// {"status":"unavailable"} when it cannot be read or provisioned. It used to
// answer 200 with a made-up USD store, id "default", in each of those cases.
func getCurrent(c *zip.Ctx) error {
	org, ok := middleware.GetOrganizationOK(c)
	if !ok {
		return c.JSON(http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
	}

	// A selected store is explicit. Resolve it only inside this org's namespace;
	// a foreign id therefore cannot cross the tenant boundary.
	if c.Header("X-Store-Id") != "" {
		db := datastore.NewNamespaced(org.Namespaced(c.Context()))
		s, err := resolveStore(c, db)
		if err != nil || s == nil {
			return c.JSON(http.StatusNotFound, map[string]string{"error": "store not found"})
		}
		return c.JSON(http.StatusOK, map[string]any{"store": viewOf(c, s)})
	}

	// The org's own store, resolved-or-provisioned by the one core the plane op
	// also asks.
	s, err := Current(c.Context(), org)
	switch {
	case errors.Is(err, store.ErrNoCurrency):
		return currencyRequired(c)
	case err != nil:
		return c.JSON(http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
	}
	return c.JSON(http.StatusOK, map[string]any{"store": viewOf(c, s)})
}

// shopfront is the store as a caller that is not its admin sees it, such as a
// storefront holding the Published key: enough to sell from it, and none of its
// settings, listings, contacts or integration keys.
type shopfront struct {
	Id        string        `json:"id"`
	Name      string        `json:"name"`
	Slug      string        `json:"slug"`
	Currency  currency.Type `json:"currency"`
	Countries []string      `json:"countries"`
}

// viewOf is s whole for the org's admin, else its shopfront.
func viewOf(c *zip.Ctx, s *store.Store) any {
	if middleware.IsAdmin(c) {
		return s
	}
	countries := s.Countries
	if countries == nil {
		countries = []string{}
	}
	return shopfront{Id: s.Id_, Name: s.Name, Slug: s.Slug, Currency: s.Currency, Countries: countries}
}
