// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/idempotencykey"
	"hanzo.ai/commerce/source/hub"
)

// Topics are subscribed for each store by the reconcile (ensureWebhooks). The
// privacy topics customers/data_request, customers/redact and shop/redact are
// named in the app's configuration. Deliveries repeat and arrive in any order,
// so every handler is safe to run again and on stale data.
var Topics = []string{
	"PRODUCTS_CREATE", "PRODUCTS_UPDATE", "PRODUCTS_DELETE",
	"COLLECTIONS_CREATE", "COLLECTIONS_UPDATE", "COLLECTIONS_DELETE",
	"INVENTORY_LEVELS_UPDATE",
	"ORDERS_PAID", "ORDERS_UPDATED", "ORDERS_CANCELLED", "ORDERS_DELETE",
	"REFUNDS_CREATE", "FULFILLMENTS_CREATE", "FULFILLMENTS_UPDATE",
	"CUSTOMERS_CREATE", "CUSTOMERS_UPDATE", "CUSTOMERS_DELETE", "CUSTOMERS_EMAIL_MARKETING_CONSENT_UPDATE",
	"DISCOUNTS_CREATE", "DISCOUNTS_UPDATE", "DISCOUNTS_DELETE",
	"APP_UNINSTALLED", "APP_SUBSCRIPTIONS_UPDATE", "BULK_OPERATIONS_FINISH",
}

// authentic reports whether the delivery is signed for src, and returns the
// source it may act on. The app's secret is shared by every install, so it
// speaks only for a store Shopify vouched for when it was connected; a source's
// own webhook secret speaks only for that source.
func (s *Service) authentic(ctx context.Context, src *hub.StoreSource, signature string, body []byte) (*hub.StoreSource, bool) {
	if src != nil && src.SealedCredential != "" {
		creds, err := hub.OpenCredentials(ctx, src.OrgId, src.SourceId, src.SealedCredential)
		if err == nil && creds.WebhookSecret != "" && VerifyWebhookHMAC(signature, body, creds.WebhookSecret) {
			return src, true
		}
	}
	// A connected shop is heard from its own app only; one no app holds yet,
	// from any of them.
	for _, app := range s.Config.apps(ctx) {
		if src != nil && src.Status == hub.StatusActive && src.App != "" && src.App != app.ID {
			continue
		}
		if VerifyWebhookHMAC(signature, body, app.Secrets...) {
			return src, true
		}
	}
	return nil, false
}

func (s *Service) handleWebhook(c *zip.Ctx) error {
	ctx := c.Context()
	rawBody := c.Body()
	shopHdr := strings.ToLower(strings.TrimSpace(c.Header("X-Shopify-Shop-Domain")))
	topic := strings.ToLower(strings.TrimSpace(c.Header("X-Shopify-Topic")))
	webhookID := strings.TrimSpace(c.Header("X-Shopify-Webhook-Id"))

	var held *hub.StoreSource
	if shopHdr != "" {
		held, _ = hub.LookupByShop(ctx, hub.ProviderShopify, shopHdr)
	}
	// Mandatory Shopify App Store compliance: 401 on missing or invalid HMAC!
	src, ok := s.authentic(ctx, held, c.Header("X-Shopify-Hmac-Sha256"), rawBody)
	if !ok {
		return c.JSON(http.StatusUnauthorized, map[string]any{"error": "invalid webhook hmac"})
	}

	// Deduplicate webhook deliveries by X-Shopify-Webhook-Id in the system store.
	var guard *idempotencykey.IdempotencyKey
	if webhookID != "" {
		rec, replay, err := idempotencykey.Begin(hub.SystemDB(ctx), "shopify-webhook", shopHdr+":"+webhookID)
		if err != nil {
			return c.JSON(http.StatusServiceUnavailable, map[string]any{"error": "guard unavailable"})
		}
		if replay {
			// Still running is not done: Shopify must try again.
			if rec.Status != idempotencykey.StatusCompleted {
				return c.JSON(http.StatusServiceUnavailable, map[string]any{"error": "delivery in progress"})
			}
			return c.JSON(http.StatusOK, map[string]any{"ok": true, "duplicate": true})
		}
		guard = rec
	}

	out, err := s.apply(ctx, src, topic, rawBody)
	if err != nil {
		// Give the guard up, or Shopify's retry would be taken for a duplicate
		// and the event lost.
		if guard != nil {
			_ = guard.Delete()
		}
		log.Warn("shopify: %s for %s: %v", topic, shopHdr, err, ctx)
		return c.JSON(http.StatusInternalServerError, map[string]any{"error": "not applied"})
	}
	if guard != nil {
		_ = idempotencykey.Complete(guard, "ok")
	}
	if out == nil {
		out = map[string]any{}
	}
	out["ok"] = true
	return c.JSON(http.StatusOK, out)
}

