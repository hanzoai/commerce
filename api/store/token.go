package store

import (
	"errors"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/util/json/http"
)

// A storefront key is a Published-only access token held by one application of an
// org (?application=<slug>; none is the org's first). These routes list and
// revoke held keys; see organization.StorefrontKey. Admin-gated.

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
	if errors.Is(err, organization.ErrNoStorefrontKey) {
		return http.Fail(c, 404, err.Error(), err)
	}
	return http.Fail(c, 500, "failed to "+what+" storefront token", err)
}

// listStorefrontTokens: the applications holding a key.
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
