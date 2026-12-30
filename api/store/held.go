package store

import (
	"context"
	"errors"
	"time"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/cart"
	"hanzo.ai/commerce/models/lineitem"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/payment/processor"
)

// A card paid in the browser is only authorized. The money is taken here, after
// the cart has been priced again, the order made and its stock held. Anything
// that refuses the order first cancels the authorization, so nothing is charged.
// The shopper's request and the provider's webhook both finish through here.

// abandon cancels a payment that will not become an order. A payment the
// provider will not cancel (it was captured) is left for its webhook.
func abandon(ctx context.Context, pays Payments, car *cart.Cart, intent string) {
	if err := pays.CancelIntent(ctx, intent); err != nil {
		log.Warn("cart %s: payment intent %s not cancelled: %v", car.Id(), intent, err, ctx)
		return
	}
	// Written over a fresh read: a stale copy would reopen a cart paid meanwhile.
	fresh := cart.New(car.Datastore())
	if err := fresh.GetById(car.Id()); err != nil {
		log.Error("cart %s: not read: %v", car.Id(), err, ctx)
		return
	}
	if fresh.Status == cart.Ordered {
		return
	}
	writeStoredPaymentCollection(fresh, nil)
	countCancelled(fresh)
	if err := bumpAttempt(fresh); err != nil {
		log.Error("cart %s: new attempt not recorded: %v", car.Id(), err, ctx)
	}
}

func sameLines(a, b []lineitem.LineItem) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if lineSource(a[i]) != lineSource(b[i]) || a[i].Quantity != b[i].Quantity {
			return false
		}
	}
	return true
}

var (
	errCheckoutFailed = &checkoutError{409, "checkout_failed", "the last attempt did not complete; try again"}
	errUnknownPayment = &checkoutError{502, "payment_unknown", "the payment outcome is not known yet; try again"}
)

