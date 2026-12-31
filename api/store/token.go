package store

import (
	"errors"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/util/json/http"
)

// A storefront key is an access token carrying ONLY permission.Published, the
// least-privilege key a logged-out shopper's storefront uses to read the org's
// published catalog. It is org-bound (signed by the org's own SecretKey, subject
// = org id), so unlike the shared service token it can NEVER act on another
// tenant and carries no write/admin scope.
//
// Each application of an org that serves a storefront holds its own
// (?application=<slug>; none is the org's first): minting replaces that
// application's key and no other, and revoking ends that one. A key is not
// bound to a store: the catalogue is the org's, and its stores share it. See
// organization.StorefrontKey for where they are kept.
//
// Admin-gated (middleware.TokenRequired on the route, RequireAdmin here): only an
// org admin — or the platform service token scoped to this org via X-Org-Id — may
// manage its own org's keys. The caller stores a minted key in KMS and injects it
// as HANZO_COMMERCE_STOREFRONT_TOKEN on the storefront deployment.

// keyHolder admits an org admin and returns the org whose keys are asked about.
func keyHolder(c *zip.Ctx) (*organization.Organization, bool) {
	// Authoritative admin gate. The route's TokenRequired(Admin) NO-OPS on the
	// IAM path (EdgeAuth/gateway-minted identity), so enforce admin here the same
	// way the money handlers do — IAM-aware, fail-closed. RequireAdmin renders
	// the rejection itself.
	if !middleware.RequireAdmin(c) {
		return nil, false
	}
	org, found := middleware.GetOrganizationOK(c)
	if !found || org == nil {
		_ = http.Fail(c, 400, "organization required", errors.New("no organization in context"))
		return nil, false
	}
	return org, true
}

func keyFail(c *zip.Ctx, what string, err error) error {
	switch {
	case errors.Is(err, organization.ErrApplicationName):
		return http.Fail(c, 400, err.Error(), err)
	case errors.Is(err, organization.ErrNoStorefrontKey):
		return http.Fail(c, 404, err.Error(), err)
	}
	return http.Fail(c, 500, "failed to "+what+" storefront token", err)
}

func mintStorefrontToken(c *zip.Ctx) error {
	org, ok := keyHolder(c)
	if !ok {
		return nil
	}
	application := c.Query("application")
	token, err := org.MintStorefrontKey(application)
	if err != nil {
		return keyFail(c, "mint", err)
	}
	return http.Render(c, 200, map[string]any{"status": "ok", "org": org.Name, "application": application, "token": token})
}

// listStorefrontTokens: the applications holding a key. A key is shown only
// when it is minted.
func listStorefrontTokens(c *zip.Ctx) error {
	org, ok := keyHolder(c)
	if !ok {
		return nil
	}
	applications, err := org.StorefrontApplications()
	if err != nil {
		return keyFail(c, "list", err)
	}
	return http.Render(c, 200, map[string]any{"org": org.Name, "applications": applications})
}

func revokeStorefrontToken(c *zip.Ctx) error {
	org, ok := keyHolder(c)
	if !ok {
		return nil
	}
	application := c.Query("application")
	if err := org.RevokeStorefrontKey(application); err != nil {
		return keyFail(c, "revoke", err)
	}
	return http.Render(c, 200, map[string]any{"status": "ok", "org": org.Name, "application": application})
}
