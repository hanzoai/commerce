package shipstation

import (
	"net/http"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/auth"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/thirdparty/shipstation/export"
	"hanzo.ai/commerce/thirdparty/shipstation/shipnotify"
)

func setOrg(c *zip.Ctx) error {
	db := datastore.New(c.Context())
	org := organization.New(db)
	if err := org.GetById(c.Param("organization")); err != nil {
		log.Panic("Organization not specified", c)
	}

	userid, err := auth.GetCurrentUserId(c)
	if err != nil {
		log.Panic("Unable to get current user", c)
	}

	if !(org.IsAdmin(userid) || org.IsOwner(userid)) {
		log.Panic("Not a valid admin/owner for this organization", c)
	}

	c.Locals("organization", org)
	return c.Next()
}

func Route(router *zip.Group, args ...zip.Handler) {
	api := router.Group("shipstation")

	basicAuth := middleware.BasicAuth()

	api.Raw(http.MethodGet, "/:organization", basicAuth, setOrg, export.Export)
	api.Raw(http.MethodPost, "/:organization", basicAuth, setOrg, shipnotify.ShipNotify)
}
