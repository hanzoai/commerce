// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/money"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/mail"
	"hanzo.ai/commerce/models/cart"
	"hanzo.ai/commerce/models/lineitem"
	"hanzo.ai/commerce/models/mixin"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/models/shippingoption"
	"hanzo.ai/commerce/models/types/accounts"
	"hanzo.ai/commerce/models/types/currency"
	pay "hanzo.ai/commerce/payment"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/payment/providers/stripe"
	"hanzo.ai/commerce/util/json/http"
	"hanzo.ai/commerce/util/webhook"
)

// Native storefront checkout: a validated cart becomes a pending order, its stock
// is held, the payment is charged through a PaymentIntent keyed by the order, and
// the order is confirmed once, by whichever of the synchronous answer or the signed
// webhook reports the money first.
//
// Every step states an end result and may be repeated: the order is created if
// absent (swap), a hold is taken under a fixed id, the charge carries the order's
// idempotency key, and each effect of confirming or releasing an order is recorded
// on the order by a swap once done. A crash, a retried request or a repeated
// webhook resumes where the last one stopped and changes nothing twice.
//
// Not through checkout/retail: that core prices from Price rows, stocks only
// variants linked to inventory items and ships through service zones; this
// catalogue is priced on the variant, counts stock on the variant or product, and
// ships flat-rate options, and the cart API already reads it that way.

const (
	holdTTL = 30 * time.Minute

	stPending   = "pending"
	stConfirmed = "confirmed"
	stReleased  = "released"
	stRefunded  = "refunded"

	omState    = "_checkout"
	omPI       = "_pi"
	omCharging = "_charging"
	omEvents   = "_events"
	omFx       = "_fx"
	omCart     = "_cart"
	omExpires  = "_expires"
	omReason   = "_reason"
	omTrack    = "_tracking"
	// omIncident is what a person has to look at: a capture that is not the
	// order's amount.
	omIncident = "_incident"

	cartMetaAttempt = "_attempt"
)

// Payments is the payment provider a checkout charges through.
type Payments interface {
	Charge(ctx context.Context, req processor.PaymentRequest) (*processor.PaymentResult, error)
	CancelIntent(ctx context.Context, id string) error
	Authorization(ctx context.Context, id string) (processor.AuthState, error)
	processor.CaptureReader
	Capture(ctx context.Context, id string, amount money.Amount) (*processor.PaymentResult, error)
	Refund(ctx context.Context, req processor.RefundRequest) (*processor.RefundResult, error)
	ValidateWebhook(ctx context.Context, payload []byte, signature string) (*processor.WebhookEvent, error)
}

var _ Payments = (*stripe.Provider)(nil)

// nativeCheckout reports whether org's shoppers complete their carts here.
func nativeCheckout(org *organization.Organization) bool {
	return org != nil && (org.NativeCheckout == "test" || org.NativeCheckout == "live")
}

// ErrPaymentsNotConfigured is an org with no usable Stripe keys of its mode.
var ErrPaymentsNotConfigured = errors.New("payments are not configured for this store")

// PaymentsFor is the org's payment provider. The default reads the org's own
// Stripe keys and webhook secret from the secret plane (orgs/<org>/stripe/
// STRIPE_TEST_ACCESS_TOKEN, STRIPE_TEST_PUBLISHABLE_KEY, STRIPE_TEST_WEBHOOK_SECRET;
// the same names with LIVE for live) as the org, for the mode NativeCheckout names.
// A key of the other mode is dropped, so "test" can never charge a live account.
var PaymentsFor = stripePayments

func stripePayments(ctx context.Context, org *organization.Organization) (Payments, error) {
	if org == nil {
		return nil, ErrPaymentsNotConfigured
	}
	live := org.NativeCheckout == "live"
	o := *org
	o.Live = live
	pay.Hydrate(zip.WithCaller(ctx, zip.Caller{Org: org.Name}), &o, "stripe")
	// Use OwnStripeKeys ONLY: a merchant store's customers are NEVER charged
	// to Hanzo's platform Stripe account or a mismatched mode's keys.
	keys := pay.OwnStripeKeys(&o)
	if keys.SecretKey == "" {
		return nil, ErrPaymentsNotConfigured
	}
	// Without the webhook a payment whose answer is lost has no way home.
	hook := o.Stripe.Test.WebhookSecret
	if live {
		hook = o.Stripe.Live.WebhookSecret
	}
	if hook == "" {
		return nil, ErrPaymentsNotConfigured
	}
	return stripe.NewProvider(stripe.Config{SecretKey: keys.SecretKey, PublishableKey: keys.PublishableKey, WebhookSecret: hook}), nil
}

