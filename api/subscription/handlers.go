package subscription

import (
	"errors"
	nethttp "net/http"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/config"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/payment"
	"hanzo.ai/commerce/util/json/http"
	"hanzo.ai/commerce/util/permission"
)

var subscriptionEndpoint = config.UrlFor("api", "/subscription/")

// hydrateOrg loads the org's own payment credentials: on this path the org is
// the merchant.
func hydrateOrg(c *zip.Ctx, org *organization.Organization) {
	payment.Hydrate(c.Forward(), org) // Forward carries the caller the host's KMS admits
}

func getSubscription(c *zip.Ctx) (*subscription.Subscription, error) {
	// Get organization for this user
	org := middleware.GetOrganization(c)

	// Set up the db with the namespaced context
	ctx := org.Namespaced(c.Context())
	db := datastore.New(ctx)

	// Create order that's properly namespaced
	sub := subscription.New(db)

	// Get order if an existing order was referenced
	if id := c.Param("subscriptionid"); id != "" {
		if err := sub.GetById(id); err != nil {
			return nil, err
		}
	}

	return sub, nil
}

func Subscribe(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	hydrateOrg(c, org)

	sub, _, err := subscribe(c, org)
	if refused(err) {
		return http.Fail(c, 403, err.Error(), err)
	}
	if err != nil {
		return http.Fail(c, 500, "Error during subscribe", err)
	}

	c.SetHeader("Location", subscriptionEndpoint+sub.Id())
	num, err := sub.NumberFromId()
	if err != nil {
		return http.Fail(c, 500, "Error during subscribe", err)
	}
	sub.Number = num

	return http.Render(c, 200, sub)
}

func GetSubscribe(c *zip.Ctx) error {
	sub, err := getSubscription(c)
	if err != nil {
		return http.Fail(c, 404, "No subscription found", err)
	}

	num, err := sub.NumberFromId()
	if err != nil {
		return http.Fail(c, 500, "Error during subscribe", err)
	}
	sub.Number = num
	return http.Render(c, 200, sub)
}

func UpdateSubscribe(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	hydrateOrg(c, org)
	sub, err := getSubscription(c)
	if err != nil {
		return http.Fail(c, 404, "No subscription found", err)
	}

	_, err = updateSubscribe(c, org, sub)
	if refused(err) {
		return http.Fail(c, 403, err.Error(), err)
	}
	if err != nil {
		return http.Fail(c, 500, "Error during subscribe", err)
	}

	num, err := sub.NumberFromId()
	if err != nil {
		return http.Fail(c, 500, "Error during subscribe", err)
	}
	sub.Number = num

	return http.Render(c, 200, sub)
}

func Unsubscribe(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	hydrateOrg(c, org)
	sub, err := getSubscription(c)
	if err != nil {
		return http.Fail(c, 404, "No subscription found", err)
	}

	_, err = unsubscribe(c, org, sub)
	if err != nil {
		return http.Fail(c, 500, "Error during subscribe", err)
	}

	num, err := sub.NumberFromId()
	if err != nil {
		return http.Fail(c, 500, "Error during subscribe", err)
	}
	sub.Number = num

	return http.Render(c, 200, sub)
}

func Route(router *zip.Group, args ...zip.Handler) {
	api := router.Group("")
	api.Use(zip.H(func(c *zip.Ctx) error {
		c.SetHeader("Access-Control-Allow-Origin", "*")
		return c.Next()
	}))

	// The store's own admin: these read or change orders, payments or customers.
	merchant := middleware.TokenRequired(permission.Admin, permission.WriteStore)

	// Charge Payment API
	api.Raw(nethttp.MethodPost, "/subscribe", merchant, Subscribe)
	api.Raw(nethttp.MethodGet, "/subscribe/:subscriptionid", merchant, GetSubscribe)
	api.Raw(nethttp.MethodPatch, "/subscribe/:subscriptionid", merchant, UpdateSubscribe)
	api.Raw(nethttp.MethodDelete, "/subscribe/:subscriptionid", merchant, Unsubscribe)
}

// refused reports whether err is a write this API never makes: a provider only
// Hanzo billing writes, or a Hanzo subscription row.
func refused(err error) bool {
	return errors.Is(err, ReservedProvider) || errors.Is(err, HanzoSubscription)
}
