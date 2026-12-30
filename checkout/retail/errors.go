// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package retail

import "errors"

// Every refusal is one of these sentinels, possibly wrapped with the detail that
// names the line, code or amount at fault, so a caller (a UCP or ACP adapter, an
// HTTP handler) decides its own wire status with errors.Is and shows the message.
var (
	// ErrSoldElsewhere is a store whose shoppers pay on Shopify.
	ErrSoldElsewhere = errors.New("retail: this store's checkout is on Shopify")

	// ErrInvalid is a request that is malformed: no lines, a quantity below one,
	// a missing key or address, an amount that is not positive.
	ErrInvalid = errors.New("retail: invalid request")

	// ErrNoMarket is a destination no region sells to, or one two regions claim.
	ErrNoMarket = errors.New("retail: no market sells to this destination")

	// ErrNoCurrency is a market that states no currency, or one commerce does not
	// know. A currency is never defaulted: not to USD, not to anything.
	ErrNoCurrency = errors.New("retail: the market states no usable currency")

	// ErrNoPrice is a variant with no price in the market's currency.
	ErrNoPrice = errors.New("retail: no price in the market's currency")

	// ErrVariantUnavailable is a variant that does not exist or is not for sale.
	ErrVariantUnavailable = errors.New("retail: variant is not available")

	// ErrNotStocked is a variant with no inventory item behind it. The core sells
	// physical goods and never sells what it cannot count.
	ErrNotStocked = errors.New("retail: variant has no inventory")

	// ErrOutOfStock is a line the stock on hand cannot cover.
	ErrOutOfStock = errors.New("retail: not enough stock")

	// ErrNoTaxRegion is a destination whose region taxes automatically but that
	// has no tax region. A taxable destination is never silently untaxed.
	ErrNoTaxRegion = errors.New("retail: no tax region for the destination")

	// ErrShippingUnavailable is a shipping option that does not exist, does not
	// serve the destination, or that this core cannot price.
	ErrShippingUnavailable = errors.New("retail: shipping option is not available")

	// ErrPromotion is a promotion code that is unknown, inactive, outside its
	// window, not valid in this market, or that carries a rule this core does not
	// evaluate. An offer that cannot be evaluated is refused, not applied.
	ErrPromotion = errors.New("retail: promotion cannot be applied")

	// ErrPriceChanged is an order whose server-side total differs from the total
	// the caller expected.
	ErrPriceChanged = errors.New("retail: the total changed")

	// ErrKeyReused is an idempotency key sent again with a different request.
	ErrKeyReused = errors.New("retail: idempotency key was used for a different request")

	// ErrInProgress is a request whose first attempt is still running.
	ErrInProgress = errors.New("retail: the first attempt of this request is still in progress")

	// ErrPaymentDeclined is a payment the processor refused. The order is
	// cancelled and its stock released.
	ErrPaymentDeclined = errors.New("retail: payment declined")

	// ErrPaymentActionRequired is a payment that needs the buyer to act (strong
	// customer authentication, 3-D Secure). This core has no buyer-facing step;
	// the order is cancelled and its stock released.
	ErrPaymentActionRequired = errors.New("retail: payment needs buyer action (SCA/3DS), which this core does not run")

	// ErrPaymentUnknown is a payment whose outcome is not known: the processor
	// could not be reached or answered with an error. Nothing is released; the
	// same request, sent again, resumes it and the processor's own idempotency key
	// makes the repeat safe.
	ErrPaymentUnknown = errors.New("retail: payment outcome unknown")

	// ErrCaptureRefused is an authorization the processor refused to capture.
	ErrCaptureRefused = errors.New("retail: capture refused")

	// ErrProcessorNotOffered is a payment processor the retail core does not sell
	// through. PayPal is one: see offered in place.go and the package doc.
	ErrProcessorNotOffered = errors.New("retail: this payment processor is not offered for retail orders")

	// ErrNotFound is an order this organization does not hold.
	ErrNotFound = errors.New("retail: order not found")

	// ErrNotPaid is an act (fulfil, refund) that needs a captured payment.
	ErrNotPaid = errors.New("retail: order is not paid")

	// ErrOverFulfil is a fulfilment of more units than the line has left.
	ErrOverFulfil = errors.New("retail: fulfilment exceeds the quantity ordered")

	// ErrRefundCap is a refund of more than was captured less what was already
	// refunded.
	ErrRefundCap = errors.New("retail: refund exceeds what is refundable")

	// ErrRefundDeclined is a refund the processor refused.
	ErrRefundDeclined = errors.New("retail: refund declined")

	// ErrInternal is a state the core's own invariants forbid: a document that does
	// not read, a total below zero, an order in a stage it has no step for.
	ErrInternal = errors.New("retail: internal inconsistency")

	// ErrConflict is a record that changed under every read of it.
	ErrConflict = errors.New("retail: the order changed under repeated reads")
)

// Failure codes recorded on an order that ended unpaid, so a replay of the
// request that placed it answers with the same refusal.
const (
	failOutOfStock    = "out_of_stock"
	failDeclined      = "payment_declined"
	failActionNeeded  = "payment_action_required"
	failCaptureDenied = "capture_refused"
)

// failureErr is the refusal a recorded failure code stands for.
func failureErr(code string) error {
	switch code {
	case failOutOfStock:
		return ErrOutOfStock
	case failDeclined:
		return ErrPaymentDeclined
	case failActionNeeded:
		return ErrPaymentActionRequired
	case failCaptureDenied:
		return ErrCaptureRefused
	}
	return ErrPaymentDeclined
}
