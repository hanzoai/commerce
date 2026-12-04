package api

import (
	"net/http"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/api/resources"
	"hanzo.ai/commerce/billing/paywall"
	"hanzo.ai/commerce/config"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/models/site"
	"hanzo.ai/commerce/models/token"
	"hanzo.ai/commerce/api/admin"

	// "hanzo.ai/commerce/models/transaction"

	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/rest"
	"hanzo.ai/commerce/util/router"

	accessTokenApi "hanzo.ai/commerce/api/accesstoken"
	accountApi "hanzo.ai/commerce/api/account"
	affiliateApi "hanzo.ai/commerce/api/affiliate"
	apikeyApi "hanzo.ai/commerce/api/apikey"
	authApi "hanzo.ai/commerce/api/auth"
	b2bApi "hanzo.ai/commerce/api/b2b"
	billingApi "hanzo.ai/commerce/api/billing"
	cartApi "hanzo.ai/commerce/api/cart"
	catalogApi "hanzo.ai/commerce/api/catalog"
	cdnApi "hanzo.ai/commerce/api/cdn"
	checkoutApi "hanzo.ai/commerce/api/checkout"
	claimApi "hanzo.ai/commerce/api/claim"
	costsApi "hanzo.ai/commerce/api/costs"
	counterApi "hanzo.ai/commerce/api/counter"
	couponApi "hanzo.ai/commerce/api/coupon"
	currencyApi "hanzo.ai/commerce/api/currency"
	customergroupApi "hanzo.ai/commerce/api/customergroup"
	dataApi "hanzo.ai/commerce/api/data"
	deployApi "hanzo.ai/commerce/api/deploy"
	draftorderApi "hanzo.ai/commerce/api/draftorder"
	exchangeApi "hanzo.ai/commerce/api/exchange"
	fitmentApi "hanzo.ai/commerce/api/fitment"
	fulfillmentApi "hanzo.ai/commerce/api/fulfillment"
	giftcardApi "hanzo.ai/commerce/api/giftcard"
	inventoryApi "hanzo.ai/commerce/api/inventory"
	inviteApi "hanzo.ai/commerce/api/invite"
	libraryApi "hanzo.ai/commerce/api/library"
	metricsApi "hanzo.ai/commerce/api/metrics"
	namespaceApi "hanzo.ai/commerce/api/namespace"
	notificationApi "hanzo.ai/commerce/api/notification"
	orderApi "hanzo.ai/commerce/api/order"
	organizationApi "hanzo.ai/commerce/api/organization"
	payablesApi "hanzo.ai/commerce/api/payables"
	productionApi "hanzo.ai/commerce/api/production"
	planApi "hanzo.ai/commerce/api/plan"
	pricingApi "hanzo.ai/commerce/api/pricing"
	producttaxonomyApi "hanzo.ai/commerce/api/producttaxonomy"
	promoApi "hanzo.ai/commerce/api/promo"
	promotionApi "hanzo.ai/commerce/api/promotion"
	referralApi "hanzo.ai/commerce/api/referral"
	regionApi "hanzo.ai/commerce/api/region"
	reviewApi "hanzo.ai/commerce/api/review"
	searchApi "hanzo.ai/commerce/api/search"
	storeApi "hanzo.ai/commerce/api/store"
	subscriptionApi "hanzo.ai/commerce/api/subscription"
	"hanzo.ai/commerce/source"
	taxApi "hanzo.ai/commerce/api/tax"
	transactionApi "hanzo.ai/commerce/api/transaction"
	uploadApi "hanzo.ai/commerce/api/upload"
	userApi "hanzo.ai/commerce/api/user"
	xdApi "hanzo.ai/commerce/api/xd"

	dashv2Api "hanzo.ai/commerce/api/dashv2"
	bitcoinApi "hanzo.ai/commerce/thirdparty/bitcoin/api"
	mercuryApi "hanzo.ai/commerce/thirdparty/mercury/api"
	paypalApi "hanzo.ai/commerce/thirdparty/paypal/ipn"
	reamazeApi "hanzo.ai/commerce/thirdparty/reamaze"
	shipstationApi "hanzo.ai/commerce/thirdparty/shipstation"
	shipwireApi "hanzo.ai/commerce/thirdparty/shipwire/api"

	// Side effect import because of cyclical dependency
	_ "hanzo.ai/commerce/models/referrer/tasks"
)

