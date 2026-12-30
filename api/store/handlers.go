package store

import (
	"zap-proto.io/zip"

	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/store"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/rest"
)

// Route mounts the full store API (core store CRUD, checkout, listings, and the
// 12 storefront catalog read routes).
func Route(router *zip.Group, args ...zip.Handler) {
	route(router, true, args...)
}

// RouteCore mounts the store CRUD, current/access/token, checkout, item overlay
// and listing routes WITHOUT the 12 storefront catalog read routes, allowing a
// host (such as hanzoai/cloud) to register those 12 routes as first-class typed
// operations backed by the exported value-taking functions in storefront_core.go.
func RouteCore(router *zip.Group, args ...zip.Handler) {
	route(router, false, args...)
}

func route(router *zip.Group, withStorefront bool, args ...zip.Handler) {
	adminRequired := middleware.TokenRequired(permission.Admin)
	publishedRequired := middleware.TokenRequired(permission.Admin, permission.Published)
	// Charge, authorize and capture take the order, the buyer and the way of
	// payment from the body, so they are the store admin's. A shopper pays through
	// /store/carts, never here: the publishable key is in every visitor's browser.
	merchant := middleware.TokenRequired(permission.Admin, permission.WriteStore)
	// A store's listings are the org's own merchandising: its admin reads and
	// writes them with the store bits it already holds for the store itself.
	// Admin alone shut every org admin out of its own listings, since the
	// org-admin grant never holds Admin. namespaced keeps each org in its own
	// stores, so another org's store id is not found.
	listingRead := middleware.TokenRequired(permission.Admin, permission.Published, permission.ReadStore)
	listingWrite := middleware.TokenRequired(permission.Admin, permission.WriteStore)
	// Strictly read-only public storefront catalog projections accept a valid
	// IAM/merchant/publishable token OR resolve the owning published org from
	// a platform-verified storefront host (fail-closed for unknown hosts,
	// disabled orgs, and unpublished stores).
	publicStorefrontRead := middleware.PublicStorefrontOrToken(permission.Admin, permission.Published, permission.ReadStore)
	// Narrowly scoped storefront cart lifecycle gate: allows GET/POST/DELETE on
	// /store/carts/* for verified published storefront hosts with Published-only
	// permissions (never WriteStore or Admin).
	publicStorefrontCart := middleware.PublicStorefrontCartOrToken(permission.Admin, permission.Published, permission.ReadStore)
	namespaced := middleware.Namespace()

	api := rest.New(store.Store{})
	api.Create = createStore(api)
	api.Update = updateStore(api)
	api.Patch = patchStore(api)

	// Admin dashboard + the content storefront edge expect /store/current to return
	// the caller org's store. getCurrent resolves the org FROM CONTEXT, so /current
	// must run behind the same base auth gate (args = tokenRequired) that sets it —
	// custom sub-routes do NOT inherit the base CRUD middleware (see util/rest.Route).
	current := append(append([]zip.Handler{}, args...), getCurrent)
	api.GET("/current", current...)
	access := append(append([]zip.Handler{}, args...), getAccess)
	api.GET("/access", access...)

	// Mint the org's least-privilege Published storefront read key (design
	// path b). Admin-gated + org-bound; the returned token is stored in KMS and
	// injected as HANZO_COMMERCE_STOREFRONT_TOKEN on the storefront.
	api.POST("/token", adminRequired, namespaced, mintStorefrontToken)

	// The signed-in shopper's own customer record, in the storefront's org.
	api.GET("/customers/me", publicStorefrontRead, namespaced, getStoreCustomer)

	// Storefront cart lifecycle routes (@hanzo/commerce-sdk / Medusa v2 cart
	// protocol). Mounted unconditionally in both Route and RouteCore so both
	// standalone Commerce and embedded Hanzo Cloud serve /store/carts ahead of
	// generic store CRUD (POST /store/:storeid). Strictly gated by
	// PublicStorefrontCartOrToken (GET/POST/DELETE only, Published scope only,
	// never WriteStore/Admin) and org-namespaced datastore isolation.
	api.POST("/carts", publicStorefrontCart, namespaced, createStoreCart)
	api.GET("/carts/:cartid", publicStorefrontCart, namespaced, getStoreCart)
	api.POST("/carts/:cartid", publicStorefrontCart, namespaced, updateStoreCart)
	api.POST("/carts/:cartid/line-items", publicStorefrontCart, namespaced, addStoreCartLineItem)
	api.POST("/carts/:cartid/line-items/:lineid", publicStorefrontCart, namespaced, updateStoreCartLineItem)
	api.DELETE("/carts/:cartid/line-items/:lineid", publicStorefrontCart, namespaced, deleteStoreCartLineItem)
	api.POST("/carts/:cartid/shipping-methods", publicStorefrontCart, namespaced, addStoreCartShippingMethod)
	api.POST("/carts/:cartid/complete", publicStorefrontCart, namespaced, completeStoreCart)
	// An order, to the owner of the cart it came from.
	api.GET("/orders/:orderid", publicStorefrontCart, namespaced, getStoreOrder)
	// Storefront payment collection & payment session routes (@hanzo/commerce-sdk
	// / Medusa v2 checkout protocol). Mounted unconditionally in both Route and
	// RouteCore ahead of generic store CRUD (POST /store/:storeid) so publishable
	// storefronts initialize checkout payments without ever reaching patchStore.
	api.POST("/payment-collections", publicStorefrontCart, namespaced, createStorePaymentCollection)
	api.POST("/payment-collections/:paycolid/payment-sessions", publicStorefrontCart, namespaced, createStorePaymentSession)
	// The payment provider's signed delivery: authenticated by its signature, in the
	// org that owns the storefront host.
	api.POST("/webhooks/stripe", stripeWebhook)
	// A merchant records a shipment: the customer is emailed the tracking once.
	api.POST("/orders/:orderid/tracking", middleware.TokenRequired(permission.Admin, permission.WriteStore), namespaced, recordTracking)

	if withStorefront {
		// Public storefront catalog read projections (@hanzo/commerce-sdk).
		// Strictly read-only, gated by Published/ReadStore/Admin or verified
		// published storefront host, and bound to that org's own namespaced
		// datastore (never cross-tenant).
		api.GET("/regions", publicStorefrontRead, namespaced, listStoreRegions)
		api.GET("/regions/:regionid", publicStorefrontRead, namespaced, getStoreRegion)
		api.GET("/products", publicStorefrontRead, namespaced, listStoreProducts)
		api.GET("/search-index", publicStorefrontRead, namespaced, getStoreSearchIndex)
		api.GET("/products/:productid", publicStorefrontRead, namespaced, getStoreProduct)
		api.GET("/collections", publicStorefrontRead, namespaced, listStoreCollections)
		api.GET("/collections/:collectionid", publicStorefrontRead, namespaced, getStoreCollection)
		api.GET("/product-categories", publicStorefrontRead, namespaced, listStoreCategories)
		api.GET("/product-variants/:variantid", publicStorefrontRead, namespaced, getStoreVariant)
		api.GET("/locales", publicStorefrontRead, namespaced, listStoreLocales)
		api.GET("/payment-providers", publicStorefrontRead, namespaced, listStorePaymentProviders)
		api.GET("/shipping-options", publicStorefrontRead, namespaced, listStoreShippingOptions)
		api.GET("/pages", publicStorefrontRead, namespaced, listStorePages)
		api.GET("/pages/:handle", publicStorefrontRead, namespaced, getStorePage)
	}

	// API for getting a full product/variant/bundle for a specific store
	api.POST("/:storeid/authorize", merchant, namespaced, authorize)
	api.POST("/:storeid/authorize/:orderid", merchant, namespaced, authorize)
	api.POST("/:storeid/capture/:orderid", merchant, namespaced, capture)
	api.POST("/:storeid/charge", merchant, namespaced, charge)
	api.POST("/:storeid/paypal/pay", merchant, namespaced, authorize)
	api.POST("/:storeid/paypal/confirm/:payKey", merchant, namespaced, confirm)
	api.POST("/:storeid/paypal/cancel/:payKey", merchant, namespaced, cancel)

	// Support new checkout prefixed methods
	api.POST("/:storeid/checkout/authorize", merchant, namespaced, authorize)
	api.POST("/:storeid/checkout/authorize/:orderid", merchant, namespaced, authorize)
	api.POST("/:storeid/checkout/capture/:orderid", merchant, namespaced, capture)
	api.POST("/:storeid/checkout/charge", merchant, namespaced, charge)
	api.POST("/:storeid/checkout/paypal/pay", merchant, namespaced, authorize)
	api.POST("/:storeid/checkout/paypal/confirm/:payKey", merchant, namespaced, confirm)
	api.POST("/:storeid/checkout/paypal/cancel/:payKey", merchant, namespaced, cancel)

	// API for getting a full product/variant/bundle for a specific store
	api.GET("/:storeid/bundle/:key", publishedRequired, namespaced, getItem("bundle"))
	api.GET("/:storeid/product/:key", publishedRequired, namespaced, getItem("product"))
	api.GET("/:storeid/variant/:key", publishedRequired, namespaced, getItem("variant"))

	// API for working with listings directly
	api.GET("/:storeid/listing", listingRead, namespaced, listListing)
	api.GET("/:storeid/listing/:key", listingRead, namespaced, getListing)

	api.POST("/:storeid/listing/:key", listingWrite, namespaced, createListing)
	api.PUT("/:storeid/listing/:key", listingWrite, namespaced, updateListing)
	api.PATCH("/:storeid/listing/:key", listingWrite, namespaced, patchListing)
	api.DELETE("/:storeid/listing/:key", listingWrite, namespaced, deleteListing)

	api.Route(router, args...)
}