// Effects an order's confirmation sends outward, replaceable by the host.
var (
	// EmitOrderEvent hands an order event to Hanzo Flow's subscribers (supplier fulfilment).
	EmitOrderEvent = func(ctx context.Context, org, event string, data map[string]any) error {
		webhook.Emit(ctx, org, event, data)
		return nil
	}
	// SendOrderMail sends one transactional email to the customer.
	SendOrderMail = func(ctx context.Context, to, subject, body string) error {
		return mail.Send(ctx, []string{to}, subject, body)
	}
	// SendOrderMailKeyed dispatches one customer order email with a deterministic,
	// tenant/order/message/digest-bound effect identifier and returns the provider
	// receipt. When nil, dispatch routes through SendOrderMail with mail.WithDispatch
	// and mail.WithReceiptSink (which automatically invokes mail.KeyedSender when installed).
	SendOrderMailKeyed func(ctx context.Context, req mail.DispatchRequest) (mail.DeliveryReceipt, error)
)

type checkoutError struct {
	status int
	code   string
	msg    string
}

func (e *checkoutError) Error() string { return e.code + ": " + e.msg }

func failWith(c *zip.Ctx, e *checkoutError) error {
	return http.Render(c, e.status, map[string]any{"error": map[string]any{"type": e.code, "message": e.msg}})
}

func isDeclined(err error) bool {
	var a interface{ Answered() bool }
	return (errors.As(err, &a) && a.Answered()) ||
		errors.Is(err, processor.ErrPaymentDeclined) ||
		errors.Is(err, processor.ErrInsufficientFunds) ||
		errors.Is(err, processor.ErrCurrencyNotSupported) ||
		errors.Is(err, processor.ErrInvalidPaymentRequest)
}

// ---- cart -> quote -------------------------------------------------------

type quote struct {
	lines    []lineitem.LineItem
	lineSum  currency.Cents
	shipping currency.Cents
	shipName string
	total    currency.Cents
	cur      currency.Type
}

func cartAttempt(car *cart.Cart) int {
	switch v := car.Metadata["_attempt"].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return 1
}

func orderIDOf(car *cart.Cart) string {
	return "ord_" + strings.TrimPrefix(car.Id(), "cart_") + "_" + strconv.Itoa(cartAttempt(car))
}

func lineSource(li lineitem.LineItem) string {
	if li.VariantId != "" {
		return li.VariantId
	}
	return li.ProductId
}

func holdID(orderID string, li lineitem.LineItem) string {
	return orderID + "/" + lineSource(li)
}

// resolveOrgShippingOption finds a non-deleted shipping option inside the org's
// namespaced datastore whether keyed by hashid or by a custom string id (e.g.
// "so_ddp_ie"), matching every id advertised by GET /store/shipping-options.
func resolveOrgShippingOption(db *datastore.Datastore, optionID string) (*shippingoption.ShippingOption, bool) {
	optionID = strings.TrimSpace(optionID)
	if optionID == "" {
		return nil, false
	}
	so := shippingoption.New(db)
	if err := so.GetById(optionID); err == nil && so.Key().Kind() == so.Kind() && !so.Deleted {
		return so, true
	}
	so = shippingoption.New(db)
	if err := so.Get(db.NewKey(so.Kind(), optionID, 0, nil)); err == nil && so.Key().Kind() == so.Kind() && !so.Deleted {
		return so, true
	}
	var rows []*shippingoption.ShippingOption
	if _, err := shippingoption.Query(db).GetAll(&rows); err == nil {
		for _, r := range rows {
			if r != nil && !r.Deleted && r.Id() == optionID {
				return r, true
			}
		}
	}
	return nil, false
}

