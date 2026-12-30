package order

import (
	"zap-proto.io/zip"

	checkoutApi "hanzo.ai/commerce/api/checkout"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/rest"
)

func Route(router *zip.Group, args ...zip.Handler) {
	adminRequired := middleware.TokenRequired(permission.Admin)
	// The store's own admin: these read or change orders, payments or customers.
	merchant := middleware.TokenRequired(permission.Admin, permission.WriteStore)
	namespaced := middleware.Namespace()

	api := rest.New(order.Order{})

	api.POST("/:orderid/authorize", merchant, namespaced, checkoutApi.Authorize)
	api.POST("/:orderid/capture", merchant, namespaced, checkoutApi.Capture)
	api.POST("/:orderid/charge", merchant, namespaced, checkoutApi.Charge)

	api.GET("/:orderid/payments", adminRequired, namespaced, Payments)
	api.GET("/:orderid/returns", adminRequired, namespaced, Returns)
	api.GET("/:orderid/status", merchant, namespaced, Status)

	api.GET("/:orderid/sendorderconfirmation", adminRequired, namespaced, SendOrderConfirmation)
	api.GET("/:orderid/sendrefundconfirmation", adminRequired, namespaced, SendRefundConfirmation)
	api.GET("/:orderid/sendfulfillmentconfirmation", adminRequired, namespaced, SendFulfillmentConfirmation)

	api.Create = Create
	api.Update = Update
	api.Patch = Patch
	api.Route(router, args...)
}
