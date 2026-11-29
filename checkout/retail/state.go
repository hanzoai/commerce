// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package retail

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/mixin"
	"github.com/hanzoai/commerce/models/order"
	"github.com/hanzoai/commerce/models/payment"
	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/models/types/fulfillment"

	ct "github.com/hanzoai/commerce/types"
)

// An order is the existing models/order record, with the retail facts the model
// has no field for (stage, per-line tax and stock holds, the shipments and refunds
// made) kept as one JSON document under this metadata key. That document is the
// only thing the core changes after an order is placed, and every change to it is
// a swap (mixin.Model.Swap): it lands only while the order is still the one that
// was read, so two shipments, two refunds or a refund and a shipment racing on one
// order each see the other's change and none is lost.
const stateKey = "retail"

// Stages of an order's life, in the order they are reached. failed is terminal.
const (
	stageCreated    = "created"    // the order exists; nothing is held, nothing taken
	stageReserved   = "reserved"   // the stock is held
	stageAuthorized = "authorized" // the payment is authorized, not yet captured
	stageCapturing  = "capturing"  // the capture was asked for: the money may have moved
	stagePaid       = "paid"       // the payment is captured
	stageFailed     = "failed"     // cancelled: stock released, nothing captured
)

// stateLine is a line with the stock held for it.
type stateLine struct {
	QuoteLine
	Fulfilled int          `json:"fulfilled"`
	Allocs    []Allocation `json:"allocs,omitempty"`
}

// state is the retail document of one order.
type state struct {
	V       int    `json:"v"`
	Key     string `json:"key"`
	HoldID  string `json:"holdId"`
	Stage   string `json:"stage"`
	Failure string `json:"failure,omitempty"`

	Currency     string `json:"currency"`
	RegionID     string `json:"regionId"`
	Country      string `json:"country"`
	TaxInclusive bool   `json:"taxInclusive"`

	Lines      []stateLine        `json:"lines"`
	Shipping   QuoteShipping      `json:"shipping"`
	Promotions []AppliedPromotion `json:"promotions,omitempty"`

	// AuthID is the processor's transaction id for the authorization; PaymentRef
	// the id refunds are made against (the capture's, else the authorization's).
	AuthID     string `json:"authId,omitempty"`
	PaymentRef string `json:"paymentRef,omitempty"`
	// AuthAskedAt is when the processor was first asked to authorize; it is written
	// before the request, so a request whose answer was lost leaves it behind.
	AuthAskedAt   time.Time `json:"authAskedAt,omitzero"`
	CapturedCents int64     `json:"capturedCents"`

	Fulfilments []Fulfilment   `json:"fulfilments,omitempty"`
	Refunds     []RefundRecord `json:"refunds,omitempty"`
}

// Owns reports whether the retail core placed o. Such an order's shipments are
// the core's (Service.Fulfil keys them by its own line ids and moves the stock),
// so no other writer of fulfilment rows may ship it.
func Owns(o *order.Order) bool {
	raw, ok := o.Metadata[stateKey].(string)
	return ok && raw != ""
}

// stateOf reads the retail document of an order. An order with none was not
// placed by this core, and is not found here.
func stateOf(o *order.Order) (*state, error) {
	raw, ok := o.Metadata[stateKey].(string)
	if !ok || raw == "" {
		return nil, ErrNotFound
	}
	st := new(state)
	if err := json.Unmarshal([]byte(raw), st); err != nil {
		return nil, fmt.Errorf("%w: order %s: unreadable state: %v", ErrInternal, o.Id(), err)
	}
	return st, nil
}

// putState writes the document onto the order and brings the order's own fields
// (status, payment, fulfilment, amounts paid and refunded) in line with it, so
// every other reader of models/order sees the truth too.
func putState(o *order.Order, st *state) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if o.Metadata == nil {
		o.Metadata = make(ct.Map)
	}
	o.Metadata[stateKey] = string(b)

	v := summary(st)
	switch v.Status {
	case StatusCancelled:
		o.Status = order.Cancelled
	case StatusCompleted:
		o.Status = order.Completed
	default:
		o.Status = order.Open
	}
	switch v.PaymentStatus {
	case PayPaid, PayPartiallyRefunded:
		o.PaymentStatus = payment.Paid
	case PayRefunded:
		o.PaymentStatus = payment.Refunded
	case PayFailed:
		o.PaymentStatus = payment.Failed
	default:
		o.PaymentStatus = payment.Unpaid
	}
	switch v.FulfilmentStatus {
	case FulfilAll:
		o.Fulfillment.Status = fulfillment.Completed
	case FulfilPartial:
		o.Fulfillment.Status = fulfillment.Processed
	default:
		o.Fulfillment.Status = fulfillment.Pending
	}
	o.Paid = currency.Cents(st.CapturedCents)
	o.Refunded = currency.Cents(v.RefundedCents)
	o.Balance = currency.Cents(max(v.TotalCents-st.CapturedCents, 0))
	return nil
}

