package balance

import (
	"errors"

	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/models/types/accounts"
	"hanzo.ai/commerce/models/user"
)

var InsufficientCredit = errors.New("Insufficient credit")

func Authorize(org *organization.Organization, ord *order.Order, usr *user.User, pay *payment.Payment) error {
	// Deprecated
	pay.Type = accounts.BalanceType

	pay.Account.Type = accounts.BalanceType
	pay.Live = !org.TestMode()

	if err := usr.CalculateBalances(org.TestMode()); err != nil {
		return err
	}

	if val, ok := usr.Transactions[ord.Currency]; !ok || val.Balance < ord.Total {
		return InsufficientCredit
	}

	return nil
}
