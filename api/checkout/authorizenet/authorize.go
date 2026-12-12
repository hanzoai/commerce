package authorizenet

import (
	"errors"
	"strings"
	"time"

	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/thirdparty/authorizenet"
	"hanzo.ai/commerce/util/json"
)

var NothingToAuthorizeError = errors.New("Nothing to Authorize (Items or Subscriptions)")
var ErrAuthorizeNetNotConfigured = errors.New("authorizenet is not configured for this organization")

func Authorize(org *organization.Organization, ord *order.Order, usr *user.User, pay *payment.Payment) error {
	if org == nil {
		return ErrAuthorizeNetNotConfigured
	}

	// Create Authorize.Net client using the single org.TestMode() authority.
	con := org.AuthorizeNetToken(org.TestMode())

	loginId := strings.TrimSpace(con.LoginId)
	transactionKey := strings.TrimSpace(con.TransactionKey)
	key := con.Key
	if loginId == "" || transactionKey == "" {
		return ErrAuthorizeNetNotConfigured
	}

	ctx := ord.Datastore().Context

	pay.Amount = ord.Total

	client := authorizenet.New(ctx, loginId, transactionKey, key, org.TestMode())

	if ord.Total > 0 {
		// Do authorization
		_, err := client.Authorize(pay)
		if err != nil {
			log.Error("Failed to authorize payment '%s'", pay.Id(), ctx)
			log.JSON(pay)
			return err
		}
	} else if len(ord.Subscriptions) == 0 {
		return NothingToAuthorizeError
	}

	usr.Accounts.AuthorizeNet = pay.Account.AuthorizeNet
	pay.Live = !org.TestMode()

	now := time.Now()

	// TODO: FIGURE THIS OUT LATER
	for i, sub := range ord.Subscriptions {
		log.Info("Before New Subscription %v\n %v", i, json.Encode(sub), ctx)

		sub.PeriodStart = now
		sub.Buyer = pay.Buyer
		sub.Account = pay.Account
		sub2, err := client.NewSubscription(&sub)

		log.Info("After New Subscription %v\n %v", i, json.Encode(sub2), ctx)
		if err != nil {
			return err
		}

		ord.Subscriptions[i] = *sub2
	}

	return nil
}
