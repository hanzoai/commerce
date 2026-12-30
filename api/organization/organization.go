package organization

import (
	"net/http"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/api/organization/analytics"
	"hanzo.ai/commerce/api/organization/integrations"
	"hanzo.ai/commerce/api/organization/wallet"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/rest"

	. "hanzo.ai/commerce/api/organization/newroutes"
)

func Route(router *zip.Group, args ...zip.Handler) {
	adminRequired := middleware.TokenRequired(permission.Admin)
	// The store's own admin: these are the merchant's accounts.
	merchant := middleware.TokenRequired(permission.Admin, permission.WriteStore)
	namespaced := middleware.Namespace()

	// Fix this stuff so its secure
	api := rest.New(organization.Organization{})
	api.DefaultNamespace = true
	// Older stuff
	api.Prefix = "/c/"

	api.GET("/:organizationid/analytics", adminRequired, namespaced, analytics.Get)
	api.POST("/:organizationid/analytics", adminRequired, namespaced, analytics.Set)
	api.PUT("/:organizationid/analytics", adminRequired, namespaced, analytics.Set)
	api.PATCH("/:organizationid/analytics", adminRequired, namespaced, analytics.Update)

	api.GET("/:organizationid/integrations", adminRequired, namespaced, integrations.Get)
	api.POST("/:organizationid/integrations", adminRequired, namespaced, integrations.Upsert)
	api.PUT("/:organizationid/integrations", adminRequired, namespaced, integrations.Upsert)
	api.PATCH("/:organizationid/integrations", adminRequired, namespaced, integrations.Upsert)
	api.DELETE("/:organizationid/integrations/:integrationid", adminRequired, namespaced, integrations.Delete)

	api.GET("/:organizationid/wallet", adminRequired, namespaced, wallet.Get)
	api.GET("/:organizationid/wallet/account/:name", adminRequired, namespaced, wallet.GetAccount)
	api.POST("/:organizationid/wallet/account", adminRequired, namespaced, wallet.CreateAccount)
	api.POST("/:organizationid/wallet/send", adminRequired, namespaced, wallet.Send)

	api.Route(router, args...)

	// Newer stuff
	api2 := router.Group("organization")
	api2.Raw(http.MethodGet, "/publicwithdrawableaccounts", merchant, GetWithdrawableAccounts)
}
