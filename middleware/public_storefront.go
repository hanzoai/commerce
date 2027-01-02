// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package middleware

import (
	"context"
	"strings"
	"sync"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/util/bit"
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

// IsPublicStorefront reports whether a publishable key admitted the request.
func IsPublicStorefront(c *zip.Ctx) bool {
	v, ok := c.Locals("public_storefront").(bool)
	return ok && v
}

// PublicStorefrontOrToken is TokenRequired for the storefront's own routes,
// where a signed-in shopper is also admitted: the shopper's bearer says who is
// shopping and the publishable key says which shop.
func PublicStorefrontOrToken(masks ...bit.Mask) zip.Handler {
	staff := TokenRequired(masks...)
	need := permission.None
	for _, mask := range masks {
		need |= mask
	}
	return func(c *zip.Ctx) error {
		if iammiddleware.Shopper(c) == nil {
			return staff(c)
		}
		key := strings.TrimSpace(c.Header("x-publishable-api-key"))
		if !isPublishableKey(key) {
			return refuseToken(c)
		}
		return publishableKey(c, key, need)
	}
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
