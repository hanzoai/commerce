package counter

import (
	"net/http"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/util/permission"
)

func Route(router *zip.Group, args ...zip.Handler) {
	adminRequired := middleware.TokenRequired(permission.Admin)
	// The store's own admin: these read or change orders, payments or customers.
	merchant := middleware.TokenRequired(permission.Admin, permission.WriteStore)

	namespaced := middleware.Namespace()
	origin := middleware.AccessControl("*")

	api := router.Group("counter")
	api.Use(origin)

	api.Raw(http.MethodPost, "", adminRequired, namespaced, search)
	api.Raw(http.MethodPost, "/dashboard/daily", adminRequired, namespaced, daily)
	api.Raw(http.MethodGet, "/product/:productid", merchant, namespaced, searchProduct)
	api.Raw(http.MethodGet, "/topline", merchant, namespaced, topLine)
}
