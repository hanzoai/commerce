// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

// Package retail is the order core for physical goods: a cart of variants and
// quantities becomes a priced quote, a placed and paid order, shipments of part of
// it and refunds bounded by what was captured.
//
// It is request-free. No function takes an HTTP context; each takes a
// context.Context, the *organization.Organization it acts for and its input, so a
// handler, a protocol adapter (UCP, ACP) or a job calls it the same way, and a host
// that does not mount commerce's HTTP routes can still import it. The host supplies
// the one thing the core does not own, a payment processor, through
// payment/processor.PaymentProcessor.
//
// # API
//
//	svc := &retail.Service{Processor: p}          // Now is optional
//
//	svc.Quote(ctx, org, retail.QuoteIn)   (*retail.Quote, error)
//	svc.PlaceOrder(ctx, org, retail.PlaceIn) (*retail.Order, error)
//	svc.Get(ctx, org, orderID)            (*retail.Order, error)
//	svc.Fulfil(ctx, org, retail.FulfilIn) (*retail.Order, error)
//	svc.Refund(ctx, org, retail.RefundIn) (*retail.Order, error)
//
// Every refusal is one of the sentinel errors in errors.go (errors.Is), wrapped
// with the detail that names what was refused.
//
// # What is read, and from where
//
// Everything is an existing model, read from the organization's own store
// (datastore.NewNamespaced), so one organization can neither see nor change
// another's records:
//
//   - market and currency: models/region. The shipping country picks the one
//     region that lists it; the region's CurrencyCode is the currency and
//     TaxInclusiveEnabled says whether prices include tax. A country no region
//     lists, or that two list, is ErrNoMarket. A region with no currency, or one
//     commerce's currency table does not know, is ErrNoCurrency. A currency is never
//     defaulted: not to USD, not to any other.
//   - price: models/price. A variant's price in the market's currency is the Price
//     rows whose PriceSetId is the variant's id; a row of an active
//     models/pricelist beats a base row, then the highest minimum quantity, then
//     the lowest amount. A variant with no price in the currency falls back to its
//     own price only when that is stated in the same currency. A price is never
//     converted. The buyer never states one.
//   - stock: models/variantinventorylink, models/inventory, models/inventorylevel,
//     models/reservation (see Stock).
//   - tax: models/taxregion and models/taxrate through taxrate.EffectiveRate, the
//     rule api/tax's calculate endpoint uses too. A region with AutomaticTaxes
//     whose destination has no tax region is ErrNoTaxRegion; it is never silently
//     untaxed. Each line carries its own tax, shipping is taxed at the same rate.
//   - shipping: models/shippingoption (flat rate), covered by its service zone's
//     models/geozone entries, priced by Price rows whose PriceSetId is the option's
//     id. Calculated rates and options with rules are refused, not guessed.
//   - promotions: models/promotion, applicationmethod and promotionrule, by code
//     (see promo.go for exactly what is evaluated; the rest is ErrPromotion). A
//     percentage is in basis points, 1500 being 15.00%, as api/promotion reads it.
//   - the order: models/order (with models/lineitem), the retail facts under one
//     metadata key; shipments in models/fulfillmentmodel; refunds in models/refund.
//
// # Money
//
// All amounts are integer minor units. A quote's totals are
//
//	subtotal - discount + shipping (+ tax when the market adds it) = total
//
// with each line's tax kept on the line. In a tax-inclusive market tax is the part
// of the total that is tax and is not added again. Tax and percentages are computed
// exactly (rationals and currency.Cents.BasisPoints), never in floating point, and
// rounded half away from zero to a minor unit.
//
// # Placing an order
//
// PlaceOrder prices the cart again on the server, creates the order, holds the
// stock, authorizes the payment and captures it through the processor. It is keyed:
// PlaceIn.IdempotencyKey, with the idempotency guard of models/idempotencykey,
// makes any repeat of the same request answer the same order and take nothing
// twice, and the same key with another request is ErrKeyReused. The processor is
// given its own deterministic idempotency key per order, so a repeat after a crash
// is the processor's to de-duplicate as well. The order is itself found by the key
// (it carries the key's hold id as its CartId), so a crash between writing it and
// noting its id leaves no second order. A request holds a lease on its key
// (idempotencykey.Hold) while it works, so a concurrent repeat is ErrInProgress and
// a repeat after the first returned resumes at once. The key binds the whole
// request, the payment token included: a buyer whose card is tokenised again must
// retry under a new key, or the old one answers ErrKeyReused.
// PlaceIn.ExpectedTotalCents is a pointer so that a total of zero can be bound.
//
// # Stock
//
// Stock is held, shipped and released only by swaps of the inventory level
// (mixin.Model.Swap); datastore.RunInTransaction is not used. Each hold is also
// recorded on the level as holds[key] = units, in the same swap, and every
// operation states an end result (hold n, leave n held) rather than a step, so a
// repeat, a resume after a crash or two replicas at once change nothing the second
// time and a level cannot go below zero. See stock.go.
//
// # Payment
//
// The core builds no processor. It calls Authorize, Capture and Refund of the
// processor it is given, and reads its errors the way the rest of the repository
// does: a *processor.ActionRequired is an SCA/3-D Secure challenge, anything that
// reports Answered() (*processor.Answer) or wraps processor.ErrPaymentDeclined is
// the processor saying no, and every other error is a call whose outcome is not
// known. A decline, a challenge and a refused capture end the order cancelled with
// its stock released; an authorization the order holds is voided first, through the
// optional CancelAuthorization the Square provider implements. A
// processor that cannot be reached leaves the order open (ErrPaymentUnknown) and
// the same request resumes it.
//
// A capture carries no idempotency key, so it is made safe here: the order is
// recorded as capturing before the processor is asked, and on resume and after any
// answer that is not a clean success the processor is asked, through the optional
// processor.CaptureReader (Square and Stripe implement it from their own
// statuses), whether the authorization was captured. Money already taken is
// recorded, never captured twice. A processor with no CaptureReader, or a read that
// fails, leaves the outcome unknown: never paid and never refused. An order is
// cancelled only on a refusal the processor answered, for an authorization seen not
// to be captured; a capture still processing is not a refusal. The handle the core
// stores for an authorization is what Authorize returned in ProcessorRef, else
// TransactionID (a processor whose TransactionID is an order, whose status reads COMPLETED
// at authorization).
//
// An Authorize answer that is not a success and not a refusal but names the
// authorization (Stripe's "processing") is an unknown outcome, and the handle is kept
// on the order. The processor replays that answer to the same idempotency key, so a
// resume does not authorize again: it reads where the authorization stands through
// processor.AuthorizationReader (Square and Stripe implement it): held goes on to
// capture, over is a refusal, and undecided, or a processor that cannot be asked,
// stays unknown.
//
// A refund the processor answered with a refusal is failed and frees its amount; one
// whose outcome is not known, or that got no answer at all, stays pending and keeps
// holding its amount until the same key settles it.
//
// # Processors are offered by capability
//
// PlaceOrder and Refund refuse, with ErrProcessorNotOffered and before anything is
// written, a processor that is not a processor.CaptureReader or does not declare
// processor.AuthorizeIdempotent (its Authorize honours the idempotency key). Of the
// repository's processors Square and Stripe do both; Adyen and Braintree send no
// key, and PayPal cannot read a capture. The PayPal gap: PayPal's documented API gives no way to read
// which capture an authorization became. A refund is made against the CAPTURE id,
// while the authorization carries no documented link to its captures (they sit in
// the order's payments), and an authorization reads CAPTURED while its capture may
// still be PENDING. After a capture whose reply was lost, the core could neither
// settle with the right reference nor tell a pending capture from a taken one, and
// would leave money taken and unrefundable. The PayPal provider therefore does not
// implement processor.CaptureReader. Its Capture and CancelAuthorization do report
// PayPal's refusals as answered, send final_capture and a deterministic
// PayPal-Request-Id, so the provider is ready the day a documented read exists.
//
// # Not done
//
//   - SCA/3-D Secure. A payment that needs the buyer to act is refused
//     (ErrPaymentActionRequired); completing one needs the processor's own
//     buyer-facing flow.
//   - Voiding on a processor that has no CancelAuthorization (Stripe has none): its
//     authorization is left to lapse. A void the processor refuses, or cannot answer,
//     for an authorization still live leaves the order as it is.
//   - A refund after a capture that was reconciled rather than answered is made
//     against the authorization's id, not the capture's, which the processor may not
//     accept (Stripe refunds by the PaymentIntent id and Square by the payment id,
//     which is what the reader's handle is for those two).
//   - Automatic promotions, usage limits and campaign budgets; rules on shipping
//     options; calculated shipping; tax rules by product and tax providers.
//   - Restocking on refund, returns and exchanges, order cancellation after
//     payment, backorders, multi-currency settlement and FX.
//   - A sweep of orders abandoned before payment (an unknown payment outcome nobody
//     retries): their stock stays held until the same key is sent again.
//   - Persisting carts (models/cart): the caller's cart is the input.
//   - A lease holder that hangs past idempotencykey.MaxHold can overlap a second
//     driver of the same order; the capture's CaptureReader read is what makes that
//     safe, and the stock and refund steps state end results.
//   - A holder that crashes leaves its lease for idempotencykey.StartedTTL: Refund
//     and Fulfil with that key answer ErrInProgress for those five minutes rather
//     than replaying.
//   - recordReservation is check-then-write, so a racing pair can overstate a
//     reservation row; the stock itself (the level's holds) is exact.
//   - A retail order carries its idempotency hold id in CartId. The legacy
//     api/checkout flow must never be pointed at a retail order.
//   - api/inventory AdjustStock now reads the body before the level, so a bad body
//     to a missing level answers 400 rather than 404, and answers 409 when its
//     retries run out.
package retail