// quoteCart prices the cart again from the catalogue: nothing the cart stored is
// trusted. It refuses a cart that cannot be sold as it stands.
func quoteCart(db *datastore.Datastore, car *cart.Cart) (*quote, *checkoutError) {
	if len(car.Items) == 0 {
		return nil, &checkoutError{400, "empty_cart", "the cart is empty"}
	}
	if len(car.CouponCodes) > 0 {
		return nil, &checkoutError{409, "promo_unsupported", "promo codes are not applied by this checkout"}
	}
	if !strings.Contains(car.Email, "@") {
		return nil, &checkoutError{400, "email_required", "an email address is required"}
	}
	if a := car.ShippingAddress; strings.TrimSpace(a.Line1) == "" || strings.TrimSpace(a.City) == "" || strings.TrimSpace(a.Country) == "" {
		return nil, &checkoutError{400, "shipping_address_required", "a shipping address is required"}
	}
	methods := readStoredShippingMethods(car)
	if len(methods) != 1 {
		return nil, &checkoutError{400, "shipping_method_required", "choose one shipping method"}
	}
	so, ok := resolveOrgShippingOption(db, methods[0].ShippingOptionID)
	if !ok {
		return nil, &checkoutError{409, "shipping_unavailable", "the chosen shipping method is no longer offered"}
	}

	q := &quote{shipping: so.Amount, shipName: so.Name, cur: car.Currency}
	for _, li := range car.Items {
		fresh, ok := resolvePublicCartLineItem(db, lineSource(li))
		if !ok {
			return nil, &checkoutError{409, "item_unavailable", "an item in the cart is no longer for sale"}
		}
		if fresh.Price <= 0 {
			return nil, &checkoutError{409, "item_unpriced", "an item in the cart has no price"}
		}
		if fresh.Currency != "" && car.Currency != "" && !strings.EqualFold(string(fresh.Currency), string(car.Currency)) {
			return nil, &checkoutError{409, "currency_mismatch", "an item is not sold in the cart's currency"}
		}
		fresh.Quantity = li.Quantity
		if err := checkStockForOrder(fresh, li.Quantity, orderIDOf(car)); err != nil {
			return nil, &checkoutError{409, "out_of_stock", err.Error()}
		}
		q.lineSum += fresh.TotalPrice()
		q.lines = append(q.lines, *fresh)
	}
	q.total = q.lineSum + q.shipping
	return q, nil
}

// ---- order ---------------------------------------------------------------

func loadOrder(db *datastore.Datastore, id string) (*order.Order, bool) {
	o := order.New(db)
	if err := o.Get(db.NewKey(o.Kind(), id, 0, nil)); err != nil || o.Key().Kind() != o.Kind() {
		return nil, false
	}
	return o, true
}

func orderMeta(o *order.Order) map[string]any {
	if o.Metadata == nil {
		o.Metadata = map[string]any{}
	}
	return o.Metadata
}

func stateOf(o *order.Order) string { s, _ := orderMeta(o)[omState].(string); return s }

// fxLease is how long a worker's claim on an effect holds against another worker
// before a crashed claimant is presumed gone.
const fxLease = 2 * time.Minute

// An effect is recorded on the order as true when done, or as the unix time a
// worker claimed it.
func fxState(o *order.Order, k string) (done bool, claimedAt int64) {
	m, _ := orderMeta(o)[omFx].(map[string]any)
	switch v := m[k].(type) {
	case bool:
		return v, 0
	case float64:
		return false, int64(v)
	}
	return false, 0
}

func setFx(o *order.Order, k string, v any) {
	m, _ := orderMeta(o)[omFx].(map[string]any)
	if m == nil {
		m = map[string]any{}
	}
	if v == nil {
		delete(m, k)
	} else {
		m[k] = v
	}
	orderMeta(o)[omFx] = m
}

// mutateOrder reads the order, applies f and writes it by swap, again from the
// read while another writer got in first. It reports whether f changed it.
func mutateOrder(db *datastore.Datastore, id string, f func(o *order.Order) bool) (*order.Order, bool, error) {
	for range mixin.Rounds() {
		o, ok := loadOrder(db, id)
		if !ok {
			return nil, false, fmt.Errorf("order %s not found", id)
		}
		if !f(o) {
			return o, false, nil
		}
		won, err := o.Swap()
		if err != nil {
			return nil, false, err
		}
		if won {
			return o, true, nil
		}
	}
	return nil, false, errors.New("order changed under too many writers, try again")
}

