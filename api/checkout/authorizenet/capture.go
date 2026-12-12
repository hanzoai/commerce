package authorizenet

import (
	"errors"
	"strings"

	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/thirdparty/authorizenet"
)

var FailedToCaptureCharge = errors.New("Failed to capture charge")
var NothingToCaptureError = errors.New("Nothing to Capture (Items or Subscriptions)")

func Capture(org *organization.Organization, ord *order.Order) (*order.Order, []*payment.Payment, error) {
	if org == nil {
		return nil, nil, ErrAuthorizeNetNotConfigured
	}
	// Get client we can use for API calls — fail closed if org holds no credentials.
	con := org.AuthorizeNetToken(org.TestMode())
	loginId := strings.TrimSpace(con.LoginId)
	transactionKey := strings.TrimSpace(con.TransactionKey)
	key := con.Key
	if loginId == "" || transactionKey == "" {
		return nil, nil, ErrAuthorizeNetNotConfigured
	}

	// Get namespaced context off order
	db := ord.Datastore()
	ctx := db.Context

	// Get payments for this order
	payments := make([]*payment.Payment, 0)
	if err := payment.Query(db).Ancestor(ord.Key()).GetModels(&payments); err != nil {
		return nil, payments, err
	}

	log.Debug("payments %v", payments)

	client := authorizenet.New(ctx, loginId, transactionKey, key, org.TestMode())

	if ord.Total > 0 {
		// Capture any uncaptured payments
		for _, p := range payments {

			if !p.Captured {
				p2, err := client.Capture(p)

				// Charge failed for some reason, bail
				if err != nil {
					return ord, payments, err
				}
				if !p2.Captured {
					return ord, payments, FailedToCaptureCharge
				}

				// Update payment
				p2.Captured = true
				// p.Amount = currency.Cents(ord.Amount)
				// p.AmountRefunded = currency.Cents(p2ch.AmountRefunded)
				// p.Account.BalanceTransactionId = ch.Tx.ID
				// p.AmountTransferred = currency.Cents(ch.Tx.Amount)
				// p.CurrencyTransferred = currency.Type(ch.Tx.Currency)
			}
		}
	} else if len(ord.Subscriptions) == 0 {
		return ord, payments, NothingToCaptureError
	}

	return ord, payments, nil
}