// viewOf is the order as callers read it.
func viewOf(o *order.Order, st *state) *Order {
	v := summary(st)
	v.ID = o.Id()
	v.Number = o.NumberFromId()
	v.Email = o.Email
	v.UserID = o.UserId
	v.ShippingAddress = o.ShippingAddress
	v.BillingAddress = o.BillingAddress
	v.CreatedAt = o.CreatedAt
	return v
}

// summary is everything about an order that follows from its document alone:
// amounts, statuses, and what remains to ship or refund.
func summary(st *state) *Order {
	v := &Order{
		Currency:           st.Currency,
		RegionID:           st.RegionID,
		Country:            st.Country,
		TaxInclusive:       st.TaxInclusive,
		Shipping:           st.Shipping,
		Promotions:         st.Promotions,
		CapturedCents:      st.CapturedCents,
		PaymentRef:         st.PaymentRef,
		PaymentAttemptedAt: st.AuthAskedAt,
		Fulfilments:        st.Fulfilments,
		Refunds:            st.Refunds,
		Failure:            st.Failure,
	}

	ordered, shipped := 0, 0
	for _, l := range st.Lines {
		v.Lines = append(v.Lines, OrderLine{QuoteLine: l.QuoteLine, Fulfilled: l.Fulfilled})
		v.SubtotalCents += l.ListCents
		v.DiscountCents += l.DiscountCents
		v.TaxCents += l.TaxCents
		ordered += l.Quantity
		shipped += l.Fulfilled
	}
	v.ShippingCents = st.Shipping.PriceCents
	v.DiscountCents += st.Shipping.DiscountCents
	v.TaxCents += st.Shipping.TaxCents
	v.TotalCents = v.SubtotalCents - v.DiscountCents + v.ShippingCents
	if !st.TaxInclusive {
		v.TotalCents += v.TaxCents
	}

	// Refunded is what has been refunded. A pending refund is not yet one, but it
	// holds its amount against what may still be refunded.
	var pending int64
	for _, r := range st.Refunds {
		switch r.Status {
		case "succeeded":
			v.RefundedCents += r.Cents
		case "pending":
			pending += r.Cents
		}
	}
	v.RefundableCents = max(st.CapturedCents-v.RefundedCents-pending, 0)

	switch {
	case shipped == 0:
		v.FulfilmentStatus = FulfilNone
	case shipped < ordered:
		v.FulfilmentStatus = FulfilPartial
	default:
		v.FulfilmentStatus = FulfilAll
	}

	switch st.Stage {
	case stageFailed:
		v.PaymentStatus = PayFailed
		v.Status = StatusCancelled
	case stagePaid:
		switch {
		case st.CapturedCents > 0 && v.RefundedCents >= st.CapturedCents:
			v.PaymentStatus = PayRefunded
		case v.RefundedCents > 0:
			v.PaymentStatus = PayPartiallyRefunded
		default:
			v.PaymentStatus = PayPaid
		}
		v.Status = StatusOpen
		if v.FulfilmentStatus == FulfilAll {
			v.Status = StatusCompleted
		}
	case stageAuthorized, stageCapturing:
		v.PaymentStatus = PayAuthorized
		v.Status = StatusOpen
	default:
		v.PaymentStatus = PayUnpaid
		v.Status = StatusOpen
	}
	return v
}

// missing reports that err means no such order. The order kind falls back to
// reading the id as an order number when no record has that key, and for an id that
// is not a number (another organization's order id, in this store) that fallback
// answers a strconv error instead of datastore.ErrNoSuchEntity: both are "not here".
func missing(err error) bool {
	var num *strconv.NumError
	return errors.Is(err, datastore.ErrNoSuchEntity) || errors.As(err, &num)
}

// errNoChange is returned by a change that finds nothing to write.
var errNoChange = errors.New("retail: nothing to change")

// mutate reads order id, applies change to its retail document and swaps the
// order in, reading again when another writer changed it first. change must be a
// pure function of what it is given: it runs again on every round. A change that
// returns errNoChange writes nothing and succeeds.
func mutate(db *datastore.Datastore, id string, change func(*order.Order, *state) error) (*order.Order, *state, error) {
	for range mixin.Rounds() {
		o := order.New(db)
		if err := o.GetById(id); err != nil {
			if missing(err) {
				return nil, nil, ErrNotFound
			}
			return nil, nil, err
		}
		st, err := stateOf(o)
		if err != nil {
			return nil, nil, err
		}
		if err := change(o, st); err != nil {
			if errors.Is(err, errNoChange) {
				return o, st, nil
			}
			return nil, nil, err
		}
		if err := putState(o, st); err != nil {
			return nil, nil, err
		}
		ok, err := o.Swap()
		if err != nil {
			return nil, nil, err
		}
		if ok {
			return o, st, nil
		}
	}
	return nil, nil, fmt.Errorf("%w: %s", ErrConflict, id)
}

// load reads an order and its retail document.
func load(db *datastore.Datastore, id string) (*order.Order, *state, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, nil, ErrNotFound
	}
	o := order.New(db)
	if err := o.GetById(id); err != nil {
		if missing(err) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	st, err := stateOf(o)
	if err != nil {
		return nil, nil, err
	}
	return o, st, nil
}
