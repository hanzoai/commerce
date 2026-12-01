// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package retail

import (
	"time"

	ct "github.com/hanzoai/commerce/types"
)

// Address is a postal address: the one type the order model already uses.
type Address = ct.Address

// Line is one thing a buyer wants: a variant and how many. The buyer never
// states a price; the price is read from the catalog.
type Line struct {
	VariantID string `json:"variantId"`
	Quantity  int    `json:"quantity"`
}

// QuoteIn is a cart to price.
type QuoteIn struct {
	Lines []Line `json:"lines"`

	// ShippingAddress.Country (ISO 3166-1 alpha-2) picks the market: the one
	// region that lists the country. State is the province code tax is keyed by.
	ShippingAddress Address `json:"shippingAddress"`

	// RegionID names the market explicitly. Optional: when set the country must be
	// one of the region's, when empty the region that lists the country is used.
	RegionID string `json:"regionId,omitempty"`

	// ShippingOptionID is the shipping option the buyer chose. Required: this
	// core sells goods that ship.
	ShippingOptionID string `json:"shippingOptionId"`

	// PromoCodes are the promotion codes the buyer entered.
	PromoCodes []string `json:"promoCodes,omitempty"`
}

// Customer is who is buying.
type Customer struct {
	UserID string `json:"userId,omitempty"`
	Email  string `json:"email"`
}

// PaymentIn is what the buyer pays with.
type PaymentIn struct {
	// Token is the processor's own payment-source token (a card nonce, a payment
	// method id, a shared payment token). This core never sees a card number.
	Token string `json:"token"`

	// CustomerID is the buyer's customer at the processor, when it has one.
	CustomerID string `json:"customerId,omitempty"`
}

// PlaceIn is an order to place.
type PlaceIn struct {
	QuoteIn

	Customer Customer `json:"customer"`

	// BillingAddress defaults to the shipping address.
	BillingAddress Address `json:"billingAddress,omitempty"`

	Payment PaymentIn `json:"payment"`

	// IdempotencyKey names this order. Required. The same key with the same
	// request answers the same order, however often it is sent, and never reserves
	// stock or takes a payment twice; the same key with another request is refused.
	// "Another request" includes another Payment.Token: a buyer whose card is
	// tokenised again for a retry must retry under a new key, or the old one answers
	// ErrKeyReused.
	IdempotencyKey string `json:"idempotencyKey"`

	// ExpectedTotalCents, when set (zero included: a free order), is the total the buyer was shown. An order
	// whose server-side total differs is refused with ErrPriceChanged before any
	// stock is held or payment taken.
	ExpectedTotalCents *int64 `json:"expectedTotalCents,omitempty"`
}

// QuoteLine is one line, priced. All amounts are integer minor units of the
// quote's currency.
type QuoteLine struct {
	// LineID names the line within its order ("l1", "l2", ...).
	LineID    string `json:"lineId"`
	VariantID string `json:"variantId"`
	ProductID string `json:"productId,omitempty"`
	SKU       string `json:"sku,omitempty"`
	Title     string `json:"title"`
	Quantity  int    `json:"quantity"`

	// UnitCents is the catalog price of one unit in the market's currency, tax
	// included when the market is tax-inclusive.
	UnitCents int64 `json:"unitCents"`
	// ListCents is UnitCents x Quantity.
	ListCents int64 `json:"listCents"`
	// DiscountCents is what promotions took off this line.
	DiscountCents int64 `json:"discountCents"`
	// TaxRate is the rate applied to this line, a fraction (0.2 is 20%).
	TaxRate float64 `json:"taxRate"`
	// TaxCents is this line's own tax: the part of its price that is tax in a
	// tax-inclusive market, the amount added to it otherwise.
	TaxCents int64 `json:"taxCents"`
	// TotalCents is what the line costs the buyer: list less discount, plus tax
	// when the market is tax-exclusive.
	TotalCents int64 `json:"totalCents"`

	// InventoryItemIDs are the inventory items one unit of the variant consumes.
	InventoryItemIDs []string `json:"inventoryItemIds"`
}

// QuoteShipping is the shipping charge.
type QuoteShipping struct {
	OptionID      string `json:"optionId"`
	Name          string `json:"name"`
	PriceCents    int64  `json:"priceCents"`
	DiscountCents int64  `json:"discountCents"`
	TaxCents      int64  `json:"taxCents"`
}

// AppliedPromotion is a promotion that took something off.
type AppliedPromotion struct {
	Code          string `json:"code"`
	PromotionID   string `json:"promotionId"`
	DiscountCents int64  `json:"discountCents"`
}

// Quote is a cart priced entirely by the server.
//
//	SubtotalCents - DiscountCents + ShippingCents (+ TaxCents when exclusive) = TotalCents
//
// SubtotalCents is the sum of the lines' list prices before any discount.
// DiscountCents counts every line's discount and the shipping discount.
// ShippingCents is the shipping price before its discount. TaxCents is the sum of
// the lines' own tax and the tax on shipping; in a tax-inclusive market it is the
// part of TotalCents that is tax and is not added again.
type Quote struct {
	Currency     string `json:"currency"` // ISO 4217, upper case
	RegionID     string `json:"regionId"`
	Country      string `json:"country"`
	TaxInclusive bool   `json:"taxInclusive"`

	Lines      []QuoteLine        `json:"lines"`
	Shipping   QuoteShipping      `json:"shipping"`
	Promotions []AppliedPromotion `json:"promotions,omitempty"`

	SubtotalCents int64 `json:"subtotalCents"`
	DiscountCents int64 `json:"discountCents"`
	ShippingCents int64 `json:"shippingCents"`
	TaxCents      int64 `json:"taxCents"`
	TotalCents    int64 `json:"totalCents"`
}

