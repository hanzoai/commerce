package null

import (
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/models/types/accounts"
	"hanzo.ai/commerce/models/user"
)

func Authorize(org *organization.Organization, ord *order.Order, usr *user.User, pay *payment.Payment) error {
	// Deprecated
	pay.Type = accounts.NullType

	pay.Account.Type = accounts.NullType
	pay.Live = true
	return nil
}
