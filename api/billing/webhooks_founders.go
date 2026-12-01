package billing

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/hanzoai/commerce/billing/engine"
	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/log"
	"github.com/hanzoai/commerce/models/billingevent"
	"github.com/hanzoai/commerce/models/billinginvoice"
	"github.com/hanzoai/commerce/models/entitlement"
	ordermodel "github.com/hanzoai/commerce/models/order"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/subscription"
	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/payment/processor"
	"github.com/hanzoai/commerce/util/nscontext"
)

const foundersEditionPlanSlug = "founders-edition"
const foundersEditionCents = 9900

func explicitPaymentCurrency(data map[string]interface{}) currency.Type {
	if m, ok := data["amount_money"].(map[string]interface{}); ok {
		if c := stringField(m, "currency"); c != "" {
			return currency.Type(strings.ToLower(c))
		}
		return ""
	}
	if c := stringField(data, "currency"); c != "" {
		return currency.Type(strings.ToLower(c))
	}
	return ""
}

// applyFoundersEditionGrant handles the Founders Edition one-time plan grant on
// settled Square payment callbacks. All identity and plan metadata are read from
// the server-side Order stored at checkout creation, never from webhook fields.
func applyFoundersEditionGrant(ctx context.Context, db *datastore.Datastore, org *organization.Organization, event *processor.WebhookEvent) error {
	if event.Data == nil {
		return nil
	}

	pay := unwrapObject(event.Data, "payment")
	paymentID := stringField(pay, "id")
	if paymentID == "" {
		return nil
	}

	st := stringField(pay, "status")
	if !processor.Settled(st) {
		return nil
	}

	amount, _ := settlementAmount(pay)
	cur := explicitPaymentCurrency(pay)
	if amount != foundersEditionCents || cur != currency.USD {
		log.Warn("founders-edition grant: payment %s amount=%d currency=%s does not match founders-edition (9900 USD)", paymentID, amount, cur)
		return nil
	}

	squareOrderID := stringField(pay, "reference_id")
	if squareOrderID == "" {
		log.Warn("founders-edition grant: payment %s has no reference_id (Square order ID)", paymentID)
		return nil
	}

	ord := ordermodel.New(db)
	if err := ord.GetById(squareOrderID); err != nil {
		// Non-Founders Square payments (e.g. balance reloads, starting-balance top-ups)
		// set reference_id to org/user/reload tokens that are neither Order hashids nor
		// present in the orders table. Treat missing or non-order reference_ids as
		// non-Founders payments so unrelated webhooks never 503.
		if errors.Is(err, datastore.ErrNoSuchEntity) || errors.Is(err, datastore.ErrInvalidKey) || errors.Is(err, strconv.ErrSyntax) {
			log.Warn("founders-edition grant: order %s not found in org %s (%v)", squareOrderID, org.Name, err)
			return nil
		}
		return fmt.Errorf("founders-edition grant: read order %s: %w", squareOrderID, err)
	}
	if rm, ok := pay["refunded_money"].(map[string]interface{}); ok {
		if refunded, ok := numberField(rm, "amount"); ok && refunded >= foundersEditionCents {
			log.Warn("founders-edition grant: payment %s already refunded (%d cents) for order %s", paymentID, refunded, squareOrderID)
			return nil
		}
	}
	existingRows, err := entitlement.FindByOrder(ctx, squareOrderID)
	if err != nil {
		return fmt.Errorf("founders-edition grant: check existing order %s: %w", squareOrderID, err)
	}
	for _, r := range existingRows {
		if r.RevokedAt != "" {
			log.Warn("founders-edition grant: order %s was previously revoked at %s; ignoring replay", squareOrderID, r.RevokedAt)
			return nil
		}
	}

	var planSlug, userSub, orderOrg string
	if ord.Metadata != nil {
		planSlug, _ = ord.Metadata["plan"].(string)
		userSub, _ = ord.Metadata["hanzo_user_sub"].(string)
		orderOrg, _ = ord.Metadata["hanzo_org"].(string)
	}
	if planSlug != foundersEditionPlanSlug {
		log.Warn("founders-edition grant: order %s plan=%q is not founders-edition", squareOrderID, planSlug)
		return nil
	}
	if strings.TrimSpace(userSub) == "" || strings.TrimSpace(orderOrg) == "" {
		log.Warn("founders-edition grant: order %s missing hanzo_user_sub or hanzo_org in metadata", squareOrderID)
		return nil
	}

	_, created, err := entitlement.GrantWithPayment(ctx, orderOrg, userSub, foundersEditionPlanSlug, squareOrderID, paymentID, int64(amount))
	if err != nil {
		return fmt.Errorf("founders-edition grant: %w", err)
	}

	if created {
		evtDB := datastore.New(nscontext.WithNamespace(ctx, strings.ToLower(strings.TrimSpace(orderOrg))))
		evt := billingevent.New(evtDB)
		evt.Type = "purchase_completed"
		evt.ObjectType = foundersEditionPlanSlug
		evt.ObjectId = squareOrderID
		evt.Livemode = !org.TestMode()
		evt.Data = map[string]interface{}{
			"plan":         foundersEditionPlanSlug,
			"order":        squareOrderID,
			"payment":      paymentID,
			"user":         userSub,
			"org":          orderOrg,
			"amount_cents": foundersEditionCents,
			"currency":     "USD",
		}
		if err := evt.Create(); err != nil {
			log.Warn("founders-edition grant: failed to emit purchase_completed for %s: %v", squareOrderID, err)
		}
	}

	return nil
}

