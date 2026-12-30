package checkout

import (
	nethttp "net/http"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/payment"
	"hanzo.ai/commerce/util/permission"
)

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

// Route mounts the hosted checkout session, which a store's payment page is
// minted from. It is authenticated like every sibling: there is no anonymous way
// to mint a payment link, and the org is the validated token's.
func Route(router *zip.Group, args ...zip.Handler) {
	publishedRequired := middleware.TokenRequired(permission.Admin, permission.Published)

	api := router.Group("checkout")
	api.Use(middleware.AccessControl("*"))
	api.Raw(nethttp.MethodPost, "/sessions", publishedRequired, Sessions)
}
