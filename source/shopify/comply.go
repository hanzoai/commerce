// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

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
			err = s.redactShop(ctx, src, h, current(h))
		}
		if err != nil {
			// The rest still get theirs; Shopify delivers this again.
			failed = append(failed, fmt.Errorf("%s: %w", h.OrgId, err))
		}
	}
	return out, errors.Join(failed...)
}

// returnedWithin is how long after a connection a shop/redact must be for an
// earlier one: Shopify sends it 48 hours after an uninstall.
const returnedWithin = 48 * time.Hour

// redactShop erases what h holds of a shop that removed the app. Shopify sends
// this 48 hours afterwards, by which time the shop may be back: a present
// connection is left alone, and only what an earlier one held goes.
func (s *Service) redactShop(ctx context.Context, src *hub.StoreSource, h *hub.ShopHolder, current bool) error {
	if current && src.Status == hub.StatusActive {
		back, err := s.returned(ctx, src)
		if err != nil {
			return err
		}
		if back {
			return s.Engine.PurgeBefore(ctx, h.OrgId, h.SourceId, src.ConnectedAt)
		}
	}
	if err := s.Engine.PurgeSource(ctx, h.OrgId, h.SourceId); err != nil || !current {
		return err
	}
	return hub.DisconnectSource(ctx, h.OrgId, h.SourceId, hub.StatusUninstalled)
}

// returned reports that the app is installed now: the connection is newer than
// an uninstall heard of or than a redact can be, or the shop answers its token.
// Unknown is an error, and Shopify asks again.
func (s *Service) returned(ctx context.Context, src *hub.StoreSource) (bool, error) {
	if !src.UninstalledAt.IsZero() && src.ConnectedAt.After(src.UninstalledAt) || time.Since(src.ConnectedAt) < returnedWithin {
		return true, nil
	}
	creds, err := s.credentials(ctx, src)
	if errors.Is(err, hub.ErrReconnect) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	err = s.Driver.GraphQL(ctx, src, creds.AccessToken, `query installed { shop { myshopifyDomain } }`, nil, &struct{}{})
	if errors.Is(err, errUnauthorized) {
		return false, nil
	}
	return err == nil, err
}
