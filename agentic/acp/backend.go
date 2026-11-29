// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package acp

import (
	"context"
	"errors"
)

type quietKey struct{}
type hostKey struct{}

// WithHost returns ctx carrying the host a request addressed. The Service sets it on
// every request from Config.Host (the request's own Host by default); a backend that
// sells for the store at that host (Retail) reads it with HostOf. A host that acts
// outside a request (OrderEvent) sets it itself.
func WithHost(ctx context.Context, host string) context.Context {
	return context.WithValue(ctx, hostKey{}, host)
}

// HostOf is the host a request addressed, as the Service stated it, "" when none.
func HostOf(ctx context.Context) string { h, _ := ctx.Value(hostKey{}).(string); return h }

// quiet marks a Backend.Read as the Service's own state check, made before a change.
// Its answer is not shown to the agent, so a backend that remembers what a buyer was
// shown (Retail) must not record it.
func quiet(ctx context.Context) context.Context { return context.WithValue(ctx, quietKey{}, true) }

// IsQuiet reports whether ctx marks a read the agent will not see.
func IsQuiet(ctx context.Context) bool { v, _ := ctx.Value(quietKey{}).(bool); return v }

// Caller is the party a request acts for, established by the host from the bearer token.
type Caller struct {
	// Org is the merchant the agent buys from.
	Org string
	// Subject is the buyer the agent acts for.
	Subject string
	// Host is the host the request addressed.
	Host string
	// Customer is the authenticated customer the request is made for: a principal the
	// host's identity boundary validated. Empty is a guest. Only the retail backend
	// reads it; it is never the merchant organization (Org).
	Customer string
}

// State is where a checkout stands.
type State string

// States of a Checkout.
const (
	// Open can still be changed and completed.
	Open State = "open"
	// Paying has a payment started that is not yet settled.
	Paying State = "paying"
	// Paid is complete: Receipt names the order.
	Paid State = "paid"
	// Failed had a completion refused (Refusal); it can be completed again.
	Failed State = "failed"
	// Canceled was abandoned.
	Canceled State = "canceled"
)

// Product is the one item a checkout sells.
type Product struct {
	// ID is the item id an agent names in line_items.
	ID   string
	Name string
}

// Receipt is the order a completed checkout created.
type Receipt struct {
	// ID is the seller's order id.
	ID string
}

// Refusal is why a completion was refused, as a MessageError code and resolution.
type Refusal struct {
	Code       string
	Param      string
	Resolution string
	Message    string
}

// Checkout is a checkout as the seller's commerce system holds it.
type Checkout struct {
	ID    string
	State State
	Item  Product
	// Total is what completing charges for the one unit of Item, in minor units.
	Total   int64
	Receipt *Receipt
	Refusal *Refusal
	// Basket, set by a Cart backend, states what the single Item and Total cannot:
	// several lines of any quantity, the market's currency, shipping and tax. Item
	// and Total then name the first line and the amount charged.
	Basket *Basket
}

// Basket is a checkout of physical goods as the seller states it, in the wire's own
// shapes. Every amount is in minor units of Currency.
type Basket struct {
	// Currency is the lowercase ISO 4217 code of the market.
	Currency           string
	Lines              []LineItem
	Totals             []Total
	Buyer              *Buyer
	FulfillmentDetails *FulfillmentDetails
	FulfillmentOptions []FulfillmentOption
	Selected           []SelectedFulfillmentOption
	// NotReady says the basket lacks something an order needs (status
	// not_ready_for_payment); Messages say what.
	NotReady bool
	Messages []Message
	// Order is the order a paid basket became, without its permalink, which the
	// Service sets, and without its type.
	Order *Order
}

// Cart is a Backend that sells baskets: a retail seller. The Service gives it the
// whole request, so it can take quantities, several lines, a buyer and a
// destination, and answer in the market's currency. A Backend that is not a Cart
// sells one unit of one item in one currency, and the Service refuses the rest.
type Cart interface {
	Backend
	// OpenCart opens a checkout for the request's lines.
	OpenCart(ctx context.Context, who Caller, req *CreateRequest) (*Checkout, error)
	// ChangeCart applies the request to a checkout that is still open.
	ChangeCart(ctx context.Context, who Caller, id string, req *UpdateRequest) (*Checkout, error)
}

// Markets is implemented by a Backend that settles in more than one currency; the
// discovery document lists them.
type Markets interface {
	Currencies() []string
}

// Placed is implemented by a Backend that can state an order it placed, so the
// host can announce a change to it (Service.OrderEvent).
type Placed interface {
	// Order answers an order of the caller's, without its permalink.
	Order(ctx context.Context, who Caller, id string) (*Order, error)
}

// Charge is the payment an agent submits, matched to a handler the session declared.
type Charge struct {
	Handler    PaymentHandler
	Instrument string
	Credential string
	Token      string
	// Buyer and Billing are what the completion request carried of them, nil when it
	// carried none. The single-item Commerce backend ignores both.
	Buyer   *Buyer
	Billing *Address
}

// ErrNoItem is what a Backend returns for an item id it does not sell.
var ErrNoItem = errors.New("acp: no such item")

// Backend is the seller's commerce system. It returns a *Fault for a refusal the agent can act
// on and ErrNoItem for an unknown item; any other error is reported and answered as a
// processing_error. Pay returns a declined payment as a Checkout in State Failed.
type Backend interface {
	// Currency is the lowercase ISO 4217 code the seller settles in.
	Currency() string
	// Open starts a checkout selling item.
	Open(ctx context.Context, who Caller, item string) (*Checkout, error)
	// Change replaces the item of a checkout that is still open.
	Change(ctx context.Context, who Caller, id, item string) (*Checkout, error)
	// Read answers where a checkout is.
	Read(ctx context.Context, who Caller, id string) (*Checkout, error)
	// Pay completes a checkout; the charge is bound to the checkout and the Idempotency-Key.
	Pay(ctx context.Context, who Caller, id, key string, pay Charge) (*Checkout, error)
	// Cancel abandons a checkout that is still open.
	Cancel(ctx context.Context, who Caller, id string) (*Checkout, error)
}
