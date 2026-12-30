package cart

import (
	"zap-proto.io/zip"

	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/cart"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/rest"
)

func Route(router *zip.Group, args ...zip.Handler) {
	// The store's own admin: these read or change orders, payments or customers.
	merchant := middleware.TokenRequired(permission.Admin, permission.WriteStore)
	namespaced := middleware.Namespace()

	api := rest.New(cart.Cart{})

	api.Create = create(api)
	api.Update = update(api)
	api.Patch = patch(api)

	api.POST("/:cartid/set", merchant, namespaced, Set)
	api.POST("/:cartid/discard", merchant, namespaced, Discard)

	api.Route(router, args...)
}
