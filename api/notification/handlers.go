package notification

import (
	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	notificationModel "hanzo.ai/commerce/models/notification"
	"hanzo.ai/commerce/util/json/http"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/rest"
)

func Route(router *zip.Group, args ...zip.Handler) {
	namespaced := middleware.Namespace()
	// Changing a record needs the store's write permission.
	writer := middleware.Principal(permission.Admin, permission.WriteStore)

	api := rest.New(notificationModel.Notification{})
	api.POST("/:notificationid/resend", writer, namespaced, Resend)
	api.Route(router, args...)
}

// Resend resets a notification's status to pending so it can be re-delivered.
func Resend(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))

	id := c.Param("notificationid")

	n := notificationModel.New(db)
	if err := n.GetById(id); err != nil {
		return http.Fail(c, 404, "No notification found with id: "+id, err)
	}

	// Reset status to pending for re-delivery
	n.Status = notificationModel.Pending
	n.ExternalId = ""

	if err := n.Update(); err != nil {
		return http.Fail(c, 500, "Failed to resend notification", err)
	}

	return http.Render(c, 200, n)
}