// apply records one verified delivery. An error has Shopify deliver it again.
func (s *Service) apply(ctx context.Context, src *hub.StoreSource, topic string, body []byte) (map[string]any, error) {
	var ref struct {
		ID              any                 `json:"id"`
		ShopDomain      string              `json:"shop_domain"`
		MyshopifyDomain string              `json:"myshopify_domain"`
		OrdersToRedact  []any               `json:"orders_to_redact"`
		GID             string              `json:"admin_graphql_api_id"`
		OrderID         any                 `json:"order_id"`
		InventoryItemID any                 `json:"inventory_item_id"`
		Status          string              `json:"status"`
		TrackingCompany string              `json:"tracking_company"`
		TrackingNumber  string              `json:"tracking_number"`
		TrackingURL     string              `json:"tracking_url"`
		UpdatedAt       string              `json:"updated_at"`
		Transactions    []refundTransaction `json:"transactions"`
		Customer        struct {
			ID    any    `json:"id"`
			Email string `json:"email"`
		} `json:"customer"`
		AppSubscription struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"app_subscription"`
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber()
	_ = dec.Decode(&ref) // the typed cases below decode and refuse for themselves
	linked := src != nil && src.OrgId != ""

	// The topic header is not signed. What destroys also needs the signed body
	// to name this shop.
	if linked && (topic == "shop/redact" || topic == "app/uninstalled") &&
		!strings.EqualFold(ref.ShopDomain, src.Shop) && !strings.EqualFold(ref.MyshopifyDomain, src.Shop) {
		return map[string]any{"ignored": "not this shop"}, nil
	}

	// Compliance topics succeed even when the shop is already unlinked.
	switch topic {
	case "customers/data_request":
		if !linked {
			return nil, nil
		}
		data, err := s.Engine.ExportCustomer(ctx, src.OrgId, src.SourceId, stringifyID(ref.Customer.ID), ref.Customer.Email)
		return map[string]any{"export": data}, err
	case "customers/redact":
		if !linked {
			return nil, nil
		}
		orders := make([]string, len(ref.OrdersToRedact))
		for i, id := range ref.OrdersToRedact {
			orders[i] = stringifyID(id)
		}
		n, err := s.Engine.EraseCustomer(ctx, src.OrgId, src.SourceId, stringifyID(ref.Customer.ID), ref.Customer.Email, orders...)
		return map[string]any{"erased": n}, err
	case "shop/redact":
		if !linked {
			return nil, nil
		}
		if err := s.Engine.PurgeSource(ctx, src.OrgId, src.SourceId); err != nil {
			return nil, err
		}
		return nil, hub.DisconnectSource(ctx, src.OrgId, src.SourceId, hub.StatusUninstalled)
	case "app/uninstalled":
		if !linked {
			return nil, nil
		}
		return nil, hub.DisconnectSource(ctx, src.OrgId, src.SourceId, hub.StatusUninstalled)
	}

	if !linked || src.Status != hub.StatusActive {
		return map[string]any{"ignored": "unlinked"}, nil
	}
	if !hub.CanIngest(src) {
		return map[string]any{"ignored": "not read"}, nil
	}
	org, source := src.OrgId, src.SourceId

	switch topic {
	case "app_subscriptions/update":
		return nil, hub.Update(ctx, org, source, func(s *hub.StoreSource) {
			s.PlanHandle = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(ref.AppSubscription.Name), " ", "_"))
			s.PlanActive = strings.EqualFold(ref.AppSubscription.Status, "ACTIVE")
		})

	case "bulk_operations/finish":
		return nil, hub.Update(ctx, org, source, func(now *hub.StoreSource) { now.LastSyncedAt = s.now().UTC() })

	case "products/create", "products/update":
		cp, err := NormalizeProduct(body, src.Currency)
		if err != nil {
			return nil, err
		}
		creds, err := s.credentials(ctx, src)
		if err != nil {
			return nil, err
		}
		if err := s.Driver.untracked(ctx, src, creds.AccessToken, &cp); err != nil {
			return nil, err
		}
		_, echo, err := s.Engine.IngestProduct(ctx, org, source, cp)
		return map[string]any{"echo": echo}, err

	case "orders/paid", "orders/updated", "orders/cancelled":
		co, err := NormalizeOrder(body, src.Currency)
		if err != nil {
			return nil, err
		}
		_, echo, err := s.Engine.IngestOrder(ctx, org, source, co)
		return map[string]any{"echo": echo}, err

	case "refunds/create":
		amount := refundTotal(ref.Transactions, src.Currency)
		return nil, s.Engine.ApplyRefund(ctx, org, source, stringifyID(ref.OrderID), stringifyID(ref.ID), amount)

	case "fulfillments/create", "fulfillments/update":
		status := strings.ToLower(ref.Status)
		return nil, s.Engine.ApplyFulfillment(ctx, org, source, hub.ExternalFulfillment{
			OrderExternalId: stringifyID(ref.OrderID),
			Id:              stringifyID(ref.ID),
			Cancelled:       status == "cancelled" || status == "error" || status == "failure",
			Carrier:         ref.TrackingCompany,
			TrackingNumber:  ref.TrackingNumber,
			TrackingURL:     ref.TrackingURL,
			UpdatedAt:       parseTime(ref.UpdatedAt),
		})

	case "inventory_levels/update":
		creds, err := s.credentials(ctx, src)
		if err != nil {
			return nil, err
		}
		variant, qty, err := s.Driver.stockOfItem(ctx, src, creds.AccessToken, stringifyID(ref.InventoryItemID))
		if err != nil || variant == "" {
			return nil, err
		}
		return nil, s.Engine.SetStockFromSource(ctx, org, source, variant, qty)

	case "collections/create", "collections/update":
		creds, err := s.credentials(ctx, src)
		if err != nil {
			return nil, err
		}
		cc, err := s.Driver.collection(ctx, src, creds.AccessToken, stringifyID(ref.ID))
		if err != nil {
			return nil, err
		}
		_, echo, err := s.Engine.IngestCollection(ctx, org, source, cc)
		return map[string]any{"echo": echo}, err

	case "discounts/create", "discounts/update":
		creds, err := s.credentials(ctx, src)
		if err != nil {
			return nil, err
		}
		c, ok, err := s.Driver.discountOf(ctx, src, creds.AccessToken, ref.GID)
		if err != nil || !ok {
			return nil, err
		}
		_, echo, err := s.Engine.IngestCoupon(ctx, org, source, c)
		return map[string]any{"echo": echo}, err
	case "discounts/delete":
		return nil, s.Engine.DeleteExternalEntity(ctx, org, source, hub.EntityCoupon, stripGID(ref.GID))

	case "products/delete":
		return nil, s.Engine.DeleteExternalEntity(ctx, org, source, hub.EntityProduct, stringifyID(ref.ID))
	case "collections/delete":
		return nil, s.Engine.DeleteExternalEntity(ctx, org, source, hub.EntityCollection, stringifyID(ref.ID))
	case "orders/delete":
		return nil, s.Engine.DeleteExternalEntity(ctx, org, source, hub.EntityOrder, stringifyID(ref.ID))

	case "customers/create", "customers/update", "customers_email_marketing_consent/update":
		cc, err := NormalizeCustomer(body)
		if err != nil {
			return nil, err
		}
		_, echo, err := s.Engine.IngestCustomer(ctx, org, source, cc)
		return map[string]any{"echo": echo}, err

	case "customers/delete":
		return nil, s.Engine.DeleteExternalEntity(ctx, org, source, hub.EntityCustomer, stringifyID(ref.ID))
	}
	return nil, nil
}

func (s *Service) handleFlow(c *zip.Ctx) error {
	ctx := c.Context()
	rawBody := c.Body()

	var payload struct {
		ShopDomain  string `json:"shopify_domain"`
		Handle      string `json:"handle"`
		ActionRunID string `json:"action_run_id"`
		Properties  struct {
			CustomerID string `json:"customer_id"`
		} `json:"properties"`
	}
	_ = json.Unmarshal(rawBody, &payload)

	var held *hub.StoreSource
	if payload.ShopDomain != "" {
		held, _ = hub.LookupByShop(ctx, hub.ProviderShopify, strings.ToLower(payload.ShopDomain))
	}
	src, ok := s.authentic(ctx, held, c.Header("X-Shopify-Hmac-Sha256"), rawBody)
	if !ok {
		return c.JSON(http.StatusUnauthorized, map[string]any{"error": "invalid flow hmac"})
	}
	if payload.ActionRunID != "" {
		rec, replay, err := idempotencykey.Begin(hub.SystemDB(ctx), "shopify-flow", payload.ActionRunID)
		if err != nil {
			return c.JSON(http.StatusServiceUnavailable, map[string]any{"error": "guard unavailable"})
		}
		if replay {
			return c.JSON(http.StatusOK, map[string]any{"ok": true, "duplicate": true})
		}
		defer func() { _ = idempotencykey.Complete(rec, "ok") }()
	}
	if src == nil || src.OrgId == "" || src.Status != hub.StatusActive {
		return c.JSON(http.StatusOK, map[string]any{"ok": true, "ignored": "unlinked"})
	}
	if payload.Handle == "" || payload.Handle == "hanzo-send-customer" {
		creds, err := s.credentials(ctx, src)
		if err == nil && payload.Properties.CustomerID != "" {
			if cc, err := s.Driver.FetchCustomer(ctx, src, creds, payload.Properties.CustomerID); err == nil {
				_, _, _ = s.Engine.IngestCustomer(ctx, src.OrgId, src.SourceId, cc)
			}
		}
	}
	return c.JSON(http.StatusOK, map[string]any{"ok": true})
}
