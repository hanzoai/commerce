package checkout

import (
	"errors"
	nethttp "net/http"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/payment"
	"hanzo.ai/commerce/util/permission"
)

// ErrSoldOnShopify refuses a payment for a store whose checkout is Shopify's.
var ErrSoldOnShopify = errors.New("checkout for this store is on Shopify")

// HandOff answers a checkout session of a store that sells on Shopify, and
// reports whether it did. api/store, which owns the carts, sets it.
var HandOff func(c *zip.Ctx) (bool, error)

// authedOrg returns the authenticated caller's organization — set by the route's
// TokenRequired branch (service token / legacy org-bound token) or the IAM
// identity middleware — with its own payment credentials loaded (payment.Hydrate):
// on this path the org is the merchant. It is the
// ONE org source for every checkout money handler: the org is always the
// validated principal's, never client-supplied. Returns ok=false when no
// authenticated org is present so callers fail closed (401).
func authedOrg(c *zip.Ctx) (*organization.Organization, bool) {
	org, ok := middleware.GetOrganizationOK(c)
	if !ok || org == nil {
		return nil, false
	}

	// Forward carries the request's caller, which the host's KMS reads to admit
	// the read; a raw handler's Context does not.
	payment.Hydrate(c.Forward(), org)
	return org, true
}

// Route mounts POST checkout/sessions, the one checkout entry point, so a host
// that embeds commerce mounts it as it is. The org is the validated caller's,
// never the request body's. A shopper also reaches it on the storefront's own
// host, for their own cart, and there Sessions reaches Shopify's checkout only.
func Route(router *zip.Group, args ...zip.Handler) {
	api := router.Group("checkout")
	api.Use(middleware.AccessControl("*"))
	api.Raw(nethttp.MethodPost, "/sessions", middleware.PublicStorefrontCartOrToken(permission.Admin, permission.Published), Sessions)
}
