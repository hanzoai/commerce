// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/source/hub"
)

// The export of a data request: GET /export?request=<id> signs the person in,
// and the callback hands the data to an administrator of the organization that
// holds it, until the request expires.

const expired = "This link has expired. Start again from the app."

func (s *Service) live(c *zip.Ctx, id string) (*hub.DataRequest, bool) {
	r, err := hub.GetDataRequest(c.Context(), id)
	return r, err == nil && s.now().Sub(r.Asked) <= hub.DataRequestTime
}

func (s *Service) handleExport(c *zip.Ctx) error {
	r, ok := s.live(c, c.Query("request"))
	at, issuer := s.Config.issuer()
	apps := s.Config.apps(c.Context())
	if !ok || !issuer || len(apps) == 0 {
		return page(c, http.StatusNotFound, map[string]any{"Message": expired})
	}
	address, _, err := s.authorize(link{Shop: r.Shop, App: apps[0].ID, Export: r.Id()}, apps[0], at,
		s.redirectURI(c, "export"))
	if err != nil {
		return page(c, http.StatusInternalServerError, map[string]any{"Message": "Try again in a moment."})
	}
	return c.Redirect(http.StatusFound, address)
}

// export answers the data of request id to who, when they administer the
// organization that holds it: that shop's records of that customer.
func (s *Service) export(c *zip.Ctx, id string, who signer) error {
	ctx := c.Context()
	r, ok := s.live(c, id)
	if !ok {
		return page(c, http.StatusNotFound, map[string]any{"Message": expired})
	}
	if !slices.Contains(who.Orgs, r.OrgId) {
		return page(c, http.StatusForbidden, map[string]any{"Message": notAdmin})
	}
	orders := []string{}
	if r.Orders != "" {
		orders = strings.Split(r.Orders, ",")
	}
	data, err := s.Engine.ExportCustomer(ctx, r.OrgId, r.SourceId, r.Customer, r.Email, orders...)
	if err != nil {
		log.Warn("shopify: export of %s for %s: %v", id, r.OrgId, err, ctx)
		return page(c, http.StatusInternalServerError, map[string]any{"Message": "Try again in a moment."})
	}
	body, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	log.Info("audit: %s (%s) took the data of request %s for %s", who.Person, who.Email, id, r.OrgId, ctx)
	c.SetHeader("Content-Type", "application/json")
	c.SetHeader("Content-Disposition", `attachment; filename="customer-data.json"`)
	c.SetHeader("Cache-Control", "no-store")
	return c.Bytes(http.StatusOK, body)
}
