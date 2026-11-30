package square

import (
	"strings"

	"context"

	"github.com/hanzoai/commerce/log"
	"github.com/hanzoai/commerce/models/order"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/payment"
	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/models/user"
	"github.com/hanzoai/commerce/payment/processor"
	squarelib "github.com/hanzoai/commerce/thirdparty/square"
	"github.com/hanzoai/commerce/types"
)

func Authorize(org *organization.Organization, ord *order.Order, usr *user.User, pay *payment.Payment) error {
	sqCfg := org.SquareConfig(org.TestMode())

	proc := squarelib.NewProcessor(squarelib.Config{
		AccessToken: sqCfg.AccessToken,
		LocationID:  sqCfg.LocationId,
		Environment: org.SquareEnvironment(),
	})

	req := processor.PaymentRequest{
		Amount:      currency.Cents(pay.Amount),
		Currency:    pay.Currency,
		Token:       pay.Account.Number, // Card nonce from client
		CustomerID:  usr.Accounts.Square.CustomerId,
		OrderID:     ord.Id(),
		Description: pay.Description,
	}

	result, err := proc.Authorize(context.Background(), req)
	if err != nil {
		log.Warn("Square authorize failed for payment '%s': %v", pay.Id(), err)
		return err
	}

	// Update payment with Square response
	pay.Account.Square.PaymentId = result.TransactionID
	pay.Account.Square.LocationId = sqCfg.LocationId
	// pay.Live must follow the SAME authority as the charge environment, so a
	// sandbox authorization is never recorded as a live payment (and vice versa).
	pay.Live = !org.TestMode()

	// Update user's Square account
	usr.Accounts.Square.CustomerId = req.CustomerID

	// Store checkout metadata for webhook verification: user's IAM sub (Hanzo ID), org, and plan.
	// The order ID (req.OrderID) is the server-side source of truth. We store the Hanzo IAM
	// user sub on the order so the webhook can look up who bought it without trusting
	// webhook metadata or reference_id.
	if ord.Metadata == nil {
		ord.Metadata = make(types.Map)
	}
	ord.Metadata["hanzo_user_sub"] = usr.Id()
	ord.Metadata["hanzo_org"] = org.Name
	// If this order contains a one-time plan (founders-edition), record it for webhook validation.
	// The plan ID is checked from the order's line items at checkout creation time.
	for _, item := range ord.Items {
		if strings.HasPrefix(item.ProductId, "founders") || item.ProductId == "founders-edition" {
			ord.Metadata["plan"] = "founders-edition"
			break
		}
	}

	log.Info("Square authorized payment '%s' → transaction '%s'", pay.Id(), result.TransactionID)
	return nil
}