// finishHeld turns the cart and its authorized payment into a paid order.
func finishHeld(ctx context.Context, org *organization.Organization, pays Payments, db *datastore.Datastore, car *cart.Cart, intent string, expected *int64, now time.Time) (*order.Order, error) {
	refuse := func(why error) (*order.Order, error) {
		abandon(ctx, pays, car, intent)
		return nil, why
	}
	// A paid cart starts no other payment: one still on the card is given back.
	if o, ok := paidOrder(db, car); ok {
		settleCart(ctx, db, car)
		if orderMeta(o)[omPI] != intent {
			if err := pays.CancelIntent(ctx, intent); err != nil {
				log.Warn("order %s: second payment intent %s not cancelled: %v", o.Id(), intent, err, ctx)
			}
		}
		return o, nil
	}
	if o, ok := loadOrder(db, orderIDOf(car)); ok && orderMeta(o)[omPI] == intent {
		st, err := pays.Authorization(ctx, intent)
		if err != nil {
			return nil, errUnknownPayment
		}
		if st == processor.AuthCaptured {
			return confirmOrder(ctx, org, pays, db, o.Id(), intent, int64(o.Total), string(o.Currency), now)
		}
	}
	q, qerr := quoteCart(db, car)
	if qerr != nil {
		return refuse(qerr)
	}
	if expected != nil && *expected != int64(q.total) {
		car.Items, car.Shipping = q.lines, q.shipping
		recalculateCartTotals(car)
		return refuse(&checkoutError{409, "price_changed", "the total changed; review the cart"})
	}
	// What the provider says of the payment comes first, before any order or
	// hold is made for it. Reading takes nothing.
	id := orderIDOf(car)
	pay := processor.PaymentRequest{
		Amount: q.total, Currency: q.cur, Description: "Order " + id, OrderID: id,
		Token: intent, IdempotencyKey: "cd-" + id,
		Metadata: map[string]any{"cart_id": car.Id(), "org": org.Name},
	}
	res, err := pays.Charge(ctx, pay)
	var held *processor.AwaitingCapture
	var action *processor.ActionRequired
	authorized := errors.As(err, &held)
	switch {
	case authorized, err == nil && res != nil && res.Success:
	case errors.As(err, &action):
		return nil, action
	case err == nil || !isDeclined(err):
		return nil, errUnknownPayment
	case res != nil && res.Status == "requires_capture":
		// Authorized for something other than this cart now costs.
		return refuse(&checkoutError{402, "payment_declined", "the payment was declined"})
	default:
		// The buyer has not paid: nothing is held on their card.
		return nil, &checkoutError{402, "payment_declined", "the payment was declined"}
	}

	o, err := ensureOrder(db, car, q, id, org.NativeCheckout != "live", now)
	if err != nil {
		return nil, err
	}
	switch stateOf(o) {
	case stConfirmed:
		return o, runConfirmEffects(ctx, org, db, id)
	case stReleased, stRefunded:
		return refuse(errCheckoutFailed)
	}
	if o.Total != q.total || !sameLines(o.Items, q.lines) {
		if err := releaseOrder(ctx, org, pays, db, id, "changed", false); err != nil {
			return nil, err
		}
		return refuse(errCheckoutFailed)
	}
	if err := holdOrder(db, o, now); err != nil {
		if errors.Is(err, stockledgerInsufficient) {
			_ = releaseOrder(ctx, org, pays, db, id, "out_of_stock", false)
			return refuse(&checkoutError{409, "out_of_stock", "an item sold out while you were checking out"})
		}
		return nil, &checkoutError{503, "stock_busy", "stock is busy, try again"}
	}
	if _, _, err := mutateOrder(db, id, func(o *order.Order) bool {
		if orderMeta(o)[omPI] == intent {
			return false
		}
		orderMeta(o)[omPI] = intent
		return true
	}); err != nil {
		return nil, err
	}

	if authorized {
		if _, cerr := pays.Capture(ctx, intent, q.cur.Amount(q.total)); cerr != nil {
			log.Warn("order %s: capture not confirmed: %v", id, cerr, ctx)
		}
		// Read it again: another worker may have captured it first.
		res, err = pays.Charge(ctx, pay)
		authorized = err != nil
	}
	switch {
	case !authorized && res != nil && res.Success:
		if live, ok := res.Metadata["livemode"].(bool); ok && live != (org.NativeCheckout == "live") {
			_ = releaseOrder(ctx, org, pays, db, id, "payment_mode_mismatch", false)
			return refuse(&checkoutError{402, "payment_mode_mismatch", "payment mode does not match store environment"})
		}
		o, err = confirmOrder(ctx, org, pays, db, id, res.TransactionID, int64(q.total), string(q.cur), now)
		if err != nil {
			return nil, err
		}
		if fresh, _, ok := findOrgCart(ctx, org, car.Id()); ok {
			markPaymentCollectionCompleted(fresh, now)
			_ = fresh.Update()
		}
		return o, nil
	default:
		// The capture was not answered: the order and its hold stay, and the same
		// request or the provider's webhook finishes it.
		return nil, errUnknownPayment
	}
}

// errPaymentUnread is an order whose payment could not be read: it is neither
// released nor completed until it can be.
var errPaymentUnread = errors.New("the payment's state could not be read")

// settle completes a pending order whose payment was captured, and reports that
// it did. It errs where the state cannot be known.
func settle(ctx context.Context, org *organization.Organization, pays Payments, db *datastore.Datastore, orderID, reason string) (bool, error) {
	o, ok := loadOrder(db, orderID)
	if !ok || stateOf(o) != stPending {
		return false, nil
	}
	pi, _ := orderMeta(o)[omPI].(string)
	if pi == "" {
		// A charge sent and never answered leaves nothing to read: only the
		// webhook can say, so expiry does not end it.
		if asked, _ := orderMeta(o)[omCharging].(bool); asked && reason == "expired" {
			return false, errPaymentUnread
		}
		return false, nil
	}
	if pays == nil {
		return false, errPaymentUnread
	}
	st, err := pays.Authorization(ctx, pi)
	// A bank check nobody finished is still pending. At expiry it is cancelled: the
	// provider cancels only what it has taken nothing for.
	if err == nil && st == processor.AuthPending && reason == "expired" {
		if cerr := pays.CancelIntent(ctx, pi); cerr == nil {
			return false, nil
		}
	}
	switch {
	case err != nil || st == processor.AuthPending:
		return false, errPaymentUnread
	case st != processor.AuthCaptured:
		return false, nil
	}
	_, err = confirmOrder(ctx, org, pays, db, orderID, pi, int64(o.Total), string(o.Currency), time.Now())
	return err == nil, err
}
