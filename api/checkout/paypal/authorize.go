package paypal

import (
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/thirdparty/paypal"
)

func Authorize(org *organization.Organization, ord *order.Order, usr *user.User, pay *payment.Payment) error {
	ctx := ord.Context()

	client := paypal.New(ctx)

	// Do authorization
	payKey, err := client.GetPayKey(pay, ord, org)
	if err != nil {
		log.Warn("Failed to authorize payment '%s'", pay.Id())
		log.JSON(pay)
		return err
	}

	pay.Account.PayKey = payKey
	usr.Accounts.PayPal.PayKey = payKey

	return nil
}
