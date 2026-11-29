// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"net/http"

	"github.com/zap-proto/zip"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/middleware"
	"github.com/hanzoai/commerce/models/store"
	"github.com/hanzoai/commerce/util/json"
	"github.com/hanzoai/commerce/util/rest"
)

// createStore is the store kind's REST create: the generic one, except that a
// store's currency is decided here and never left to a default. The request's
// currency is kept; with none, the org's configured currency is the store's; with
// neither, the store is refused (409 currency_required), as provisioning refuses
// one (store.EnsureDefault). The generic create used to let Defaults() make it USD.
func createStore(api *rest.Rest) zip.Handler {
	return func(c *zip.Ctx) error {
		if !api.CheckPermissions(c, "create") {
			return nil
		}
		org, ok := middleware.GetOrganizationOK(c)
		if !ok {
			return c.JSON(http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		}

		// The same per-org store the generic create binds (rest.newEntity).
		s := store.New(datastore.NewNamespaced(c.Context()))
		if err := json.DecodeBytes(c.Body(), s); err != nil {
			return api.Fail(c, http.StatusBadRequest, "Failed decode request body", err)
		}
		if s.Currency == "" {
			s.Currency = org.Currency
		}
		if s.Currency == "" {
			return currencyRequired(c)
		}
		if err := s.Create(); err != nil {
			return api.Fail(c, http.StatusInternalServerError, "Failed to create store", err)
		}
		c.SetHeader("Location", c.Path()+"/"+s.Id())
		return api.Render(c, http.StatusCreated, s)
	}
}

// currencyRequired is the one refusal of a store that would have no currency.
func currencyRequired(c *zip.Ctx) error {
	return c.JSON(http.StatusConflict, map[string]string{
		"error":   "currency_required",
		"message": "set the organization's currency before its store is created",
	})
}
