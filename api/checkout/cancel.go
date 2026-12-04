package checkout

import (
	"errors"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/api/checkout/paypal"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
)

func cancel(c *zip.Ctx, org *organization.Organization, ord *order.Order) (err error) {
	// Handle payment cancellation
	switch ord.Type {
	case "paypal":
		err = paypal.Cancel(c, org, ord)
	default:
		return errors.New("Invalid order type")
	}

	return err
}