// ensureOrder creates the pending order for the cart's current attempt, or finds
// the one already created (a retry, a second tab, a crash between steps).
func ensureOrder(db *datastore.Datastore, car *cart.Cart, q *quote, id string, test bool, now time.Time) (*order.Order, error) {
	if o, ok := loadOrder(db, id); ok {
		return o, nil
	}
	o := order.New(db)
	if err := o.SetKey(db.NewKey(o.Kind(), id, 0, nil)); err != nil {
		return nil, err
	}
	o.Status = order.OnHold
	o.PaymentStatus = payment.Unpaid
	o.CartId = car.Id()
	o.Email = strings.ToLower(strings.TrimSpace(car.Email))
	o.UserId, _ = car.Metadata[cartMetaOwnerUser].(string)
	o.Currency = q.cur
	o.Items = q.lines
	o.LineTotal, o.Subtotal = q.lineSum, q.lineSum
	o.Shipping = q.shipping
	o.ShippingMethod = q.shipName
	o.Total, o.Balance = q.total, q.total
	o.ShippingAddress = car.ShippingAddress
	o.BillingAddress = car.BillingAddress
	if o.BillingAddress.Line1 == "" {
		o.BillingAddress = o.ShippingAddress
	}
	o.Test = test
	m := orderMeta(o)
	m[omState] = stPending
	m[omCart] = car.Id()
	m[omExpires] = now.Add(holdTTL).Unix()
	won, err := o.Swap()
	if err != nil {
		return nil, err
	}
	if !won {
		if existing, ok := loadOrder(db, id); ok {
			return existing, nil
		}
		return nil, errors.New("order not created")
	}
	return o, nil
}

// holdOrder holds the stock of every line under the order. All or nothing: a
// line that cannot be held returns what the order already took.
func holdOrder(db *datastore.Datastore, o *order.Order, now time.Time) error {
	// A test order is marked Test and takes nothing off the shelf.
	if o.Test {
		return nil
	}
	exp := now.Add(holdTTL).Unix()
	for i, li := range o.Items {
		if err := holdLine(db, li, holdID(o.Id(), li), li.Quantity, now.Unix(), exp); err != nil {
			for _, taken := range o.Items[:i] {
				_ = returnLine(db, taken, holdID(o.Id(), taken))
			}
			return err
		}
	}
	return nil
}

// ---- confirm / release -----------------------------------------------------

var (
	errLateOutOfStock = errors.New("paid after the stock was released and no longer available")
	errOrderRefunded  = errors.New("order was refunded")
	// errPaymentMismatch is a capture that is not the order's amount: the order
	// stays unpaid for a person to settle.
	errPaymentMismatch = errors.New("the captured payment does not match the order")
)

// confirmOrder makes the order a paid order, once. The amount and currency the
// provider says it captured on piID must be the order's. It may run any number of times for one order, from the
// synchronous charge, a webhook, or a retry of either: the state moves by one swap
// and every effect after it is recorded once done.
func confirmOrder(ctx context.Context, org *organization.Organization, pays Payments, db *datastore.Datastore, orderID, piID string, now time.Time) (*order.Order, error) {
	o, ok := loadOrder(db, orderID)
	if !ok {
		return nil, fmt.Errorf("order %s not found", orderID)
	}
	paid, cur, err := pays.Captured(ctx, piID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errPaymentUnread, err)
	}
	if paid != o.Total || !strings.EqualFold(string(cur), string(o.Currency)) {
		if err := recordMismatch(db, orderID, piID, paid, cur, now); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %d %s for an order of %d %s", errPaymentMismatch, paid, cur, o.Total, o.Currency)
	}
	if stateOf(o) == stRefunded {
		return nil, errOrderRefunded
	}
	if st := stateOf(o); st != stConfirmed {
		// A payment that arrives after its order was released (a late webhook) needs
		// the stock again; if it is gone the money goes back.
		if err := holdOrder(db, o, now); err != nil {
			if errors.Is(err, errStockContention) {
				return nil, err
			}
			if rerr := refundOrder(ctx, pays, db, o, piID); rerr != nil {
				return nil, rerr
			}
			return nil, errLateOutOfStock
		}
		o, _, err = mutateOrder(db, orderID, func(o *order.Order) bool {
			if stateOf(o) == stConfirmed || stateOf(o) == stRefunded {
				return false
			}
			m := orderMeta(o)
			m[omState], m[omPI] = stConfirmed, piID
			o.Status, o.PaymentStatus = order.Open, payment.Paid
			o.Paid, o.Balance = o.Total, 0
			return true
		})
		if err != nil {
			return nil, err
		}
	}
	return o, runConfirmEffects(ctx, org, db, orderID)
}

// recordMismatch writes on the order what was captured, what was expected and
// when, where the store's staff read it. A repeat of the same capture keeps the
// first time.
func recordMismatch(db *datastore.Datastore, orderID, piID string, paid currency.Cents, cur currency.Type, now time.Time) error {
	_, _, err := mutateOrder(db, orderID, func(o *order.Order) bool {
		m := orderMeta(o)
		seen, _ := m[omIncident].(map[string]any)
		if seen["payment"] == piID && fmt.Sprint(seen["captured"]) == fmt.Sprint(int64(paid)) {
			return false
		}
		m[omIncident] = map[string]any{
			"payment": piID, "at": now.UTC().Format(time.RFC3339),
			"captured": int64(paid), "captured_currency": string(cur),
			"expected": int64(o.Total), "expected_currency": string(o.Currency),
		}
		return true
	})
	return err
}

