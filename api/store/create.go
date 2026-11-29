// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"net/http"

	"github.com/zap-proto/zip"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/middleware"
	"github.com/hanzoai/commerce/models/store"
	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/util/json"
	"github.com/hanzoai/commerce/util/rest"
)

// The store kind's REST writes are the generic ones (util/rest create, update,
// patch), except that a store's currency is decided here and never left to a
// default: the request's currency is kept; with none, the org's configured
// currency is the store's; with neither, the write is refused (409
// currency_required), as provisioning refuses one (store.EnsureDefault). The
// generic writes built the store through Defaults(), which used to make it USD.

// createStore is POST /store.
func createStore(api *rest.Rest) zip.Handler {
	return func(c *zip.Ctx) error {
		if !api.CheckPermissions(c, "create") {
			return nil
		}
		s, err := decodeStore(c, api, "")
		if s == nil {
			return err
		}
		if err := s.Create(); err != nil {
			return api.Fail(c, http.StatusInternalServerError, "Failed to create store", err)
		}
		c.SetHeader("Location", c.Path()+"/"+s.Id())
		return api.Render(c, http.StatusCreated, s)
	}
}

// updateStore is PUT /store/:id, which replaces the store.
func updateStore(api *rest.Rest) zip.Handler {
	return func(c *zip.Ctx) error {
		if !api.CheckPermissions(c, "update") {
			return nil
		}
		s, err := decodeStore(c, api, c.Param(api.ParamId))
		if s == nil {
			return err
		}
		if err := s.Update(); err != nil {
			return api.Fail(c, http.StatusInternalServerError, "Failed to update store", err)
		}
		return api.Render(c, http.StatusOK, s)
	}
}

// patchStore is PATCH /store/:id, which decodes the request over the stored store.
func patchStore(api *rest.Rest) zip.Handler {
	return func(c *zip.Ctx) error {
		if !api.CheckPermissions(c, "patch") {
			return nil
		}
		org, ok := middleware.GetOrganizationOK(c)
		if !ok {
			return unauthorized(c)
		}
		id := c.Param(api.ParamId)
		s := store.New(datastore.NewNamespaced(c.Context()))
		if err := s.GetById(id); err != nil {
			return api.Fail(c, http.StatusNotFound, "No store found with id: "+id, err)
		}
		if err := json.DecodeBytes(c.Body(), s); err != nil {
			return api.Fail(c, http.StatusBadRequest, "Failed decode request body", err)
		}
		if !decideCurrency(s, org.Currency) {
			return currencyRequired(c)
		}
		if err := s.Update(); err != nil {
			return api.Fail(c, http.StatusInternalServerError, "Failed to update store", err)
		}
		return api.Render(c, http.StatusOK, s)
	}
}

// decodeStore builds the request's store in the caller org's own store (the
// binding rest.newEntity gives the generic writes) with its currency decided.
// id, when set, names the existing store a PUT replaces. A nil store means the
// answer has been written and err is what to return.
func decodeStore(c *zip.Ctx, api *rest.Rest, id string) (*store.Store, error) {
	org, ok := middleware.GetOrganizationOK(c)
	if !ok {
		return nil, unauthorized(c)
	}
	s := store.New(datastore.NewNamespaced(c.Context()))
	if id != "" {
		key, ok, err := s.IdExists(id)
		if !ok {
			if err != nil {
				return nil, api.Fail(c, http.StatusInternalServerError, "Failed to retrieve key for "+id, err)
			}
			return nil, api.Fail(c, http.StatusNotFound, "No store found with id: "+id, err)
		}
		s.SetKey(key)
	}
	if err := json.DecodeBytes(c.Body(), s); err != nil {
		return nil, api.Fail(c, http.StatusBadRequest, "Failed decode request body", err)
	}
	if !decideCurrency(s, org.Currency) {
		return nil, currencyRequired(c)
	}
	return s, nil
}

// decideCurrency gives a store with no currency the org's, and reports whether
// the store now has one.
func decideCurrency(s *store.Store, org currency.Type) bool {
	if s.Currency == "" {
		s.Currency = org
	}
	return s.Currency != ""
}

func unauthorized(c *zip.Ctx) error {
	return c.JSON(http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
}

// currencyRequired is the one refusal of a store that would have no currency.
func currencyRequired(c *zip.Ctx) error {
	return c.JSON(http.StatusConflict, map[string]string{
		"error":   "currency_required",
		"message": "name the store's currency, or set the organization's before its store is created",
	})
}