// applyFoundersEditionRefund revokes Founders Edition entitlements ONLY on a
// COMPLETED full refund (refunded amount == settled order amount).
func applyFoundersEditionRefund(ctx context.Context, _ *datastore.Datastore, org *organization.Organization, event *processor.WebhookEvent) error {
	if event.Data == nil {
		return nil
	}

	obj := unwrapObject(event.Data, "refund")
	refundID := stringField(obj, "id")
	if refundID == "" {
		return nil
	}

	if strings.ToUpper(stringField(obj, "status")) != "COMPLETED" {
		return nil
	}

	paymentID := stringField(obj, "payment_id")
	if paymentID == "" {
		if dp, ok := obj["disputed_payment"].(map[string]interface{}); ok {
			paymentID = stringField(dp, "payment_id")
		}
	}
	if paymentID == "" {
		return nil
	}

	rows, err := entitlement.FindByPayment(ctx, paymentID)
	if err != nil {
		return fmt.Errorf("founders-edition refund: lookup payment %s: %w", paymentID, err)
	}
	if len(rows) == 0 {
		return nil
	}

	squareOrderID := rows[0].Order
	orderOrg := rows[0].Org
	orderAmount := rows[0].AmountCents
	if orderAmount <= 0 {
		orderAmount = foundersEditionCents
	}

	refundAmount, _ := settlementAmount(obj)
	if cur := explicitPaymentCurrency(obj); cur != "" && cur != currency.USD {
		log.Warn("founders-edition refund: refund %s currency=%s != usd for order %s", refundID, cur, squareOrderID)
		return nil
	}
	if int64(refundAmount) != orderAmount {
		log.Warn("founders-edition refund: partial refund %d != order amount %d for order %s", refundAmount, orderAmount, squareOrderID)
		return nil
	}

	count, err := entitlement.RevokeByOrder(ctx, squareOrderID)
	if err != nil {
		return fmt.Errorf("founders-edition revoke: %w", err)
	}

	if count > 0 {
		evtDB := datastore.New(nscontext.WithNamespace(ctx, strings.ToLower(strings.TrimSpace(orderOrg))))
		evt := billingevent.New(evtDB)
		evt.Type = "refund_completed"
		evt.ObjectType = foundersEditionPlanSlug
		evt.ObjectId = squareOrderID
		evt.Livemode = !org.TestMode()
		evt.Data = map[string]interface{}{
			"plan":          foundersEditionPlanSlug,
			"order":         squareOrderID,
			"payment":       paymentID,
			"revoked_count": count,
			"refund_id":     refundID,
			"amount_cents":  int64(refundAmount),
		}
		if err := evt.Create(); err != nil {
			log.Warn("founders-edition refund: failed to emit refund_completed for %s: %v", squareOrderID, err)
		}
	}

	return nil
}

// revokeOneTimeEntitlementsOnClawback revokes any durable one-time plan
// entitlement (e.g. Founders Edition) funded by paymentID/invoiceID once the
// invoice is fully refunded (cumulative refunded >= paid) or its dispute is lost.
// Works uniformly across Square, Stripe, and wallet/PayPal sales.
func revokeOneTimeEntitlementsOnClawback(ctx context.Context, db *datastore.Datastore, org *organization.Organization, paymentID, invoiceID, refID string, isDispute bool, state string) error {
	if isDispute && state != "LOST" && state != "ACCEPTED" {
		return nil
	}
	inv := billinginvoice.New(db)
	if invoiceID != "" {
		if err := inv.GetById(invoiceID); err != nil {
			return nil
		}
		if !isDispute && (inv.AmountPaid <= 0 || inv.Refunded() < inv.AmountPaid) {
			return nil // partial refund leaves entitlement active
		}
	}

	rows, err := entitlement.FindByPayment(ctx, paymentID)
	if err != nil {
		return fmt.Errorf("one-time entitlement lookup payment %s: %w", paymentID, err)
	}
	if len(rows) == 0 && inv.SubscriptionId != "" {
		rows, err = entitlement.FindByOrder(ctx, inv.SubscriptionId)
		if err != nil {
			return fmt.Errorf("one-time entitlement lookup order %s: %w", inv.SubscriptionId, err)
		}
	}
	if len(rows) == 0 {
		return nil
	}

	revokedOrders := map[string]bool{}
	for _, row := range rows {
		if !row.Active || revokedOrders[row.Order] {
			continue
		}
		revokedOrders[row.Order] = true
		count, rerr := entitlement.RevokeByOrder(ctx, row.Order)
		if rerr != nil {
			return fmt.Errorf("one-time entitlement revoke order %s: %w", row.Order, rerr)
		}
		if sub := subscription.New(db); sub.GetById(row.Order) == nil && sub.Status != subscription.Canceled {
			_ = engine.CancelSubscription(sub, false)
			_ = sub.Update()
		}
		if count > 0 {
			orderOrg := strings.ToLower(strings.TrimSpace(row.Org))
			if orderOrg == "" && org != nil {
				orderOrg = strings.ToLower(strings.TrimSpace(org.Name))
			}
			evtDB := datastore.New(nscontext.WithNamespace(ctx, orderOrg))
			evt := billingevent.New(evtDB)
			evt.Type = "refund_completed"
			evt.ObjectType = row.Plan
			evt.ObjectId = row.Order
			if org != nil {
				evt.Livemode = !org.TestMode()
			}
			evt.Data = map[string]interface{}{
				"plan":          row.Plan,
				"order":         row.Order,
				"payment":       paymentID,
				"revoked_count": count,
				"refund_id":     refID,
				"amount_cents":  row.AmountCents,
			}
			if err := evt.Create(); err != nil {
				log.Warn("one-time entitlement refund: failed to emit refund_completed for %s: %v", row.Order, err)
			}
		}
	}
	return nil
}
