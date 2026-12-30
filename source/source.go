// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

// Package source mounts Hanzo Commerce's multi-store bidirectional storefront
// connectors under source/* of the host's API group (/v1 standalone):
//   - source/sources       (1 Org : N StoreSource CRUD, health & reconcile)
//   - source/publish/:kind (canonical catalog/coupon/inventory/fulfillment/refund/consent fan-out)
//   - source/shopify/*     (App Home, session JWT, IAM link/callback, pixel, webhooks, Flow, GraphQL 2026-10)
//   - source/woocommerce/* (connect, signed ingest/sync/webhook, GDPR export/erase, outbound push/pull)
//
// # Checkout for a store that sells on Shopify
//
// What a storefront may rely on:
//
//   - POST checkout/sessions {cartId, sourceId?, couponCode?, customer.email?},
//     by the cart's owner (publishable key or the storefront's host, plus the
//     X-Cart-Token secret), answers {checkoutUrl, sessionId: cartId} with
//     Shopify's hosted checkout. A line Shopify cannot sell answers 409 naming
//     it, and no address is given.
//   - GET store/orders/<cartId> answers 202 {order: null, status: "pending"}
//     from that moment until Shopify reports the order paid, and 200 {order}
//     after. Before any session it answers 404.
//   - The IAM subject of a shopper signed in when the session starts is kept by
//     commerce, never sent to Shopify, and stamped on the order (order.UserId).
//     A guest's order carries none.
//   - No native payment answers for such a store.
//
// Field ownership and the write switches are in source/hub/owner.go. Orders are
// never written to Shopify.
//
// # History and lost webhooks
//
// POST source/sources/:id/reconcile imports what the store already holds (the
// catalog, discount codes, customers, and 60 days of orders, older ones with
// read_all_orders) and, once that is done, repairs what never arrived. It runs
// behind the request; progress is on the source. The same runs every 15 minutes.
//
// # Coming back after paying
//
// Shopify does not send the buyer back. They stay on its order page and get its
// email. Two things bring them to the storefront, and neither is built here:
//
//   - The shop's own theme redirects. Checkout moves to a subdomain that is the
//     Online Store's primary domain, the main domain points at the storefront,
//     and a redirect theme is published, so a visit to a shop page lands on the
//     storefront. It needs the merchant's domain and theme settings, on any
//     plan (shopify.dev/docs/storefronts/headless/hydrogen/migrate/redirect-traffic).
//     It redirects when the buyer goes on to the shop, not by itself.
//   - A link on the thank-you and order status pages, from an app block, which
//     stores on Basic and above may add
//     (help.shopify.com/en/manual/checkout-settings/customize-checkout-configurations/checkout-apps).
//     It is a separate deliverable: a Shopify app extension project.
//
// Either way the storefront keeps the cart id, and GET store/orders/<cartId>
// shows the order whenever the buyer next comes.
package source

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/coupon"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
	"hanzo.ai/commerce/source/woocommerce"
)

// Bundle holds a wired multi-store Engine plus its Shopify and WooCommerce services.
type Bundle struct {
	Engine      *hub.Engine
	Shopify     *shopify.Service
	WooCommerce *woocommerce.Service
}

var defaultBundle = NewBundle(shopify.Config{}, hub.Default(), nil)

// Default returns the process-wide multi-store Bundle.
func Default() *Bundle { return defaultBundle }

// NewBundle constructs an isolated Bundle (used both in production and in multi-store tests).
func NewBundle(shCfg shopify.Config, engine *hub.Engine, httpClient *http.Client) *Bundle {
	if engine == nil {
		engine = hub.NewEngine()
	}
	return &Bundle{
		Engine:      engine,
		Shopify:     shopify.NewService(shCfg, engine, httpClient),
		WooCommerce: woocommerce.NewService(engine, httpClient),
	}
}

