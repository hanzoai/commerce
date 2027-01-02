// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package middleware

import (
	"context"
	"errors"
	nethttp "net/http"
	"strings"
	"sync"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/models/organization"
	storemodel "hanzo.ai/commerce/models/store"
	"hanzo.ai/commerce/types/accesstoken"
	"hanzo.ai/commerce/util/bit"
	"hanzo.ai/commerce/util/json/http"
	"hanzo.ai/commerce/util/permission"
)

// PublicStorefrontResolver maps a canonical public storefront host (e.g.
// "carbon.hanzo.app", "carbondistrict.ie", "carbondistrict.co.uk") to the
// existing published organization that owns it.
//
// Implementations MUST resolve only platform-verified, live storefront hosts
// (never unverified client headers like X-Org-Id and never a default org).
// Returning nil or an error fails closed to 401.
type PublicStorefrontResolver func(ctx context.Context, host string) (*organization.Organization, error)

var (
	publicStorefrontMu       sync.RWMutex
	publicStorefrontResolver PublicStorefrontResolver
)

// SetPublicStorefrontResolver installs the platform-verified host->org
// resolver used by PublicStorefrontOrToken for unauthenticated read-only
// storefront requests. Passing nil disables public host resolution (fail-closed).
func SetPublicStorefrontResolver(fn PublicStorefrontResolver) {
	publicStorefrontMu.Lock()
	publicStorefrontResolver = fn
	publicStorefrontMu.Unlock()
}

func getPublicStorefrontResolver() PublicStorefrontResolver {
	publicStorefrontMu.RLock()
	fn := publicStorefrontResolver
	publicStorefrontMu.RUnlock()
	return fn
}

// IsPublicStorefront reports whether this request was resolved via
// unauthenticated public storefront host resolution rather than an IAM or
// merchant access token.
func IsPublicStorefront(c *zip.Ctx) bool {
	v, ok := c.Locals("public_storefront").(bool)
	return ok && v
}

// IsPublicStorefrontCart reports whether this request was resolved via
// unauthenticated public storefront host resolution on a storefront cart route
// rather than an IAM or merchant access token.
func IsPublicStorefrontCart(c *zip.Ctx) bool {
	v, ok := c.Locals("public_storefront_cart").(bool)
	return ok && v
}

// CanonicalStorefrontHost normalizes a Host header into a lowercase bare
// hostname without port. Returns "" for empty, whitespace, or control inputs.
func CanonicalStorefrontHost(raw string) string {
	h := strings.TrimSpace(raw)
	if h == "" {
		return ""
	}
	if i := strings.IndexByte(h, ','); i >= 0 {
		h = strings.TrimSpace(h[:i])
	}
	for i := 0; i < len(h); i++ {
		if h[i] <= ' ' || h[i] == 0x7f || h[i] == '/' {
			return ""
		}
	}
	if i := strings.LastIndexByte(h, ':'); i >= 0 {
		h = h[:i]
	}
	return strings.ToLower(strings.TrimSuffix(h, "."))
}

// PublicStorefrontHost extracts the canonical request host using the same
// trusted-hop rule as cloud/apps/sites.Host: a parsed host containing a dot
// (direct request such as "api.hanzo.ai" or "carbon.hanzo.app") ALWAYS wins so
// a client cannot spoof another tenant with X-Forwarded-Host. Only when the
// parsed/Host value is empty or a bare internal service name (behind ingress)
// is the left-most X-Forwarded-Host consulted. Never honors X-Org-Id.
func PublicStorefrontHost(c *zip.Ctx) string {
	parsed := CanonicalStorefrontHost(c.Host())
	if strings.Contains(parsed, ".") {
		return parsed
	}
	hdr := CanonicalStorefrontHost(c.Header("Host"))
	if strings.Contains(hdr, ".") {
		return hdr
	}
	if fwd := CanonicalStorefrontHost(c.Header("X-Forwarded-Host")); fwd != "" {
		return fwd
	}
	if parsed != "" {
		return parsed
	}
	return hdr
}