// OrderLine is a line of a placed order.
type OrderLine struct {
	QuoteLine
	// Fulfilled is how many units have shipped.
	Fulfilled int `json:"fulfilled"`
}

// Fulfilment is one shipment: a subset of the quantities of some lines.
type Fulfilment struct {
	// ID is the shipment's fulfilment record (models/fulfillmentmodel). It is empty
	// only in the instant between a shipment being recorded and its row written;
	// sending the same key again completes it.
	ID             string       `json:"id,omitempty"`
	Key            string       `json:"key"`
	Items          []FulfilItem `json:"items"`
	TrackingNumber string       `json:"trackingNumber,omitempty"`
	Carrier        string       `json:"carrier,omitempty"`
	CreatedAt      time.Time    `json:"createdAt"`
}

// Allocation is stock held for a line: Qty units of an inventory item at a
// location.
type Allocation struct {
	InventoryItemID string `json:"inventoryItemId"`
	LocationID      string `json:"locationId"`
	Qty             int    `json:"qty"`
	// Hold is the key the hold is recorded under on the inventory level.
	Hold string `json:"hold"`
}

// RefundRecord is one refund of an order.
type RefundRecord struct {
	ID          string    `json:"id"`
	Key         string    `json:"key"`
	Cents       int64     `json:"cents"`
	Status      string    `json:"status"` // pending, succeeded, failed
	Reason      string    `json:"reason,omitempty"`
	ProviderRef string    `json:"providerRef,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
}

// Order statuses, as the order's own status and the two derived ones.
const (
	StatusOpen      = "open"
	StatusCompleted = "completed"
	StatusCancelled = "cancelled"

	PayUnpaid            = "unpaid"
	PayAuthorized        = "authorized"
	PayPaid              = "paid"
	PayPartiallyRefunded = "partially_refunded"
	PayRefunded          = "refunded"
	PayFailed            = "failed"

	FulfilNone    = "unfulfilled"
	FulfilPartial = "partially_fulfilled"
	FulfilAll     = "fulfilled"
)

// Order is a placed order as the core reads it back.
type Order struct {
	ID       string `json:"id"`
	Number   int    `json:"number"`
	Currency string `json:"currency"`
	Email    string `json:"email"`
	UserID   string `json:"userId,omitempty"`

	// Status is open, completed (every unit shipped) or cancelled.
	Status string `json:"status"`
	// PaymentStatus is unpaid, authorized, paid, partially_refunded, refunded or
	// failed.
	PaymentStatus string `json:"paymentStatus"`
	// FulfilmentStatus is unfulfilled, partially_fulfilled or fulfilled.
	FulfilmentStatus string `json:"fulfilmentStatus"`
	// Failure is why a cancelled order ended unpaid, empty otherwise.
	Failure string `json:"failure,omitempty"`

	RegionID     string `json:"regionId"`
	Country      string `json:"country"`
	TaxInclusive bool   `json:"taxInclusive"`

	Lines      []OrderLine        `json:"lines"`
	Shipping   QuoteShipping      `json:"shipping"`
	Promotions []AppliedPromotion `json:"promotions,omitempty"`

	SubtotalCents int64 `json:"subtotalCents"`
	DiscountCents int64 `json:"discountCents"`
	ShippingCents int64 `json:"shippingCents"`
	TaxCents      int64 `json:"taxCents"`
	TotalCents    int64 `json:"totalCents"`

	// CapturedCents is what the processor captured; RefundedCents what has been
	// refunded (a pending refund is not counted until it succeeds); RefundableCents
	// is what may still be refunded, which a pending refund's amount is held out of.
	CapturedCents   int64 `json:"capturedCents"`
	RefundedCents   int64 `json:"refundedCents"`
	RefundableCents int64 `json:"refundableCents"`

	// PaymentRef is the processor's transaction id for the authorization.
	PaymentRef string `json:"paymentRef,omitempty"`
	// PaymentAttemptedAt is when the processor was first asked to authorize, recorded
	// BEFORE the request is made; zero while it never was. An order with a time may
	// have a payment at the processor whatever its PaymentStatus says (an answer can be
	// lost); one without has none, and nothing was spent there.
	PaymentAttemptedAt time.Time `json:"paymentAttemptedAt,omitzero"`

	Fulfilments []Fulfilment   `json:"fulfilments,omitempty"`
	Refunds     []RefundRecord `json:"refunds,omitempty"`

	ShippingAddress Address   `json:"shippingAddress"`
	BillingAddress  Address   `json:"billingAddress"`
	CreatedAt       time.Time `json:"createdAt"`
}

// FulfilItem is some units of one line.
type FulfilItem struct {
	LineID   string `json:"lineId"`
	Quantity int    `json:"quantity"`
}

// FulfilIn is a shipment of part or all of an order.
type FulfilIn struct {
	OrderID string `json:"orderId"`
	// Key names this shipment: the same key with the same items answers the same
	// shipment and moves the stock once.
	Key   string       `json:"key"`
	Items []FulfilItem `json:"items"`

	TrackingNumber string `json:"trackingNumber,omitempty"`
	Carrier        string `json:"carrier,omitempty"`
}

// RefundIn is a refund of part or all of what an order captured.
type RefundIn struct {
	OrderID string `json:"orderId"`
	// Key names this refund: the same key with the same amount answers the same
	// refund and moves the money once.
	Key         string `json:"key"`
	AmountCents int64  `json:"amountCents"`
	Reason      string `json:"reason,omitempty"`
}
