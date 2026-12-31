// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/source/hub"
)

var pkKeyRe = regexp.MustCompile(`^pk-[A-Za-z0-9_-]+$`)

// Service handles /v1/source/shopify/* endpoints and outbound Shopify sync.
type Service struct {
	Config Config
	Engine *hub.Engine
	Driver *Driver
	Now    func() time.Time
}

// NewService creates a Shopify source service and registers its OutboundDriver on engine.
func NewService(cfg Config, engine *hub.Engine, httpClient *http.Client) *Service {
	if engine == nil {
		engine = hub.Default()
	}
	drv := NewDriver(httpClient)
	drv.Config = cfg
	engine.RegisterDriver(drv)
	svc := &Service{
		Config: cfg,
		Engine: engine,
		Driver: drv,
		Now:    time.Now,
	}
	hub.SetReadOnlyGuard(hub.ProviderShopify, svc.checkReadOnlyToken)
	hub.SetShopVerifier(hub.ProviderShopify, svc.verifyShop)
	return svc
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// appID is the client id the app page is served for: the one Shopify names in
// the query, when it is held.
func (s *Service) appID(c *zip.Ctx) string {
	// Shopify opens the app with a session token in the query; an app's address
	// may also name it (?client_id=), which a second app's must.
	id := audience(c.Query("id_token"))
	if id == "" {
		id = c.Query("client_id")
	}
	app, ok := s.Config.app(c.Context(), id)
	if !ok {
		return ""
	}
	return app.ID
}

// standIn is the test double's admin of the shop the page is asked for, "" when
// Shopify is the real one.
func (s *Service) standIn(c *zip.Ctx) string {
	if shop := c.Query("shop"); s.Driver.Origin != "" && hub.IsShopifyShop(shop) {
		return s.Driver.base(shop)
	}
	return ""
}

// MountRoutes registers /v1/source/shopify/{app,session,link,callback,pixel,webhook,flow}.
func (s *Service) MountRoutes(group *zip.Group) {
	sh := group.Group("/shopify")
	// Every route here ends in an address a browser or Shopify is sent to.
	sh.Use(zip.Handler(func(c *zip.Ctx) error {
		if hub.PublicURL() == "" {
			return c.JSON(http.StatusServiceUnavailable, map[string]any{"message": "Shopify is not configured: this server was given no public address (commerce.EmbedConfig.PublicURL, or HANZO_API_BASE_URL)."})
		}
		return c.Next()
	}))

	// On this machine the test double is the admin that frames the app, and
	// serves what Shopify's CDN would.
	frames := "frame-ancestors https://admin.shopify.com https://*.myshopify.com"
	if s.Driver.Origin != "" {
		frames += " " + s.Driver.Origin
	}
	csp := func(c *zip.Ctx) {
		c.SetHeader("Content-Security-Policy", frames+";")
	}

	sh.Raw(http.MethodGet, "/app", func(c *zip.Ctx) error {
		csp(c)
		c.SetHeader("Content-Type", "text/html; charset=utf-8")
		return c.Bytes(http.StatusOK, []byte(renderAppIndex(s.appID(c), s.standIn(c))))
	})
	sh.Raw(http.MethodGet, "/app/app.js", func(c *zip.Ctx) error {
		csp(c)
		c.SetHeader("Content-Type", "application/javascript; charset=utf-8")
		return c.Bytes(http.StatusOK, []byte(appJS))
	})
	sh.Raw(http.MethodGet, "/app/view.js", func(c *zip.Ctx) error {
		csp(c)
		c.SetHeader("Content-Type", "application/javascript; charset=utf-8")
		return c.Bytes(http.StatusOK, []byte(viewJS))
	})

	sh.Raw(http.MethodPost, "/session", s.handleSession)
	sh.Raw(http.MethodGet, "/app/overview", s.handleOverview)
	sh.Raw(http.MethodPost, "/link", s.handleLink)
	sh.Raw(http.MethodGet, "/callback", s.handleCallback)
	sh.Raw(http.MethodPost, "/callback", s.handleConfirm)
	sh.Raw(http.MethodPost, "/pixel", s.handlePixel)
	sh.Raw(http.MethodDelete, "/pixel", s.handlePixelOff)
	sh.Raw(http.MethodPost, "/webhook", s.handleWebhook)
	sh.Raw(http.MethodPost, "/flow", s.handleFlow)
}

// verifyAppSession checks a session token with the secret of the app it names,
// and that the shop belongs to no other app.
func (s *Service) verifyAppSession(c *zip.Ctx) (*SessionClaims, string, error) {
	ctx := c.Context()
	rawTok := strings.TrimSpace(strings.TrimPrefix(c.Header("Authorization"), "Bearer "))
	app, ok := s.Config.app(ctx, audience(rawTok))
	if !ok {
		return nil, "", ErrBadToken
	}
	claims, err := VerifySessionToken(rawTok, app.ID, app.Secrets, s.now())
	if err != nil {
		return nil, "", err
	}
	if heldByAnother(ctx, claims.Shop, app.ID) {
		return nil, "", hub.ErrOtherApp
	}
	return claims, rawTok, nil
}

func refuseSession(c *zip.Ctx, err error) error {
	if errors.Is(err, hub.ErrOtherApp) {
		return c.JSON(http.StatusConflict, map[string]any{"message": "This store is connected through another app."})
	}
	return c.JSON(http.StatusUnauthorized, map[string]any{"message": "Invalid Shopify session token."})
}

func (s *Service) sessionStatusJSON(ctx context.Context, shop, clientID string, src *hub.StoreSource) map[string]any {
	storeSlug := strings.TrimSuffix(shop, ".myshopify.com")
	embedURL := ""
	if clientID != "" {
		embedURL = "https://" + shop + "/admin/themes/current/editor?context=apps&activateAppId=" + url.QueryEscape(clientID+"/hanzo")
	}
	plansURL := "https://admin.shopify.com/store/" + url.PathEscape(storeSlug) + "/charges/hanzo/pricing_plans"

	if src == nil || src.OrgId == "" || src.Status == hub.StatusUnlinked || src.Status == hub.StatusDisconnected || src.Status == hub.StatusUninstalled {
		return map[string]any{
			"shop":  shop,
			"org":   "",
			"pixel": false,
			"embed": embedURL,
			"plan":  map[string]any{"handle": "", "active": false},
			"plans": plansURL,
			"sync":  []any{},
		}
	}

	backfillStatus := src.LastBackfillStatus
	if backfillStatus == "" {
		backfillStatus = "PENDING" // until a reconcile has read the store
	}
	syncRows := []map[string]any{
		{"kind": "product", "status": backfillStatus, "count": src.ProductsRead, "written": src.ProductsWritten},
		{"kind": "customer", "status": backfillStatus, "count": src.CustomersRead, "written": src.CustomersWritten},
		{"kind": "order", "status": backfillStatus, "count": src.OrdersRead, "written": src.OrdersWritten},
	}
	return map[string]any{
		"shop":              shop,
		"org":               src.OrgId,
		"source_id":         src.SourceId,
		"sync_mode":         src.SyncMode,
		"stock_location_id": src.StockLocationId,
		"currency":          src.Currency,
		"pixel":             src.PixelKey != "",
		"embed":             embedURL,
		"plan": map[string]any{
			"handle": src.PlanHandle,
			"active": src.PlanActive,
		},
		"plans": plansURL,
		"sync":  syncRows,
		"counters": map[string]int{
			"products_read":     src.ProductsRead,
			"products_written":  src.ProductsWritten,
			"customers_read":    src.CustomersRead,
			"customers_written": src.CustomersWritten,
			"orders_read":       src.OrdersRead,
			"orders_written":    src.OrdersWritten,
			"inventory_written": src.InventoryWritten,
			"coupons_written":   src.CouponsWritten,
		},
	}
}

func (s *Service) handleSession(c *zip.Ctx) error {
	claims, rawJWT, err := s.verifyAppSession(c)
	if err != nil {
		return refuseSession(c, err)
	}
	ctx := c.Context()
	src, _ := hub.LookupByShop(ctx, hub.ProviderShopify, claims.Shop)
	// Only a connected store takes a token here: a disconnected or uninstalled
	// one is reconnected through /link, which states its mode again.
	if src != nil && src.OrgId != "" && src.Status == hub.StatusActive {
		if _, err := s.credentials(ctx, src); err != nil {
			if app, ok := s.Config.app(ctx, claims.Audience); ok {
				if tok, exErr := s.Driver.ExchangeOfflineToken(ctx, claims.Shop, app.ID, app.Secrets[0], rawJWT); exErr == nil {
					updated, err := hub.RegisterSource(ctx, hub.RegisterInput{
						OrgId:       src.OrgId,
						SourceId:    src.SourceId,
						Provider:    hub.ProviderShopify,
						Shop:        claims.Shop,
						Credentials: &tok,
						App:         claims.Audience,
						Proven:      true,
					})
					if err != nil {
						if errors.Is(err, hub.ErrTokenNotReadOnly) || errors.Is(err, hub.ErrTokenUnverified) {
							return s.refuseToken(c, err)
						}
						log.Warn("shopify: storing the offline token for %s: %v", claims.Shop, err)
					} else {
						src = updated
					}
				}
			}
		}
	}
	return c.JSON(http.StatusOK, s.sessionStatusJSON(ctx, claims.Shop, claims.Audience, src))
}

func (s *Service) handlePixel(c *zip.Ctx) error {
	claims, _, err := s.verifyAppSession(c)
	if err != nil {
		return refuseSession(c, err)
	}
	var req struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(c.Body(), &req); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]any{"message": "Invalid JSON body."})
	}
	pk := strings.TrimSpace(req.Key)
	if !pkKeyRe.MatchString(pk) {
		return c.JSON(http.StatusBadRequest, map[string]any{"message": "That is not a publishable pk- key."})
	}

	ctx := c.Context()
	src, err := hub.LookupByShop(ctx, hub.ProviderShopify, claims.Shop)
	if err != nil || src.OrgId == "" {
		return c.JSON(http.StatusConflict, map[string]any{"message": "Connect this store to a Hanzo account first."})
	}
	// Installing the pixel writes to the store (webPixelCreate/Update).
	if hub.CanPublish(src) && !hub.Allows(src, hub.OpPixel) {
		return c.JSON(http.StatusForbidden, map[string]any{"message": "Marketing writes are off for this store, so Hanzo does not install the pixel on it."})
	}
	if !hub.CanPublish(src) {
		return c.JSON(http.StatusForbidden, map[string]any{"message": "This store is connected read-only (" + src.SyncMode + "), so Hanzo does not install the pixel on it."})
	}
	creds, _ := s.credentials(ctx, src)
	pixelID, err := s.Driver.ActivatePixel(ctx, src, creds, pk)
	if err != nil {
		return c.JSON(http.StatusBadGateway, map[string]any{"message": err.Error()})
	}
	src.PixelKey = pk
	src.PixelExternalId = pixelID
	if err := hub.Update(ctx, src.OrgId, src.SourceId, func(now *hub.StoreSource) { now.PixelKey, now.PixelExternalId = pk, pixelID }); err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]any{"message": "Could not record the pixel."})
	}

	return c.JSON(http.StatusOK, s.sessionStatusJSON(ctx, claims.Shop, claims.Audience, src))
}

