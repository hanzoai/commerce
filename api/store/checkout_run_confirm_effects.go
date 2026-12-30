package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/cart"
	"hanzo.ai/commerce/models/idempotencykey"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/models/stockledger"
	"hanzo.ai/commerce/models/types/fulfillment"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/util/json/http"
)

func runConfirmEffects(ctx context.Context, org *organization.Organization, db *datastore.Datastore, orderID string) error {
	if err := once(db, orderID, "payment", func(o *order.Order) error {
		pi, _ := orderMeta(o)[omPI].(string)
		return recordPayment(db, o, pi, payment.Paid, o.Total)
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
	if soldOnShopify(ctx, org) {
		return 0, nil
	}
	pays, _ := PaymentsFor(ctx, org)
	db := datastore.NewNamespaced(org.Namespaced(ctx))
	var orders []*order.Order
	// A pending order is held (on-hold); it names its expiry in its metadata.
	if _, err := order.Query(db).Filter("Status=", string(order.OnHold)).Order("-CreatedAt").Limit(200).GetAll(&orders); err != nil {
		return 0, err
	}
	n := 0
	var first error
	for _, o := range orders {
		exp, _ := o.Metadata[omExpires].(float64)
		if stateOf(o) != stPending || exp == 0 || int64(exp) > now.Unix() {
			continue
		}
		// One order that cannot be closed does not keep the others open.
		switch err := releaseOrder(ctx, org, pays, db, o.Id(), "expired", true); {
		case err == nil:
			n++
		case errors.Is(err, errPaymentUnread):
			log.Warn("order %s: payment unreadable, left for the next sweep", o.Id(), ctx)
		case errors.Is(err, errPaymentMismatch):
			log.Warn("order %s: %v", o.Id(), err, ctx)
		case first == nil:
			first = fmt.Errorf("order %s: %w", o.Id(), err)
		}
	}
	return n, first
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
	if req.PaymentMethodID == "" {
		req.PaymentMethodID = activeStripeIntentID(car)
	}
	if req.PaymentMethodID == "" {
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
	// An order paid for while signed in is that shopper's to list. The cart's
	// secret still says who may complete it.
	if shopper := requestShopper(c); shopper != "" && o.UserId == "" {
		if o, _, err = mutateOrder(db, id, func(o *order.Order) bool {
			o.UserId = shopper
			return true
		}); err != nil {
			return http.Fail(c, 500, "Failed to update order", err)
		}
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
		o, err = confirmOrder(ctx, org, pays, db, id, res.TransactionID, now)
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
	if soldOnShopify(c.Context(), org) {
		return http.Render(c, 200, map[string]any{"ignored": "sold_on_shopify"})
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
		pi, _ := evt.Data["id"].(string)
		_, err = confirmOrder(ctx, org, pays, db, orderID, pi, time.Now())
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
