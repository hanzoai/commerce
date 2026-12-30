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
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/mail"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/cart"
	"hanzo.ai/commerce/models/idempotencykey"
	"hanzo.ai/commerce/models/lineitem"
	"hanzo.ai/commerce/models/mixin"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/models/shippingoption"
	"hanzo.ai/commerce/models/stockledger"
	"hanzo.ai/commerce/models/types/accounts"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/models/types/fulfillment"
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

	cartMetaAttempt = "_attempt"
)

// Payments is the payment provider a checkout charges through.
type Payments interface {
	Charge(ctx context.Context, req processor.PaymentRequest) (*processor.PaymentResult, error)
	CancelIntent(ctx context.Context, id string) error
	Authorization(ctx context.Context, id string) (processor.AuthState, error)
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
)

// confirmOrder makes the order a paid order, once. The order must name the amount
// the provider reports. It may run any number of times for one order, from the
// synchronous charge, a webhook, or a retry of either: the state moves by one swap
// and every effect after it is recorded once done.
func confirmOrder(ctx context.Context, org *organization.Organization, pays Payments, db *datastore.Datastore, orderID, piID string, paidCents int64, cur string, now time.Time) (*order.Order, error) {
	o, ok := loadOrder(db, orderID)
	if !ok {
		return nil, fmt.Errorf("order %s not found", orderID)
	}
	if int64(o.Total) != paidCents || !strings.EqualFold(string(o.Currency), cur) {
		return nil, fmt.Errorf("payment of %d %s does not match order total %d %s", paidCents, cur, o.Total, o.Currency)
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
		var err error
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

// recordPayment writes what the merchant's payments screen reads for the order: a
// payment under the order's key, paid or refunded. It is idempotent: the row has one
// id per order and the write is by swap.
func recordPayment(db *datastore.Datastore, o *order.Order, piID string, status payment.Status) error {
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
		p.Currency, p.Amount = o.Currency, o.Total
		p.Buyer.Email = o.Email
		p.Description = "Order " + o.Id()
		p.Captured, p.Live, p.Test = true, !o.Test, o.Test
		p.Status = status
		if status == payment.Refunded {
			p.AmountRefunded = o.Total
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
	res, err := pays.Refund(ctx, processor.RefundRequest{
		TransactionID:  piID,
		Amount:         o.Currency.Amount(o.Total),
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
	return recordPayment(db, o, piID, payment.Refunded)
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

func runConfirmEffects(ctx context.Context, org *organization.Organization, db *datastore.Datastore, orderID string) error {
	if err := once(db, orderID, "payment", func(o *order.Order) error {
		pi, _ := orderMeta(o)[omPI].(string)
		return recordPayment(db, o, pi, payment.Paid)
	}); err != nil {
		return err
	}
	if err := once(db, orderID, "stock", func(o *order.Order) error {
		if o.Test {
			return nil
		}
		for _, li := range o.Items {
			if err := sellLine(db, li, holdID(o.Id(), li)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if err := once(db, orderID, "cart", func(o *order.Order) error {
		car := cart.New(db)
		if err := car.Get(db.NewKey(car.Kind(), o.CartId, 0, nil)); err != nil {
			return nil
		}
		if car.Status == cart.Ordered && car.OrderId == o.Id() {
			return nil
		}
		car.Status, car.OrderId = cart.Ordered, o.Id()
		return car.Update()
	}); err != nil {
		return err
	}
	if err := once(db, orderID, "flow", func(o *order.Order) error {
		// Suppliers are fulfilled from this event: a test order is not sent.
		if o.Test {
			return nil
		}
		return EmitOrderEvent(ctx, org.Name, "order.paid", orderEvent(o))
	}); err != nil {
		return err
	}
	// A confirmation that cannot be sent now is tried again by the next delivery
	// or retry; it never undoes or blocks a paid order.
	o, _ := loadOrder(db, orderID)
	if err := queueMessage(db, org.Name, orderID, "confirmation", queued{o.Email, "Your Carbon District order", confirmationBody(org, o)}); err != nil {
		return err
	}
	if _, err := dispatchMessages(ctx, org, db, orderID); err != nil {
		log.Warn("order %s: confirmation not dispatched: %v", orderID, err, ctx)
	}
	return nil
}

// orderEvent is what Hanzo Flow receives to start supplier fulfilment. event_id is
// the order id: a subscriber that sees it twice has seen one order.
func orderEvent(o *order.Order) map[string]any {
	items := make([]map[string]any, 0, len(o.Items))
	for _, li := range o.Items {
		items = append(items, map[string]any{"sku": li.VariantSKU, "product_sku": li.ProductSKU, "variant_id": li.VariantId, "product_id": li.ProductId, "quantity": li.Quantity, "unit_cents": int64(li.Price)})
	}
	return map[string]any{
		"event_id": o.Id(), "order_id": o.Id(), "cart_id": o.CartId, "currency": string(o.Currency),
		"total_cents": int64(o.Total), "email": o.Email, "items": items, "test": o.Test,
		"shipping_address": o.ShippingAddress, "shipping_method": o.ShippingMethod,
	}
}

func confirmationBody(org *organization.Organization, o *order.Order) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Thank you for your order with %s.\n\nOrder %s\n", org.FullName, o.Id())
	for _, li := range o.Items {
		fmt.Fprintf(&b, "  %d x %s\n", li.Quantity, li.DisplayName())
	}
	fmt.Fprintf(&b, "Total: %s\n\nWe will email your tracking details when your order ships.\n", fmt.Sprintf("%s %d.%02d", strings.ToUpper(string(o.Currency)), o.Total/100, o.Total%100))
	return b.String()
}

// releaseOrder ends a pending order that will not be paid: its stock goes back
// and the cart may start a new attempt. A confirmed order is not touched.
// Running again on a released order finishes whatever an earlier run did not.
func releaseOrder(ctx context.Context, org *organization.Organization, pays Payments, db *datastore.Datastore, orderID, reason string, cancelIntent bool) error {
	// Money may have moved without an answer reaching us, so the provider is read
	// before the order is given up. A payment in the wrong mode is never accepted.
	if reason != "payment_mode_mismatch" {
		if paid, err := settle(ctx, org, pays, db, orderID, reason); err != nil || paid {
			return err
		}
	}
	o, _, err := mutateOrder(db, orderID, func(o *order.Order) bool {
		if stateOf(o) != stPending {
			return false
		}
		orderMeta(o)[omState], orderMeta(o)[omReason] = stReleased, reason
		o.Status, o.PaymentStatus = order.Cancelled, payment.Cancelled
		return true
	})
	if err != nil || stateOf(o) != stReleased {
		return err
	}
	// Stock and intent are given back once, by whichever worker claims it, and again
	// by the next if that worker died first.
	return once(db, orderID, "release", func(o *order.Order) error {
		for _, li := range o.Items {
			if err := returnLine(db, li, holdID(o.Id(), li)); err != nil {
				return err
			}
		}
		if pi, _ := orderMeta(o)[omPI].(string); cancelIntent && pi != "" && pays != nil {
			if err := pays.CancelIntent(ctx, pi); err != nil {
				log.Warn("order %s: payment intent %s not cancelled: %v", orderID, pi, err, ctx)
			}
		}
		return nil
	})
}

// ReleaseExpiredOrders releases every pending order of the org whose hold has run
// out, cancelling its payment intent so it can never succeed afterwards. It is the
// sweep for orders abandoned mid-checkout; held stock returns on its own at the
// next hold, this closes the order and the intent.
func ReleaseExpiredOrders(ctx context.Context, org *organization.Organization, now time.Time) (int, error) {
	pays, _ := PaymentsFor(ctx, org)
	db := datastore.NewNamespaced(org.Namespaced(ctx))
	var orders []*order.Order
	// A pending order is held (on-hold); it names its expiry in its metadata.
	if _, err := order.Query(db).Filter("Status=", string(order.OnHold)).Order("-CreatedAt").Limit(200).GetAll(&orders); err != nil {
		return 0, err
	}
	n := 0
	for _, o := range orders {
		exp, _ := o.Metadata[omExpires].(float64)
		if stateOf(o) != stPending || exp == 0 || int64(exp) > now.Unix() {
			continue
		}
		if err := releaseOrder(ctx, org, pays, db, o.Id(), "expired", true); err != nil {
			if errors.Is(err, errPaymentUnread) {
				log.Warn("order %s: payment unreadable, left for the next sweep", o.Id(), ctx)
				continue
			}
			return n, err
		}
		n++
	}
	return n, nil
}

// ---- complete ---------------------------------------------------------------

type completeReq struct {
	PaymentMethodID string `json:"payment_method_id"`
	PaymentIntentID string `json:"payment_intent_id,omitempty"`
	// ExpectedTotalCents is the total the shopper was shown; when set and not the
	// server's price, the order is refused with 409 price_changed.
	ExpectedTotalCents *int64 `json:"expected_total_cents,omitempty"`
}

func checkHeaderIdempotencyKey(db *datastore.Datastore, key, cartID string) *checkoutError {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil
	}
	rec, replay, err := idempotencykey.Begin(db, "storefront-cart-idem", key)
	if err != nil {
		return &checkoutError{500, "idempotency_error", "failed to check idempotency key"}
	}
	if rec.Facts != "" && rec.Facts != cartID {
		return &checkoutError{409, "idempotency_key_reused", "Idempotency-Key was already used for a different cart"}
	}
	if !replay {
		rec.Facts = cartID
		_ = idempotencykey.Complete(rec, cartID)
	}
	return nil
}

func orderEnvelope(o *order.Order) map[string]any {
	return map[string]any{"type": "order", "order": map[string]any{
		"id": o.Id(), "cart_id": o.CartId, "status": string(o.Status), "payment_status": string(o.PaymentStatus),
		"currency_code": strings.ToLower(string(o.Currency)), "email": o.Email, "total": int64(o.Total),
		"items": o.Items, "shipping_address": o.ShippingAddress,
	}}
}

// completeStoreCart handles POST /store/carts/:cartid/complete.
//
// Complete the owner's storefront cart into a paid order through the org's
// configured payment provider. Re-quotes catalog prices and shipping, checks
// expected_total_cents when supplied (409 price_changed on mismatch), holds
// stock (409 out_of_stock on shortage), and charges the payment method or active
// session idempotently. Answers 403 unless the org has enabled native checkout
// (test or live), 404 when the cart is missing or unowned, 402 on card decline,
// and 502 if the provider outcome is unknown.
func completeStoreCart(c *zip.Ctx) error {
	setCartNoStoreHeaders(c)
	org := middleware.GetOrganization(c)
	if org == nil {
		return http.Fail(c, 401, "No organization in context", nil)
	}
	cartID := strings.TrimSpace(c.Param("cartid"))
	car, db, ok := findOwnedCart(c, org, cartID)
	if !ok {
		return http.Fail(c, 404, fmt.Sprintf("Cart %q not found", cartID), nil)
	}
	if !payable(c.Context(), org) {
		return failWith(c, &checkoutError{403, "native_checkout_disabled", "checkout for this store is not handled here"})
	}
	ctx := c.Context()
	if ierr := checkHeaderIdempotencyKey(db, c.Header("Idempotency-Key"), car.Id()); ierr != nil {
		return failWith(c, ierr)
	}

	if car.Status == cart.Ordered && car.OrderId != "" {
		if o, ok := loadOrder(db, car.OrderId); ok {
			return http.Render(c, 200, orderEnvelope(o))
		}
	}
	var req completeReq
	if err := decodeOptionalJSON(c.Body(), &req); err != nil {
		return http.Fail(c, 400, "Failed to decode request body", err)
	}
	req.PaymentMethodID = strings.TrimSpace(req.PaymentMethodID)
	if req.PaymentMethodID == "" {
		req.PaymentMethodID = strings.TrimSpace(req.PaymentIntentID)
	}
	manualSandbox := false
	manualSessID := ""
	if req.PaymentMethodID == "" {
		if piID := activeStripeIntentID(car); piID != "" {
			req.PaymentMethodID = piID
		} else if org.NativeCheckout == "test" {
			if sid := activeManualPaymentSessionID(car); sid != "" {
				manualSandbox = true
				manualSessID = sid
			}
		}
	}
	if req.PaymentMethodID == "" && !manualSandbox {
		return failWith(c, &checkoutError{400, "payment_method_required", "payment_method_id is required"})
	}
	pays, err := PaymentsFor(ctx, org)
	if err != nil {
		return failWith(c, &checkoutError{503, "payments_unavailable", err.Error()})
	}
	now := time.Now()
	if pays != nil {
		if _, err := ReleaseExpiredOrders(ctx, org, now); err != nil {
			log.Warn("expired checkouts not released: %v", err, ctx)
		}
	}

	if intent := activeStripeIntentID(car); intent != "" && intent == req.PaymentMethodID {
		o, cerr := finishHeld(ctx, org, pays, db, car, intent, req.ExpectedTotalCents, now)
		var action *processor.ActionRequired
		switch {
		case errors.As(cerr, &action):
			return http.Render(c, 200, map[string]any{"type": "cart", "cart": projectStoreCart(ctx, org, db, car), "error": map[string]any{
				"type": "requires_action", "name": "PaymentActionRequired", "message": "the card needs authentication",
				"payment_intent_id": action.ID, "client_secret": action.ClientSecret,
			}})
		case cerr != nil:
			var ce *checkoutError
			if errors.As(cerr, &ce) {
				return failWith(c, ce)
			}
			return http.Fail(c, 500, "Failed to finish order", cerr)
		}
		return http.Render(c, 200, orderEnvelope(o))
	}

	if o, ok := paidOrder(db, car); ok {
		settleCart(ctx, db, car)
		return http.Render(c, 200, orderEnvelope(o))
	}

	q, qerr := quoteCart(db, car)
	if qerr != nil {
		return failWith(c, qerr)
	}
	if req.ExpectedTotalCents != nil && *req.ExpectedTotalCents != int64(q.total) {
		car.Items, car.Shipping = q.lines, q.shipping
		recalculateCartTotals(car)
		_ = car.Update()
		return failWith(c, &checkoutError{409, "price_changed", "the total changed; review the cart"})
	}

	id := orderIDOf(car)
	o, err := ensureOrder(db, car, q, id, org.NativeCheckout != "live", now)
	if err != nil {
		return http.Fail(c, 500, "Failed to create order", err)
	}
	switch stateOf(o) {
	case stConfirmed:
		if err := runConfirmEffects(ctx, org, db, id); err != nil {
			return http.Fail(c, 500, "Failed to finish order", err)
		}
		return http.Render(c, 200, orderEnvelope(o))
	case stReleased, stRefunded:
		return nextAttempt(c, car)
	}
	if o.Total != q.total {
		if err := releaseOrder(ctx, org, pays, db, id, "repriced", true); err != nil {
			return http.Fail(c, 500, "Failed to release order", err)
		}
		return nextAttempt(c, car)
	}

	if err := holdOrder(db, o, now); err != nil {
		if errors.Is(err, stockledgerInsufficient) {
			_ = releaseOrder(ctx, org, pays, db, id, "out_of_stock", false)
			_ = bumpAttempt(car)
			return failWith(c, &checkoutError{409, "out_of_stock", "an item sold out while you were checking out"})
		}
		return http.Fail(c, 503, "Stock is busy, try again", err)
	}

	if manualSandbox {
		o, err = confirmOrder(ctx, org, pays, db, id, manualSessID, int64(q.total), string(q.cur), now)
		if err != nil {
			return http.Fail(c, 500, "Failed to confirm sandbox order", err)
		}
		if refreshed, _, ok := findOwnedCart(c, org, cartID); ok {
			markPaymentCollectionCompleted(refreshed, now)
			_ = refreshed.Update()
		}
		return http.Render(c, 200, orderEnvelope(o))
	}

	wantLive := org.NativeCheckout == "live"
	if _, _, err := mutateOrder(db, id, func(o *order.Order) bool {
		orderMeta(o)[omCharging] = true
		return true
	}); err != nil {
		return http.Fail(c, 500, "Failed to update order", err)
	}
	res, err := pays.Charge(ctx, processor.PaymentRequest{
		Amount: q.total, Currency: q.cur, Description: "Order " + id, OrderID: id,
		Token: req.PaymentMethodID, IdempotencyKey: "cd-" + id,
		Metadata: map[string]any{"cart_id": car.Id(), "org": org.Name},
	})
	var action *processor.ActionRequired
	switch {
	case err == nil && res != nil && res.Success:
		if live, hasLive := res.Metadata["livemode"].(bool); hasLive && live != wantLive {
			_ = releaseOrder(ctx, org, pays, db, id, "payment_mode_mismatch", false)
			_ = bumpAttempt(car)
			return failWith(c, &checkoutError{402, "payment_mode_mismatch", "payment mode does not match store environment"})
		}
		o, err = confirmOrder(ctx, org, pays, db, id, res.TransactionID, int64(q.total), string(q.cur), now)
		if err != nil {
			return http.Fail(c, 500, "Payment taken but the order is not finished; it will be completed", err)
		}
		if refreshed, _, ok := findOwnedCart(c, org, cartID); ok {
			markPaymentCollectionCompleted(refreshed, now)
			_ = refreshed.Update()
		}
		return http.Render(c, 200, orderEnvelope(o))
	case errors.As(err, &action):
		_, _, _ = mutateOrder(db, id, func(o *order.Order) bool {
			if orderMeta(o)[omPI] == action.ID {
				return false
			}
			orderMeta(o)[omPI] = action.ID
			return true
		})
		return http.Render(c, 200, map[string]any{"type": "cart", "cart": projectStoreCart(ctx, org, db, car), "error": map[string]any{
			"type": "requires_action", "name": "PaymentActionRequired", "message": "the card needs authentication",
			"payment_intent_id": action.ID, "client_secret": action.ClientSecret,
		}})
	case err != nil && isDeclined(err):
		if rerr := releaseOrder(ctx, org, pays, db, id, "declined", false); rerr != nil {
			return http.Fail(c, 500, "Failed to release order", rerr)
		}
		_ = bumpAttempt(car)
		return failWith(c, &checkoutError{402, "payment_declined", "the payment was declined"})
	default:
		// The provider did not answer: the money may have moved. The order and its
		// hold stay; the same request, or the provider's webhook, finishes it.
		return failWith(c, &checkoutError{502, "payment_unknown", "the payment outcome is not known yet; try again"})
	}
}

var stockledgerInsufficient = stockledger.ErrInsufficient

func bumpAttempt(car *cart.Cart) error {
	ensureCartMeta(car)
	car.Metadata[cartMetaAttempt] = cartAttempt(car) + 1
	return car.Update()
}

func nextAttempt(c *zip.Ctx, car *cart.Cart) error {
	if err := bumpAttempt(car); err != nil {
		return http.Fail(c, 500, "Failed to update cart", err)
	}
	return failWith(c, &checkoutError{409, "checkout_failed", "the last attempt did not complete; try again"})
}

var errAmountMismatch = errors.New("payment does not match the order")

// stripeWebhook handles POST /store/webhooks/stripe.
//
// Receive a Stripe payment webhook for a storefront's native checkout and
// reconcile the order. Resolves the owning org from the storefront host (404 if
// unknown), authenticates the raw body with the org's Stripe-Signature webhook
// secret (400 on invalid signature, 503 if payments are unconfigured), and
// applies payment.completed, payment.failed, or payment.canceled events
// idempotently per event id. Returns 200 for ignored or duplicate events and 500
// if an effect fails so Stripe retries.
func stripeWebhook(c *zip.Ctx) error {
	org, ok := middleware.ResolveStorefrontOrg(c)
	if !ok {
		return http.Fail(c, 404, "Unknown storefront", nil)
	}
	if org.NativeCheckout != "test" && org.NativeCheckout != "live" {
		return http.Render(c, 200, map[string]any{"ignored": "native_checkout_disabled"})
	}
	ctx := c.Context()
	pays, err := PaymentsFor(ctx, org)
	if err != nil {
		return http.Fail(c, 503, "Payments are not configured", err)
	}
	evt, err := pays.ValidateWebhook(ctx, c.Body(), c.Header("Stripe-Signature"))
	if err != nil {
		return http.Fail(c, 400, "Invalid webhook signature", err)
	}
	if live, hasLive := evt.Data["stripe_livemode"].(bool); hasLive && live != (org.NativeCheckout == "live") {
		return http.Fail(c, 400, "Stripe webhook mode does not match store environment", nil)
	}
	md, _ := evt.Data["metadata"].(map[string]any)
	orderID, _ := md["order_id"].(string)
	db := datastore.NewNamespaced(org.Namespaced(ctx))
	if evt.Type == "payment.authorized" {
		return authorizedWebhook(c, org, pays, db, md, evt)
	}
	if orderID == "" {
		if cid, _ := md["cart_id"].(string); cid != "" {
			if car, _, ok := findOrgCart(ctx, org, cid); ok {
				orderID = orderIDOf(car)
			}
		}
	}
	o, found := loadOrder(db, orderID)
	if orderID == "" || !found {
		return http.Render(c, 200, map[string]any{"ignored": "not an order of this store"})
	}
	if seenEvent(o, evt.ID) {
		return http.Render(c, 200, map[string]any{"duplicate": true})
	}

	switch evt.Type {
	case "payment.completed":
		if st, ok := evt.Data["status"].(string); ok && st != "" && st != "succeeded" {
			return http.Render(c, 200, map[string]any{"ignored": st})
		}
		amount, _ := evt.Data["amount"].(float64)
		cur, _ := evt.Data["currency"].(string)
		pi, _ := evt.Data["id"].(string)
		_, err = confirmOrder(ctx, org, pays, db, orderID, pi, int64(amount), cur, time.Now())
	case "payment.failed", "payment.canceled":
		// The cancellation of a payment we replaced says nothing about the one in use.
		if pi, _ := evt.Data["id"].(string); pi != "" && evt.Type == "payment.canceled" {
			if used, _ := orderMeta(o)[omPI].(string); used != "" && used != pi {
				return http.Render(c, 200, map[string]any{"ignored": "a replaced payment"})
			}
		}
		err = releaseOrder(ctx, org, pays, db, orderID, evt.Type, false)
	default:
		return http.Render(c, 200, map[string]any{"ignored": evt.Type})
	}
	switch {
	case err == nil:
	case errors.Is(err, errLateOutOfStock), errors.Is(err, errOrderRefunded):
		// Paid after the stock went, and refunded: nothing more for the provider to retry.
	default:
		return http.Fail(c, 500, "Event not applied; the provider will retry", err)
	}
	if _, _, err := mutateOrder(db, orderID, func(o *order.Order) bool {
		if seenEvent(o, evt.ID) {
			return false
		}
		ev, _ := orderMeta(o)[omEvents].([]any)
		ev = append(ev, evt.ID)
		if len(ev) > 100 {
			ev = ev[len(ev)-100:]
		}
		orderMeta(o)[omEvents] = ev
		return true
	}); err != nil {
		return http.Fail(c, 500, "Event not recorded; the provider will retry", err)
	}
	return http.Render(c, 200, map[string]any{"received": true})
}

// authorizedWebhook finishes the cart whose card was just authorized. A payment
// that is no longer the cart's is cancelled.
func authorizedWebhook(c *zip.Ctx, org *organization.Organization, pays Payments, db *datastore.Datastore, md map[string]any, evt *processor.WebhookEvent) error {
	ctx := c.Context()
	cartID, _ := md["cart_id"].(string)
	intent, _ := evt.Data["id"].(string)
	car, _, ok := findOrgCart(ctx, org, cartID)
	if ok {
		settleCart(ctx, db, car)
	}
	if ok && intent != "" && car.Status == cart.Ordered {
		// Paid already: a second authorization must not stay on the card.
		if o, found := loadOrder(db, car.OrderId); found && orderMeta(o)[omPI] != intent {
			if err := pays.CancelIntent(ctx, intent); err != nil {
				log.Warn("stray payment intent %s not cancelled: %v", intent, err, ctx)
			}
		}
	}
	if cartID == "" || intent == "" || !ok || car.Status == cart.Ordered {
		return http.Render(c, 200, map[string]any{"ignored": "no open cart for this payment"})
	}
	if activeStripeIntentID(car) != intent {
		if err := pays.CancelIntent(ctx, intent); err != nil {
			log.Warn("stale payment intent %s not cancelled: %v", intent, err, ctx)
		}
		return http.Render(c, 200, map[string]any{"ignored": "not this cart's payment"})
	}
	_, err := finishHeld(ctx, org, pays, db, car, intent, nil, time.Now())
	var ce *checkoutError
	if err != nil && (!errors.As(err, &ce) || ce.status >= 500) {
		return http.Fail(c, 500, "Event not applied; the provider will retry", err)
	}
	return http.Render(c, 200, map[string]any{"received": true})
}

func seenEvent(o *order.Order, id string) bool {
	ev, _ := orderMeta(o)[omEvents].([]any)
	for _, e := range ev {
		if s, _ := e.(string); s == id {
			return true
		}
	}
	return false
}

type trackingReq struct {
	Carrier        string `json:"carrier"`
	TrackingNumber string `json:"tracking_number"`
	URL            string `json:"url"`
}

// recordTracking handles POST /store/orders/:orderid/tracking.
//
// Record shipment tracking details on a confirmed storefront order and email the
// customer once. Requires an admin or store-write token inside the caller org's
// namespace, a non-empty tracking_number (400 if missing), and a confirmed order
// (404 otherwise). Persists carrier, tracking_number, and url on the order and
// dispatches the shipment email idempotently per tracking number, returning 502
// if mail delivery fails so the caller can retry.
func recordTracking(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	if org == nil {
		return http.Fail(c, 401, "No organization in context", nil)
	}
	var req trackingReq
	if err := decodeOptionalJSON(c.Body(), &req); err != nil || strings.TrimSpace(req.TrackingNumber) == "" {
		return http.Fail(c, 400, "tracking_number is required", err)
	}
	db := datastore.NewNamespaced(org.Namespaced(c.Context()))
	id := c.Param("orderid")
	o, ok := loadOrder(db, id)
	if !ok || stateOf(o) != stConfirmed {
		return http.Fail(c, 404, "Order not found", nil)
	}
	if o.Test {
		return http.Fail(c, 409, "A test order is not shipped", nil)
	}
	num := strings.TrimSpace(req.TrackingNumber)
	if _, _, err := mutateOrder(db, id, func(o *order.Order) bool {
		orderMeta(o)[omTrack] = map[string]any{"carrier": req.Carrier, "number": num, "url": req.URL}
		o.Fulfillment.Status, o.Fulfillment.Carrier = fulfillment.Tracked, req.Carrier
		if n := len(o.Fulfillment.Trackings); n == 0 || o.Fulfillment.Trackings[n-1].Number != num {
			o.Fulfillment.Trackings = append(o.Fulfillment.Trackings, fulfillment.Tracking{Number: num, Url: req.URL, Carrier: req.Carrier, CreatedAt: time.Now()})
		}
		return true
	}); err != nil {
		return http.Fail(c, 500, "Failed to record tracking", err)
	}
	body := fmt.Sprintf("Your order %s has shipped.\nCarrier: %s\nTracking number: %s\n%s\n", id, req.Carrier, num, req.URL)
	if err := queueMessage(db, org.Name, id, "tracking:"+num, queued{o.Email, "Your Carbon District order has shipped", body}); err != nil {
		return http.Fail(c, 500, "Failed to record tracking", err)
	}
	withheld, err := dispatchMessages(c.Context(), org, db, id)
	if err != nil {
		return http.Fail(c, 502, "Tracking recorded; the email will be sent on retry", err)
	}
	return http.Render(c, 200, map[string]any{"order_id": id, "tracking_number": num, "email_awaiting_approval": withheld > 0})
}