// handlePixelOff removes the web pixel from the shop. Stopping tracking needs
// no write switch: one that was switched off since must not keep it running.
// Off is recorded only once Shopify says the pixel is gone.
func (s *Service) handlePixelOff(c *zip.Ctx) error {
	claims, _, err := s.verifyAppSession(c)
	if err != nil {
		return refuseSession(c, err)
	}
	ctx := c.Context()
	src, err := hub.LookupByShop(ctx, hub.ProviderShopify, claims.Shop)
	if err != nil || src.OrgId == "" || src.Status != hub.StatusActive {
		return c.JSON(http.StatusConflict, map[string]any{"message": "Connect this store to a Hanzo account first."})
	}
	if src.PixelExternalId != "" || src.PixelKey != "" {
		creds, err := s.credentials(ctx, src)
		if err == nil {
			err = s.Driver.RemovePixel(ctx, src, creds, src.PixelExternalId)
		}
		if err != nil {
			log.Warn("shopify: removing the pixel of %s: %v", claims.Shop, err, ctx)
			return c.JSON(http.StatusBadGateway, map[string]any{"message": "Shopify did not remove the pixel. It is still on."})
		}
		if err := hub.Update(ctx, src.OrgId, src.SourceId, func(now *hub.StoreSource) { now.PixelKey, now.PixelExternalId = "", "" }); err != nil {
			return c.JSON(http.StatusInternalServerError, map[string]any{"message": "Could not record that the pixel is off."})
		}
		src.PixelKey, src.PixelExternalId = "", ""
	}
	return c.JSON(http.StatusOK, s.sessionStatusJSON(ctx, claims.Shop, claims.Audience, src))
}