// isStaleStorefrontToken reports whether accessToken is a least-privilege
// storefront publishable token (an application's, bit=Published only).
// Static storefront bundles embed this token in config.json; if the merchant
// rotates it, falling back to verified live-host resolution keeps the public
// storefront online without ever weakening admin/user token validation.
func isStaleStorefrontToken(accessToken string) bool {
	if accessToken == "" {
		return true
	}
	tok := &accesstoken.AccessToken{}
	if err := tok.Peek(accessToken); err != nil {
		return false
	}
	return organization.IsStorefrontKey(tok.Name) && tok.Permissions == bit.Field(permission.Published)
}

func isPublicStorefrontReadMethod(method string) bool {
	return method == nethttp.MethodGet || method == nethttp.MethodHead
}

func isPublicStorefrontCartMethod(method string) bool {
	return method == nethttp.MethodGet || method == nethttp.MethodPost || method == nethttp.MethodDelete
}

// PublicStorefrontOrToken gates strictly read-only published storefront routes
// (catalog, regions, collections, categories, search-index, locales, public
// vehicle/fitment lookups).
//
// Resolution order:
//  1. IAM-authenticated principal (same scope enforcement as TokenRequired).
//  2. Valid active Commerce AccessToken (same verification as TokenRequired).
//  3. For HTTP GET/HEAD only, when unauthenticated or presenting a rotated
//     least-privilege storefront publishable key, resolves the owning org from
//     the platform-verified PublicStorefrontResolver and enforces that both the
//     org is Enabled and its store is published (IsPublic).
//
// All mutations (POST/PUT/PATCH/DELETE), private/merchant routes, unknown hosts,
// disabled orgs, unpublished stores, and invalid admin/user tokens fail closed
// with 401/403.
func PublicStorefrontOrToken(masks ...bit.Mask) zip.Handler {
	return publicStorefrontGate(isPublicStorefrontReadMethod, "public_storefront", masks...)
}

// PublicStorefrontCartOrToken gates storefront cart lifecycle routes ONLY
// (GET/POST/DELETE under /store/carts/*).
//
// Shares the exact host-verification, org.Enabled, store.IsPublic, and
// non-fallback token rules of PublicStorefrontOrToken, while permitting
// GET/POST/DELETE for anonymous or stale-publishable-key shoppers on a
// platform-verified live storefront host. Disallowed methods (PUT/PATCH/etc.),
// unknown hosts, disabled orgs, unpublished stores, spoofed X-Org-Id headers,
// and invalid admin/user tokens fail closed with 401/403.
//
// Public storefront cart callers are granted ONLY permission.Published (never
// permission.WriteStore or permission.Admin) and marked with
// public_storefront_cart=true.
func PublicStorefrontCartOrToken(masks ...bit.Mask) zip.Handler {
	return publicStorefrontGate(isPublicStorefrontCartMethod, "public_storefront_cart", masks...)
}

