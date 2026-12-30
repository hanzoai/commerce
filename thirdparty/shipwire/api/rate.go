package api

import (
	"errors"
	"fmt"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/api/store"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/order"
	clientinfo "hanzo.ai/commerce/models/types/client"
	"hanzo.ai/commerce/thirdparty/shipwire"
	"hanzo.ai/commerce/util/json"
	"hanzo.ai/commerce/util/json/http"
	"hanzo.ai/commerce/util/limit"
	"hanzo.ai/commerce/util/permission"
)

// How often a shopper may ask the carrier for a rate.
var (
	ratesByCart   = limit.New(10, time.Minute)
	ratesByCaller = limit.New(60, time.Minute)
)

func rate(c *zip.Ctx) error {
	ord := new(order.Order)
	if err := json.Unmarshal(c.Body(), ord); err != nil {
		return http.Fail(c, 400, fmt.Errorf("Failed to decode request body: %v", err), err)
	}

	org := middleware.GetOrganization(c)

	// A rate is asked of the shop's carrier account. A shopper asks only for
	// their own cart, and only so often.
	if perms := middleware.GetPermissions(c); !perms.Has(permission.Admin) {
		car, ok := store.OwnsCart(c, org, c.Query("cartId"))
		if !ok {
			return http.Fail(c, 403, "Name your own cart", errors.New("no cart of the caller's"))
		}
		if !ratesByCart.Allow(car.Id()) || !ratesByCaller.Allow(clientinfo.New(c).Ip) {
			return http.Fail(c, 429, "Too many rate requests", errors.New("rate limit"))
		}
		ord.Items = car.Items
	}
	client := shipwire.New(c, org.Shipwire.Username, org.Shipwire.Password)
	rates, res, err := client.Rate(ord)
	if err == nil {
		return http.Render(c, 200, rates)
	}
	return http.Fail(c, res.Status, fmt.Errorf("Failed to get rates from Shipwire: %v", err), err)
}