// readOnlyScope reports whether a granted Shopify scope only reads. It is an
// allow-list: a scope not known to read (write_*, customer_write_*,
// unauthenticated_write_*, or one Shopify adds later) is not read-only.
func readOnlyScope(sc string) bool {
	for _, p := range []string{"read_", "unauthenticated_read_", "customer_read_"} {
		if strings.HasPrefix(sc, p) {
			return true
		}
	}
	return false
}

// grantedScopes reads the access scopes Shopify actually granted the token,
// which can differ from the scopes the app asked for.
func (s *Service) grantedScopes(ctx context.Context, src *hub.StoreSource, token string) ([]string, error) {
	const q = `query grantedScopes { currentAppInstallation { accessScopes { handle } } }`
	var res struct {
		CurrentAppInstallation struct {
			AccessScopes []struct {
				Handle string `json:"handle"`
			} `json:"accessScopes"`
		} `json:"currentAppInstallation"`
	}
	if err := s.Driver.GraphQL(ctx, src, token, q, nil, &res); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(res.CurrentAppInstallation.AccessScopes))
	for _, sc := range res.CurrentAppInstallation.AccessScopes {
		out = append(out, sc.Handle)
	}
	return out, nil
}

// verifyShop asks shop, at its own address, whether it accepts token, and what
// it is called and sells in.
func (s *Service) verifyShop(ctx context.Context, shop, token string) (hub.ShopProfile, error) {
	const q = `query shopIdentity { shop { myshopifyDomain name currencyCode } }`
	var res struct {
		Shop struct {
			Domain   string `json:"myshopifyDomain"`
			Name     string `json:"name"`
			Currency string `json:"currencyCode"`
		} `json:"shop"`
	}
	if err := s.Driver.GraphQL(ctx, &hub.StoreSource{Shop: shop}, token, q, nil, &res); err != nil {
		return hub.ShopProfile{}, err
	}
	if !strings.EqualFold(res.Shop.Domain, shop) {
		return hub.ShopProfile{}, errors.New("shopify: the token is for another shop")
	}
	return hub.ShopProfile{Name: res.Shop.Name, Currency: res.Shop.Currency}, nil
}

// checkReadOnlyToken is Shopify's hub.ReadOnlyGuard: it reads the token's
// granted scopes from the store and refuses any that is not read-only.
func (s *Service) checkReadOnlyToken(ctx context.Context, src *hub.StoreSource, token string) error {
	scopes, err := s.grantedScopes(ctx, src, token)
	if err != nil {
		return fmt.Errorf("%w: reading the granted Shopify scopes: %v", hub.ErrTokenUnverified, err)
	}
	var extra []string
	for _, sc := range scopes {
		if !readOnlyScope(sc) {
			extra = append(extra, sc)
		}
	}
	if len(extra) > 0 {
		return fmt.Errorf("%w: this store is connected ingest-only, but the token was granted %s; reconnect with a read-only token", hub.ErrTokenNotReadOnly, strings.Join(extra, ", "))
	}
	return nil
}

func (s *Service) refuseToken(c *zip.Ctx, err error) error {
	if errors.Is(err, hub.ErrTokenNotReadOnly) {
		return c.JSON(http.StatusForbidden, map[string]any{"message": err.Error()})
	}
	return c.JSON(http.StatusBadGateway, map[string]any{"message": err.Error()})
}
