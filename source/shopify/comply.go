// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/source/hub"
)

// privacyRequest is one of Shopify's three privacy webhooks. Shop is the one
// the signed body names, never the header.
type privacyRequest struct {
	Topic, Shop, Customer, Email string
	Orders                       []string
}

// comply carries a privacy request to every organization that has held the
// shop: a customer's erasure reaches each, whoever holds the shop today. src is
// the shop's present connection, nil for a shop unknown.
func (s *Service) comply(ctx context.Context, src *hub.StoreSource, q privacyRequest) (map[string]any, error) {
	if !hub.IsShopifyShop(q.Shop) {
		return map[string]any{"ignored": "no shop named"}, nil
	}
	linked := src != nil && src.OrgId != "" && src.Shop == q.Shop
	holders, err := hub.ShopHolders(ctx, q.Shop)
	if err != nil {
		return nil, err
	}
	current := func(h *hub.ShopHolder) bool { return linked && h.OrgId == src.OrgId && h.SourceId == src.SourceId }
	if linked && !slices.ContainsFunc(holders, current) {
		holders = append(holders, &hub.ShopHolder{Shop: q.Shop, OrgId: src.OrgId, SourceId: src.SourceId})
	}
	out, erased := map[string]any{}, 0
	var failed []error
	for _, h := range holders {
		var err error
		switch q.Topic {
		case "customers/redact":
			var n int
			n, err = s.Engine.EraseCustomer(ctx, h.OrgId, h.SourceId, q.Customer, q.Email, q.Orders...)
			erased += n
			out["erased"] = erased
		case "customers/data_request":
			// Shopify discards the answer: the log names who holds data to give.
			log.Info("audit: customer data request for %s, held by %s", q.Shop, h.OrgId, ctx)
			if current(h) {
				out["export"], err = s.Engine.ExportCustomer(ctx, h.OrgId, h.SourceId, q.Customer, q.Email)
			}
		case "shop/redact":
			if err = s.Engine.PurgeSource(ctx, h.OrgId, h.SourceId); err == nil && current(h) {
				err = hub.DisconnectSource(ctx, h.OrgId, h.SourceId, hub.StatusUninstalled)
			}
		}
		if err != nil {
			// The rest still get theirs; Shopify delivers this again.
			failed = append(failed, fmt.Errorf("%s: %w", h.OrgId, err))
		}
	}
	return out, errors.Join(failed...)
}