// recordPayment writes what the merchant's payments screen reads for the order: a
// payment under the order's key, paid or refunded. It is idempotent: the row has one
// id per order and the write is by swap.
func recordPayment(db *datastore.Datastore, o *order.Order, piID string, status payment.Status, amount currency.Cents) error {
	key := db.NewKey("payment", "pay_"+o.Id(), 0, o.Key())
	for range mixin.Rounds() {
		p := payment.New(db)
		if err := p.SetKey(key); err != nil {
			return err
		}
		if err := p.Get(key); err != nil && !errors.Is(err, datastore.ErrNoSuchEntity) {
			return err
		}
		if p.Status == status && p.OrderId == o.Id() {
			return nil
		}
		p.OrderId, p.UserId = o.Id(), o.UserId
		p.Type, p.Account.Type = accounts.StripeType, accounts.StripeType
		p.Account.Stripe.ChargeId = piID
		p.Currency, p.Amount = o.Currency, amount
		p.Buyer.Email = o.Email
		p.Description = "Order " + o.Id()
		p.Captured, p.Live, p.Test = true, !o.Test, o.Test
		p.Status = status
		if status == payment.Refunded {
			p.AmountRefunded = amount
		}
		if won, err := p.Swap(); err != nil || won {
			return err
		}
	}
	return errors.New("payment changed under too many writers, try again")
}

func refundOrder(ctx context.Context, pays Payments, db *datastore.Datastore, o *order.Order, piID string) error {
	if pays == nil {
		return fmt.Errorf("refund of order %s not made: payment provider unavailable", o.Id())
	}
	// What goes back is what was taken, never what the order says.
	paid, cur, err := pays.Captured(ctx, piID)
	if err != nil || paid <= 0 {
		return fmt.Errorf("refund of order %s not made: nothing captured could be read: %v", o.Id(), err)
	}
	res, err := pays.Refund(ctx, processor.RefundRequest{
		TransactionID:  piID,
		Amount:         cur.Amount(paid),
		Reason:         "requested_by_customer",
		IdempotencyKey: "cdrefund-" + o.Id(),
	})
	if err != nil || res == nil || !res.Success {
		return fmt.Errorf("refund of order %s not made: %v", o.Id(), err)
	}
	_, _, err = mutateOrder(db, o.Id(), func(o *order.Order) bool {
		if stateOf(o) == stRefunded || stateOf(o) == stConfirmed {
			return false
		}
		orderMeta(o)[omState] = stRefunded
		o.Status, o.PaymentStatus = order.Cancelled, payment.Refunded
		return true
	})
	if err != nil {
		return err
	}
	return recordPayment(db, o, piID, payment.Refunded, paid)
}

// once runs an idempotent order effect at most once at a time until it succeeds:
// a worker claims the effect by swap, so a concurrent worker leaves it to the
// claimant; a failure gives the claim back for the next attempt; a claimant that
// died holds it only for fxLease. Every effect run through once is safe to replay
// (stock moves by hold id, payment row is keyed by order id, the cart is set to
// one order, and the Flow event carries the order id). Non-idempotent outbound
// customer mail uses its own fenced dispatch state machine in outbound.go.
func once(db *datastore.Datastore, orderID, key string, effect func(o *order.Order) error) error {
	now := time.Now().Unix()
	claimed := false
	o, _, err := mutateOrder(db, orderID, func(o *order.Order) bool {
		done, at := fxState(o, key)
		claimed = false
		if done || (at != 0 && now-at < int64(fxLease/time.Second)) {
			return false
		}
		setFx(o, key, now)
		claimed = true
		return true
	})
	if err != nil || !claimed {
		return err
	}
	if err := effect(o); err != nil {
		_, _, _ = mutateOrder(db, orderID, func(o *order.Order) bool {
			if done, at := fxState(o, key); done || at != now {
				return false
			}
			setFx(o, key, nil)
			return true
		})
		return err
	}
	_, _, err = mutateOrder(db, orderID, func(o *order.Order) bool {
		if done, _ := fxState(o, key); done {
			return false
		}
		setFx(o, key, true)
		return true
	})
	return err
}