func Route(api *zip.Group) {
	tokenRequired := middleware.TokenRequired()
	adminRequired := middleware.TokenRequired(permission.Admin)

	// Subscription paywall — the org-level admin gate (paywall.Allowed: a paid
	// plan, a plan the host links the org to, a live trial, or a redeemed
	// invite). Mounted AFTER tokenRequired so the org is resolved, on the
	// merchant admin surface; GET /store/access answers through the same rule.
	// billing/subscribe/trial/invite/catalog routes are NOT behind it — those are
	// how an org acquires access, or are public reads.
	requireAccess := paywall.Require

	// Index
	if config.IsDevelopment {
		api.Raw(http.MethodGet, "/", middleware.ParseToken, rest.ListRoutes())
	} else {
		api.Raw(http.MethodGet, "/", router.Ok)
		api.Raw(http.MethodHead, "/", router.Empty)
	}

	// Use permissive CORS policy for all API routes.
	api.Use(middleware.AccessControl("*"))
	api.Raw(http.MethodOptions, "*wildcard", func(c *zip.Ctx) error {
		return c.Next()
	})

	// NOTE: there is no HTTP dispatch route for delayed funcs. A delayed func is
	// a typed Go value invoked in process (util/task: `v.Call(ctx, args...)`,
	// with delay.Function verifying AssignableTo at enqueue). The old
	// POST /_/queue/delay route decoded a gob body, looked the function up BY
	// NAME and reflect-called it with caller-supplied arguments — unauthenticated,
	// untyped, and a second way to do what the typed path already does.

	// Checkout APIs (charge, authorize, capture)
	checkoutApi.Route(api)

	subscriptionApi.Route(api)

	// The merchant resources. ONE table, in its own leaf package so the cloud
	// plugin can mount the same set at /v1/commerce/<kind> without importing
	// this package's checkout, subscription and thirdparty tree.
	resources.Route(api, tokenRequired, adminRequired, requireAccess, publishProductEvents)

	// Site stays HERE, not in the leaf. models/site carries a Netlify deploy
	// client, so a leaf importing it would drag netlify-go into every consumer —
	// the exact weight that kept the merchant table out of the cloud embed. A Site
	// is a standalone publishing surface rather than merchant CRUD, and this
	// package already carries that dependency.
	rest.New(site.Site{}).Route(api, tokenRequired)

	paymentApi := rest.New(payment.Payment{})
	paymentApi.Route(api, tokenRequired)

	accountApi.Route(api, tokenRequired)
	billingApi.Route(api, tokenRequired)
	costsApi.Route(api, tokenRequired)
	metricsApi.Route(api, tokenRequired) // SaaS ops god-view (revenue/subs/usage/customers) — SuperAdmin gated inside

	cartApi.Route(api, tokenRequired)
	couponApi.Route(api, tokenRequired)
	// Subscription paywall invite surface: POST /v1/commerce/invite/redeem (org
	// claims a code) + POST /v1/commerce/invite (platform-admin mint). NOT behind
	// requireAccess — redeeming a code is how an org acquires access.
	inviteApi.Route(api, tokenRequired)
	deployApi.Route(api, tokenRequired)
	inventoryApi.Route(api, tokenRequired, requireAccess)
	productionApi.Route(api, tokenRequired, requireAccess) // made-to-order: supply sources, production jobs, board, order timeline
	orderApi.Route(api, tokenRequired, requireAccess)
	referralApi.Route(api, tokenRequired)
	payablesApi.Route(api, adminRequired) // what we owe + manual payment records (RequirePlatformAdmin inside)
	affiliateApi.Route(api, tokenRequired)
	regionApi.Route(api, tokenRequired)
	reviewApi.Route(api, tokenRequired)
	storeApi.Route(api, tokenRequired)
	transactionApi.Route(api, tokenRequired)
	uploadApi.Route(api, adminRequired) // admin product-image uploads → S3 (tenant-prefixed, image-only)
	userApi.Route(api, tokenRequired)
	pricingApi.Route(api, tokenRequired, requireAccess)
	promotionApi.Route(api, tokenRequired, requireAccess)
	promoApi.Route(api) // SuperAdmin plan-promo config (/v1/platform/promo) — RequirePlatformAdmin inside

	// Medusa-parity admin domains. These sub-routers were fully implemented
	// (models orm.Register'd, tenant-scoped via middleware.Namespace) but never
	// wired into the /v1 bundle, so their routes 404'd in production. Wiring
	// them here completes the fulfillment/shipping, tax, customer-group,
	// publishable-api-key/RBAC, and notification admin domains.
	fulfillmentApi.Route(api, tokenRequired, requireAccess) // fulfillment sets/providers, shipping options/profiles, service+geo zones, ship/cancel
	taxApi.Route(api, tokenRequired, requireAccess)         // tax regions/rates/rules/providers + /tax/calculate
	customergroupApi.Route(api, tokenRequired)
	apikeyApi.Route(api, tokenRequired) // publishable API keys, roles, api permissions
	notificationApi.Route(api, tokenRequired)
	giftcardApi.Route(api, adminRequired, requireAccess)   // gift cards + idempotent redeem/void (money — admin only)
	b2bApi.Route(api, tokenRequired, requireAccess)        // B2B: companies, employees, quotes, approvals
	exchangeApi.Route(api, tokenRequired)                  // order exchanges (return + replacement)
	currencyApi.Route(api, adminRequired)                  // currency reference table CRUD (global default-ns; public list on commerce group)
	claimApi.Route(api, tokenRequired)                     // order claims (damaged/wrong/missing → refund or replacement)
	draftorderApi.Route(api, tokenRequired, requireAccess) // admin order builder: draft orders + line items → complete into a real order
	producttaxonomyApi.Route(api, tokenRequired)           // product options/values, categories, tags, types, return/refund reasons
	fitmentApi.Route(api, tokenRequired)                   // automotive vehicles + evidence-based fitment verdicts + /fitment/eligible
	catalogApi.AdminRoute(api, adminRequired)              // platform product catalog CMS (SuperAdmin gated inside)
	// Public catalog projection GET /v1/commerce/catalog is wired on the
	// commerce public group (commerce.go) so it serves that exact path.

	// Platform subscription/DNS plan authority CRUD (SuperAdmin gated inside).
	// Public read stays GET /v1/billing/plans; the embed seed source is injected
	// here (the composition root) so api/plan stays free of an api/billing import.
	planApi.AdminRoute(api, billingApi.SeedRows, adminRequired)

	// Hanzo APIs, using default namespace (internal use only)
	organizationApi.Route(api, tokenRequired)

	token := rest.New(token.Token{})
	token.DefaultNamespace = true
	token.Prefix = "/c/"
	token.Route(api, tokenRequired)

	user := rest.New(user.User{})
	user.DefaultNamespace = true
	user.Prefix = "/c/"
	user.Route(api, tokenRequired)

	searchApi.Route(api, tokenRequired)

	// Namespace API
	namespaceApi.Route(api)

	// Access token API
	accessTokenApi.Route(api)

	// OAuth API
	authApi.Route(api)

	// Reamaze custom store API endpoints
	reamazeApi.Route(api)

	// Shipstation custom store API endpoints
	shipstationApi.Route(api)

	// Shipwire custom store API endpoints
	shipwireApi.Route(api)

	// Paypal IPN
	paypalApi.Route(api)

	// Data Api
	dataApi.Route(api)

	// XDomain proxy.html
	xdApi.Route(api)

	// Routes from deprecated cdn module
	cdnApi.Route(api)

	// dashv2
	dashv2Api.Route(api)

	// Counter Api (admin only)
	counterApi.Route(api)

	// Library Api
	libraryApi.Route(api)

	// Marketing routes moved to github.com/hanzoai/marketing

	// Bitcoin webhook
	bitcoinApi.Route(api)

	// Mercury bank webhook
	mercuryApi.Route(api)

	// Storefront source connectors (/v1/source/{sources,publish,shopify,woocommerce})
	source.Route(api)

	// Extra routes registered by optional sub-modules (e.g. luxfi/cevm)
	applyExtraRoutes(api)

	// Admin routes (SuperAdmin only)
	admin.Route(api)
}