func publicStorefrontGate(allowedMethod func(string) bool, localKey string, masks ...bit.Mask) zip.Handler {
	permissions := permission.All
	if len(masks) > 0 {
		permissions = permission.None
		for _, mask := range masks {
			permissions |= mask
		}
	}

	return func(c *zip.Ctx) error {
		// 1. IAM-authenticated path (unchanged from TokenRequired).
		if iammiddleware.IsIAMAuthenticated(c) {
			if len(masks) == 0 || hasScope(c, permissions) {
				ensureIAMOrg(c)
				return c.Next()
			}
			return http.Fail(c, 403, "Token doesn't support this scope",
				errors.New("IAM principal lacks required permission scope"))
		}

		// 2. Active Commerce AccessToken path (unchanged from TokenRequired).
		parseAccessToken(c)
		accessToken := GetAccessToken(c)
		// A shopper's bearer says who is shopping, not which storefront this is:
		// that stays the publishable key's, else the verified host's.
		if iammiddleware.Shopper(c) != nil {
			accessToken = strings.TrimSpace(c.Header("x-publishable-api-key"))
		}

		if isPublishableKey(accessToken) {
			return publishableKey(c, accessToken, permissions)
		}

		var tokenFailStatus int
		var tokenFailMsg string
		var tokenFailErr error

		if accessToken != "" {
			ctx := c.Context()
			db := datastore.New(ctx)
			org := organization.New(db)

			tok, err := org.GetWithAccessToken(accessToken)
			if err != nil {
				tokenFailStatus, tokenFailMsg = tokenFailure(accessToken, err)
				tokenFailErr = err
			} else if ok, verr := tok.Verify(org.SecretKey); !ok {
				log.Error("Org '%s' == '%s', Token '%s' == '%s', Verify error '%s'", org.Id(), tok.Subject, tok.String, accessToken, verr, ctx)
				tokenFailStatus = 403
				tokenFailMsg = "Unable to verify token."
				tokenFailErr = verr
			} else if !tok.HasPermission(permissions) {
				return http.Fail(c, 403, "Token doesn't support this scope", errors.New("Token doesn't support this scope"))
			} else {
				org.Live = tok.HasPermission(permission.Live)
				c.Locals("permissions", tok.Permissions)
				c.Locals("organization", org)
				c.Locals("token", tok)
				return c.Next()
			}
		} else {
			tokenFailStatus = 401
			tokenFailMsg = "No access token provided."
			tokenFailErr = errors.New("No access token provided")
		}

		// 3. Public published storefront fallback — strictly allowed methods
		//    only, and never for invalid non-storefront credentials.
		if !allowedMethod(c.Method()) || !isStaleStorefrontToken(accessToken) {
			return http.Fail(c, tokenFailStatus, tokenFailMsg, tokenFailErr)
		}

		resolver := getPublicStorefrontResolver()
		if resolver == nil {
			return http.Fail(c, tokenFailStatus, tokenFailMsg, tokenFailErr)
		}

		host := PublicStorefrontHost(c)
		if host == "" {
			return http.Fail(c, tokenFailStatus, tokenFailMsg, tokenFailErr)
		}

		org, err := resolver(c.Context(), host)
		if err != nil || org == nil {
			return http.Fail(c, tokenFailStatus, tokenFailMsg, tokenFailErr)
		}

		// Enforce org enabled + store publication state (fail closed).
		if !org.Enabled {
			return http.Fail(c, 403, "Storefront is not published", errors.New("organization disabled"))
		}
		nsDB := datastore.NewNamespaced(org.Namespaced(c.Context()))
		checkedDefault := false
		if org.DefaultStore != "" {
			s := storemodel.New(nsDB)
			if err := s.GetById(org.DefaultStore); err == nil {
				checkedDefault = true
				if !s.IsPublic() {
					return http.Fail(c, 403, "Storefront is not published", errors.New("storefront is unpublished"))
				}
			}
		}
		if !checkedDefault {
			var stores []storemodel.Store
			if _, err := storemodel.New(nsDB).Query().All().GetAll(&stores); err == nil && len(stores) > 0 {
				hasPublic := false
				for i := range stores {
					if stores[i].IsPublic() {
						hasPublic = true
						break
					}
				}
				if !hasPublic {
					return http.Fail(c, 403, "Storefront is not published", errors.New("storefront is unpublished"))
				}
			}
		}

		// Preserve the resolved org record's own Live mode so sandbox/test orgs
		// never silently escalate to live money on anonymous storefront routes.
		c.Locals("permissions", bit.Field(permission.Published))
		c.Locals("organization", org)
		c.Locals(localKey, true)
		return c.Next()
	}
}

// ResolveStorefrontOrg is the org that owns the request's platform-verified
// storefront host, for a caller that authenticates by something other than a
// token (a payment provider's signed webhook). Unknown hosts and disabled orgs
// resolve to nothing.
func ResolveStorefrontOrg(c *zip.Ctx) (*organization.Organization, bool) {
	resolver := getPublicStorefrontResolver()
	host := PublicStorefrontHost(c)
	if resolver == nil || host == "" {
		return nil, false
	}
	org, err := resolver(c.Context(), host)
	if err != nil || org == nil || !org.Enabled {
		return nil, false
	}
	return org, true
}
