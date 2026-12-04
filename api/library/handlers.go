package library

import (
	"net/http"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/util/permission"
)

func Route(router *zip.Group, args ...zip.Handler) {
	publishedRequired := middleware.TokenRequired(permission.Admin, permission.Published)
	namespaced := middleware.Namespace()

	api := router.Group("library")

	api.Raw(http.MethodPost, "/shopjs", publishedRequired, namespaced, LoadShopJS)
	api.Raw(http.MethodPost, "/coinjs", publishedRequired, namespaced, LoadShopJS)
	api.Raw(http.MethodPost, "/daisho", LoadDaisho)
}
