package middleware

import (
	"encoding/base64"
	"errors"
	"strings"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware/iammiddleware"
	orgpkg "hanzo.ai/commerce/pkg/org"
	"hanzo.ai/commerce/secret"
	"hanzo.ai/commerce/util/bit"
	"hanzo.ai/commerce/util/json/http"
	"hanzo.ai/commerce/util/permission"
)

func splitAuthorization(fieldValue string) (string, string) {
	parts := strings.Split(fieldValue, " ")
	if len(parts) == 1 {
		return "", parts[0]
	}
	return parts[0], parts[1]
}

func accessTokenFromHeader(fieldValue string) string {
	method, accessToken := splitAuthorization(fieldValue)
	if method == "Basic" {
		bytes, _ := base64.StdEncoding.DecodeString(accessToken)
		return strings.Split(string(bytes), ":")[0]
	}
	return accessToken
}

// parseAccessToken extracts the credential from the query or headers and
// stashes it in locals.
func parseAccessToken(c *zip.Ctx) {
	// Check for `key` query param by default
	accessToken := c.Query("key")

	// Fallback to `token` query param
	if accessToken == "" {
		accessToken = c.Query("token")
	}

	// Try to grab key from Authorization header (basic auth)
	if accessToken == "" {
		accessToken = accessTokenFromHeader(c.Header("Authorization"))
	}

	// Fallback to storefront publishable API key header (@hanzo/commerce-sdk).
	if accessToken == "" {
		accessToken = strings.TrimSpace(c.Header("x-publishable-api-key"))
	}

	c.Locals("access-token", accessToken)
}

// refuseToken answers a credential that is neither an IAM sign-in nor an IAM key.
func refuseToken(c *zip.Ctx) error {
	return http.Fail(c, 401, "This access token is not accepted. Use an IAM key.", errors.New("not an IAM credential"))
}

// ensureIAMOrg resolves the request's org from the VALIDATED IAM identity (the
// gateway-minted X-Org-Id) and sets the "organization" context key — so commerce
// derives the org from IAM, the ONE org/user/auth authority, never its own
// Organization table and never requiring commerce-side pre-provisioning. It is
// idempotent (a no-op when iammiddleware already resolved the org upstream) and
// uses the cached GetOrCreate resolver (middleware/svcorg), so an IAM
// principal's first request auto-projects a thin billing record keyed by the IAM
// org. No org header, or a bearer-shaped selector, leaves the key unset (the
// handler's GetOrganizationOK degrades cleanly rather than seeding a bogus org).
func ensureIAMOrg(c *zip.Ctx) {
	if c.Locals("organization") != nil {
		return
	}
	orgName := strings.TrimSpace(c.Header("X-Org-Id"))
	if orgName == "" || secret.Like(orgName) {
		return
	}
	org, err := orgpkg.Resolve(c.Context(), orgName)
	if err != nil {
		log.Warn("TokenRequired: IAM org resolve for '%s' failed: %v", orgName, err)
		return
	}
	// Resolve hands back a request-owned org, so the per-request Live view is
	// set directly — no copy can leak into the shared cache.
	org.Live = !strings.EqualFold(strings.TrimSpace(c.Header("X-Hanzo-Test")), "true")
	c.Locals("organization", org)
	c.Locals("active-organization", org.Id())
}

// TokenRequired admits an IAM principal or a publishable key that holds one of
// the masks.
func TokenRequired(masks ...bit.Mask) zip.Handler {
	// A route that names nothing is the store staff's: an admin, or a
	// credential that may write the store. There is no "any token" class.
	if len(masks) == 0 {
		masks = []bit.Mask{permission.Admin, permission.WriteStore}
	}
	permissions := permission.None
	for _, mask := range masks {
		permissions |= mask
	}

	return func(c *zip.Ctx) error {
		// IAM/gateway identity path. IAMTokenRequired has already set
		// c["permissions"] from the gateway-minted X-User-Permissions (0 when
		// absent — fail closed). Enforce the SAME masks the legacy
		// path enforces: a bare c.Next() here made every masked gate
		// (e.g. TokenRequired(Admin, Published) on the checkout money routes) a
		// NO-OP for ANY IAM-authenticated principal, so a low-privilege or forged
		// (perms=0) IAM caller reached the money handlers. No masks
		// (TokenRequired()) still means "any authenticated principal" — the billing
		// read path is unchanged; with masks the caller must actually hold them.
		if iammiddleware.IsIAMAuthenticated(c) {
			if hasScope(c, permissions) {
				// Commerce derives the org from IAM, never its own table: resolve the
				// validated X-Org-Id via the SAME cached GetOrCreate resolver the
				// steady state uses, auto-projecting a thin billing record so an
				// IAM principal's org "just works" with no commerce-side provisioning.
				// Idempotent — a no-op when iammiddleware already resolved it upstream.
				ensureIAMOrg(c)
				return c.Next()
			}
			return http.Fail(c, 403, "Token doesn't support this scope",
				errors.New("IAM principal lacks required permission scope"))
		}

		// A shopper's token reaches the storefront's own routes and no other.
		if iammiddleware.Shopper(c) != nil {
			return http.Fail(c, 401, "A shopper's sign-in does not reach this.", errors.New("shopper token on a merchant route"))
		}

		// Parse token
		parseAccessToken(c)

		// Try to fetch access token
		accessToken := GetAccessToken(c)

		// Bail if we still don't have an access token
		if accessToken == "" {
			return http.Fail(c, 401, "No access token provided.", errors.New("No access token provided"))
		}
		if isPublishableKey(accessToken) {
			return publishableKey(c, accessToken, permissions)
		}

		return refuseToken(c)
	}
}

// Principal guards a route that acts on an org's records: its staff, whether
// already established for the request or presenting a token.
func Principal() zip.Handler {
	token := TokenRequired()
	return func(c *zip.Ctx) error {
		perms, _ := c.Locals("permissions").(bit.Field)
		if _, ok := GetOrganizationOK(c); ok && iammiddleware.Shopper(c) == nil && perms.Has(permission.Admin|permission.WriteStore) {
			return c.Next()
		}
		return token(c)
	}
}

// SignedIn guards a person's own data: a principal IAM has signed in, else the
// store's staff.
func SignedIn() zip.Handler {
	staff := TokenRequired()
	return func(c *zip.Ctx) error {
		if iammiddleware.IsIAMAuthenticated(c) && iammiddleware.Shopper(c) == nil {
			ensureIAMOrg(c)
			return c.Next()
		}
		return staff(c)
	}
}

func GetAccessToken(c *zip.Ctx) string {
	tok := c.Locals("access-token")
	if tok == nil {
		return ""
	}

	return tok.(string)
}

func GetPermissions(c *zip.Ctx) bit.Field {
	return c.Locals("permissions").(bit.Field)
}

// hasScope reports whether the request's resolved permissions (set by
// IAMTokenRequired for the IAM path) include the
// required mask. It reads c["permissions"] defensively (no MustGet) so a gate
// mounted without a permission-setting middleware fails CLOSED (false → 403)
// instead of panicking. bit.Field.Has is intersection semantics, so a combined
// mask like Admin|Published is satisfied by holding EITHER bit.
func hasScope(c *zip.Ctx, need bit.Mask) bool {
	v := c.Locals("permissions")
	if v == nil {
		return false
	}
	f, ok := v.(bit.Field)
	return ok && f.Has(need)
}
