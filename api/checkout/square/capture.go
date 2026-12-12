package square

import (
	"context"
	"errors"
	"strings"

	"hanzo.ai/money"

	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/payment"
	squarelib "hanzo.ai/commerce/thirdparty/square"
)

var FailedToCapturePayment = errors.New("failed to capture Square payment")

func Capture(org *organization.Organization, ord *order.Order) (*order.Order, []*payment.Payment, error) {
	if org == nil {
		return nil, nil, ErrSquareNotConfigured
	}
	sqCfg := org.SquareConfig(org.TestMode())
	if strings.TrimSpace(sqCfg.AccessToken) == "" || strings.TrimSpace(sqCfg.LocationId) == "" {
		return nil, nil, ErrSquareNotConfigured
	}

	db := ord.Datastore()

	payments := make([]*payment.Payment, 0)
	if err := payment.Query(db).Ancestor(ord.Key()).GetModels(&payments); err != nil {
		return nil, payments, err
	}

	proc := squarelib.NewProcessor(squarelib.Config{
		AccessToken: sqCfg.AccessToken,
		LocationID:  sqCfg.LocationId,
		Environment: org.SquareEnvironment(),
	})

	for _, p := range payments {
		if !p.Captured {
			result, err := proc.Capture(context.Background(), p.Account.Square.PaymentId, money.FromMinor(int64(p.Amount), p.Currency.Money()))
			if err != nil {
				return nil, payments, err
			}

			if result.Status != "captured" && !result.Success {
				return nil, payments, FailedToCapturePayment
			}

			p.Captured = true
			p.Status = payment.Paid
			p.AmountTransferred = p.Amount
			p.CurrencyTransferred = p.Currency
			if result.Fee > 0 {
				p.Fee = result.Fee
			}

			log.Info("Square captured payment '%s' → '%s'", p.Id(), result.TransactionID)
		}
	}

	return ord, payments, nil
}
