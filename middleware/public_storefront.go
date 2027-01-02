// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package middleware

import (
	"context"
	"errors"
	nethttp "net/http"
	"slices"
	"strings"
	"sync"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/models/organization"
	storemodel "hanzo.ai/commerce/models/store"
	"hanzo.ai/commerce/util/bit"
	"hanzo.ai/commerce/util/json/http"
	"hanzo.ai/commerce/util/permission"
)

// PublicStorefrontResolver maps a storefront host (e.g. "carbon.hanzo.app") to
// the organization that owns it, for ResolveStorefrontOrg.
//
// Implementations MUST resolve only platform-verified, live storefront hosts
// (never unverified client headers like X-Org-Id and never a default org).
type PublicStorefrontResolver func(ctx context.Context, host string) (*organization.Organization, error)

var (
	publicStorefrontMu       sync.RWMutex
	publicStorefrontResolver PublicStorefrontResolver
)

// SetPublicStorefrontResolver installs the host->org resolver.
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

// IsPublicStorefront reports whether the request is a shopper's: a publishable
// key or a visitor.
func IsPublicStorefront(c *zip.Ctx) bool {
	v, ok := c.Locals("public_storefront").(bool)
	return ok && v
}

// IsAnonymousStorefront reports whether the request carried no credential and
// was admitted by its verified storefront host.
func IsAnonymousStorefront(c *zip.Ctx) bool {
	v, ok := c.Locals("anonymous_storefront").(bool)
	return ok && v
}

// PublicStorefrontOrToken gates published storefront reads: TokenRequired, a
// signed-in shopper with a publishable key, or a visitor with no credential on a
// verified storefront host (GET and HEAD).
func PublicStorefrontOrToken(masks ...bit.Mask) zip.Handler {
	return storefrontGate([]string{nethttp.MethodGet, nethttp.MethodHead}, masks...)
}

// PublicStorefrontCartOrToken is PublicStorefrontOrToken for the cart routes,
// where a visitor may also POST and DELETE.
func PublicStorefrontCartOrToken(masks ...bit.Mask) zip.Handler {
	return storefrontGate([]string{nethttp.MethodGet, nethttp.MethodPost, nethttp.MethodDelete}, masks...)
}

func storefrontGate(anonymous []string, masks ...bit.Mask) zip.Handler {
	staff := TokenRequired(masks...)
	need := permission.None
	for _, mask := range masks {
		need |= mask
	}
	return func(c *zip.Ctx) error {
		if iammiddleware.IsIAMAuthenticated(c) {
			return staff(c)
		}
		parseAccessToken(c)
		key := GetAccessToken(c)
		// A shopper's bearer says who is shopping, not which storefront.
		if iammiddleware.Shopper(c) != nil {
			key = strings.TrimSpace(c.Header("x-publishable-api-key"))
		}
		if isPublishableKey(key) {
			return publishableKey(c, key, need)
		}
		if key != "" {
			return refuseToken(c)
		}
		if !slices.Contains(anonymous, c.Method()) {
			return noCredential(c)
		}
		return publishedStorefront(c)
	}
}

func noCredential(c *zip.Ctx) error {
	return http.Fail(c, 401, "No access token provided.", errors.New("No access token provided"))
}

// publishedStorefront admits a visitor, with Published alone, to the enabled
// organization that owns the verified host, when its store is published.
func publishedStorefront(c *zip.Ctx) error {
	none := func() error { return noCredential(c) }
	resolver := getPublicStorefrontResolver()
	if resolver == nil {
		return none()
	}

	host := PublicStorefrontHost(c)
	if host == "" {
		return none()
	}

	org, err := resolver(c.Context(), host)
	if err != nil || org == nil {
		return none()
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

	c.Locals("permissions", bit.Field(permission.Published))
	c.Locals("organization", org)
	c.Locals("public_storefront", true)
	c.Locals("anonymous_storefront", true)
	return c.Next()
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
