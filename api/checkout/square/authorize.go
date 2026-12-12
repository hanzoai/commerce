package square

import (
	"context"
	"errors"
	"strings"

	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/payment/processor"
	squarelib "hanzo.ai/commerce/thirdparty/square"
	"hanzo.ai/commerce/types"
)

var ErrSquareNotConfigured = errors.New("square is not configured for this organization")

func Authorize(org *organization.Organization, ord *order.Order, usr *user.User, pay *payment.Payment) error {
	if org == nil {
		return ErrSquareNotConfigured
	}
	sqCfg := org.SquareConfig(org.TestMode())
	if strings.TrimSpace(sqCfg.AccessToken) == "" || strings.TrimSpace(sqCfg.LocationId) == "" {
		return ErrSquareNotConfigured
	}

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
