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
//     (see promo.go for exactly what is evaluated; the rest is ErrPromotion).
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
// of the total that is tax and is not added again.
//
// # Placing an order
//
// PlaceOrder prices the cart again on the server, creates the order, holds the
// stock, authorizes the payment and captures it through the processor. It is keyed:
// PlaceIn.IdempotencyKey, with the idempotency guard of models/idempotencykey,
// makes any repeat of the same request answer the same order and take nothing
// twice, and the same key with another request is ErrKeyReused. The processor is
// given its own deterministic idempotency key per order, so a repeat after a crash
// is the processor's to de-duplicate as well.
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
// processor it is given. A decline, an SCA/3-D Secure challenge and a refused
// capture end the order cancelled with its stock released; a processor that cannot
// be reached leaves the order open (ErrPaymentUnknown) and the same request resumes
// it. A decline that arrives as an error must wrap processor.ErrPaymentDeclined.
//
// # Not done
//
//   - SCA/3-D Secure. A payment that needs the buyer to act is refused
//     (ErrPaymentActionRequired); completing one needs the processor's own
//     buyer-facing flow.
//   - Voiding an authorization. The processor abstraction has no void; an
//     authorization whose capture is refused is left to lapse.
//   - Automatic promotions, usage limits and campaign budgets; rules on shipping
//     options; calculated shipping; tax rules by product and tax providers.
//   - Restocking on refund, returns and exchanges, order cancellation after
//     payment, backorders, multi-currency settlement and FX.
//   - A sweep of orders abandoned before payment (stage created or reserved with an
//     unknown payment outcome): their stock stays held until the same key is sent
//     again.
//   - Persisting carts (models/cart): the caller's cart is the input.
package retail