// Mount registers /source/* onto a /v1 group.
func (b *Bundle) Mount(v1 *zip.Group) {
	grp := v1.Group("/source")
	grp.Use(middleware.RequestContext())
	grp.Use(middleware.AccessControl("*"))

	hub.MountRoutes(grp, b.Engine)
	b.Shopify.MountRoutes(grp)
	b.WooCommerce.MountRoutes(grp)
}

// Route mounts the default multi-store Bundle onto the /v1 router group.
func Route(v1 *zip.Group) {
	defaultBundle.Mount(v1)
	sweeping.Do(func() { go sweep(defaultBundle.Engine, sweepEvery) })
}

// sweepEvery is how often each connected store is compared with what commerce
// holds, since a webhook can be lost.
const sweepEvery = 15 * time.Minute

var sweeping sync.Once

func sweep(engine *hub.Engine, every time.Duration) {
	for range time.Tick(every) {
		engine.Sweep(context.Background())
	}
}

// SyncCanonicalProductByID loads a persisted canonical Product in orgID and fans it
// out to all publish-enabled StoreSources in that org.
func SyncCanonicalProductByID(ctx context.Context, engine *hub.Engine, orgID, productID string) {
	if engine == nil {
		engine = hub.Default()
	}
	orgID = strings.TrimSpace(orgID)
	productID = strings.TrimSpace(productID)
	if orgID == "" || productID == "" {
		return
	}
	orgDB, err := hub.OrgDB(ctx, orgID)
	if err != nil {
		return
	}
	p := product.New(orgDB)
	if err := p.GetById(productID); err != nil {
		return
	}
	cp := hub.CanonicalFromProduct(p, true, nil)
	_ = engine.FanOutProduct(ctx, orgID, "", cp)
}

// SyncCanonicalCouponByID loads a persisted canonical Coupon in orgID and fans it
// out to all publish-enabled StoreSources in that org.
func SyncCanonicalCouponByID(ctx context.Context, engine *hub.Engine, orgID, couponID string) {
	if engine == nil {
		engine = hub.Default()
	}
	orgID = strings.TrimSpace(orgID)
	couponID = strings.TrimSpace(couponID)
	if orgID == "" || couponID == "" {
		return
	}
	orgDB, err := hub.OrgDB(ctx, orgID)
	if err != nil {
		return
	}
	c := coupon.New(orgDB)
	if err := c.GetById(couponID); err != nil {
		return
	}
	_ = engine.FanOutCoupon(ctx, orgID, "", hub.CanonicalCoupon{
		CanonicalId: c.Id(),
		Code:        c.Code_,
		Name:        c.Name,
		Type:        string(c.Type),
		Amount:      c.Amount,
		Limit:       c.Limit,
		Once:        c.Once,
		Enabled:     c.Enabled,
	})
}

// ObserveCouponREST is route middleware on /v1/coupon that fans out newly created or
// updated canonical coupons to all connected bidirectional/publish_only stores in the org.
func ObserveCouponREST(c *zip.Ctx) error {
	method := c.Method()
	if err := c.Next(); err != nil {
		return err
	}
	if method != http.MethodPost && method != http.MethodPut && method != http.MethodPatch {
		return nil
	}
	if st := c.Fiber().Response().StatusCode(); st < 200 || st >= 300 {
		return nil
	}
	p := c.Path()
	if strings.HasSuffix(p, "/validate") || strings.HasSuffix(p, "/redeem") || strings.Contains(p, "/code") {
		return nil
	}
	orgID := hub.ResolveRequestOrg(c)
	if orgID == "" {
		return nil
	}
	couponID := strings.TrimSpace(c.Param("couponid"))
	if couponID == "" {
		loc := c.Fiber().GetRespHeader("Location")
		if i := strings.LastIndexByte(loc, '/'); i >= 0 {
			couponID = strings.TrimSpace(loc[i+1:])
		}
	}
	if couponID != "" {
		SyncCanonicalCouponByID(c.Context(), defaultBundle.Engine, orgID, couponID)
	}
	return nil
}
