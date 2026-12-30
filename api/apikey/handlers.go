package apikey

import (
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/apipermission"
	"hanzo.ai/commerce/models/publishableapikey"
	"hanzo.ai/commerce/models/role"
	"hanzo.ai/commerce/util/json/http"
	"hanzo.ai/commerce/util/rest"
)

func Route(router *zip.Group, args ...zip.Handler) {
	namespaced := middleware.Namespace()
	// These act on the org's records: they need a principal of the org. Each
	// money or staff action checks its own authority inside.
	principal := middleware.Principal()

	api := rest.New(publishableapikey.PublishableApiKey{})
	api.POST("/:publishableapikeyid/revoke", principal, namespaced, Revoke)
	api.Route(router, args...)

	// RBAC CRUD
	rest.New(role.Role{}).Route(router, args...)
	rest.New(apipermission.ApiPermission{}).Route(router, args...)
}

// Revoke marks an API key as revoked by setting RevokedAt to the current time.
func Revoke(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))

	id := c.Param("publishableapikeyid")

	k := publishableapikey.New(db)
	if err := k.GetById(id); err != nil {
		return http.Fail(c, 404, "No API key found with id: "+id, err)
	}

	now := time.Now()
	k.RevokedAt = &now

	// Set revokedBy from current user if available
	if u := c.Locals("user"); u != nil {
		k.RevokedBy = middleware.GetUser(c).Id()
	}

	if err := k.Update(); err != nil {
		return http.Fail(c, 500, "Failed to revoke API key", err)
	}

	return http.Render(c, 200, k)
}
