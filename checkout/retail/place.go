// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package retail

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/idempotencykey"
	"github.com/hanzoai/commerce/models/lineitem"
	"github.com/hanzoai/commerce/models/order"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/types/currency"
	"github.com/hanzoai/commerce/payment/processor"
)

// scopePlace is the idempotency scope of order placement. The store is the
// organization's own, so a key is per organization.
const scopePlace = "retail-order"

// PlaceOrder places an order: it prices the cart on the server, creates the order,
// holds the stock, authorizes the payment and captures it.
//
// The order is replayable by in.IdempotencyKey. The same key with the same
// request answers the same order, however often and however concurrently it is
// sent: stock is held once and the processor is asked once (its own idempotency
// key, derived from the order, makes a repeat after a crash safe too). The same
// key with another request is ErrKeyReused; a first attempt still running is
// ErrInProgress.
//
// Outcomes:
//
//   - nil error: the order is paid (captured);
//   - ErrOutOfStock, ErrPaymentDeclined, ErrPaymentActionRequired,
//     ErrCaptureRefused: the order was cancelled and its stock released. The order
//     is returned beside the error, and the same refusal answers every replay of
//     the key;
//   - ErrPaymentUnknown: the processor could not say. Nothing is released and the
//     key stays open: sent again, the same request resumes and finishes;
//   - any refusal before the order exists (ErrInvalid, ErrNoMarket,
//     ErrNoCurrency, ErrNoPrice, ErrVariantUnavailable, ErrNotStocked,
//     ErrOutOfStock, ErrNoTaxRegion, ErrShippingUnavailable, ErrPromotion,
//     ErrPriceChanged): nothing was written and the key is free to use again.
func (s *Service) PlaceOrder(ctx context.Context, org *organization.Organization, in PlaceIn) (*Order, error) {
	db, err := scope(ctx, org)
	if err != nil {
		return nil, err
	}
	if s.Processor == nil {
		return nil, fmt.Errorf("%w: no payment processor", ErrInvalid)
	}
	key := strings.TrimSpace(in.IdempotencyKey)
	if err := validatePlace(in, key); err != nil {
		return nil, err
	}
	facts, err := factsOf(in)
	if err != nil {
		return nil, err
	}

	rec, replay, err := idempotencykey.Begin(db, scopePlace, key)
	if err != nil {
		return nil, err
	}
	if replay {
		return replayed(db, rec, facts)
	}
	if rec.Facts != "" && rec.Facts != facts {
		return nil, ErrKeyReused
	}

	holdID := idempotencykey.DeterministicID(scopePlace, key)
	orderID := rec.RecoveryPoint
	if orderID == "" {
		rec.Facts = facts
		if err := idempotencykey.Mark(rec, ""); err != nil {
			return nil, err
		}
		o, err := s.create(db, in, key, holdID)
		if err != nil {
			// Nothing was written that a retry would find: free the key.
			_ = rec.Delete()
			return nil, err
		}
		orderID = o.Id()
		if err := idempotencykey.Mark(rec, orderID); err != nil {
			return nil, err
		}
	}

	view, err := s.drive(ctx, db, orderID, in)
	if view != nil {
		// The order reached an end: paid, or cancelled. Seal the key.
		if cerr := idempotencykey.Complete(rec, orderID); cerr != nil {
			return view, cerr
		}
	}
	return view, err
}

// validatePlace checks what only an order, not a quote, needs.
func validatePlace(in PlaceIn, key string) error {
	switch {
	case key == "":
		return fmt.Errorf("%w: idempotencyKey is required", ErrInvalid)
	case !strings.Contains(in.Customer.Email, "@"):
		return fmt.Errorf("%w: customer.email is required", ErrInvalid)
	case strings.TrimSpace(in.Payment.Token) == "":
		return fmt.Errorf("%w: payment.token is required", ErrInvalid)
	case in.ExpectedTotalCents < 0:
		return fmt.Errorf("%w: expectedTotalCents is negative", ErrInvalid)
	}
	a := in.ShippingAddress
	for _, f := range []struct{ name, v string }{
		{"name", a.Name}, {"line1", a.Line1}, {"city", a.City}, {"postalCode", a.PostalCode}, {"country", a.Country},
	} {
		if strings.TrimSpace(f.v) == "" {
			return fmt.Errorf("%w: shippingAddress.%s is required", ErrInvalid, f.name)
		}
	}
	return nil
}

// factsOf digests the whole request, so a key sent with another request is told
// apart from a retry of the first.
func factsOf(in PlaceIn) (string, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// replayed answers a key that was already sighted.
func replayed(db *datastore.Datastore, rec *idempotencykey.IdempotencyKey, facts string) (*Order, error) {
	if rec.Facts != "" && rec.Facts != facts {
		return nil, ErrKeyReused
	}
	if rec.Status != idempotencykey.StatusCompleted {
		return nil, ErrInProgress
	}
	o, st, err := load(db, rec.Response)
	if err != nil {
		return nil, err
	}
	v := viewOf(o, st)
	if st.Stage == stageFailed {
		return v, failureErr(st.Failure)
	}
	return v, nil
}

// create prices the cart and writes the order, at stage created: nothing is held
// and nothing taken yet.
func (s *Service) create(db *datastore.Datastore, in PlaceIn, key, holdID string) (*order.Order, error) {
	q, err := s.quote(db, in.QuoteIn)
	if err != nil {
		return nil, err
	}
	if in.ExpectedTotalCents > 0 && in.ExpectedTotalCents != q.TotalCents {
		return nil, fmt.Errorf("%w: expected %d, the total is %d %s", ErrPriceChanged, in.ExpectedTotalCents, q.TotalCents, q.Currency)
	}
	cur := currency.Type(strings.ToLower(q.Currency))
	if !supports(s.Processor, cur) {
		return nil, fmt.Errorf("%w: %s", processor.ErrCurrencyNotSupported, q.Currency)
	}

	o := order.New(db)
	o.Email = strings.TrimSpace(in.Customer.Email)
	o.UserId = strings.TrimSpace(in.Customer.UserID)
	o.Currency = cur
	o.ShippingAddress = in.ShippingAddress
	o.BillingAddress = in.BillingAddress
	if o.BillingAddress == (Address{}) {
		o.BillingAddress = in.ShippingAddress
	}
	o.ShippingMethod = q.Shipping.Name
	for _, p := range q.Promotions {
		o.CouponCodes = append(o.CouponCodes, p.Code)
	}

	st := &state{
		V:            1,
		Key:          key,
		HoldID:       holdID,
		Stage:        stageCreated,
		Currency:     q.Currency,
		RegionID:     q.RegionID,
		Country:      q.Country,
		TaxInclusive: q.TaxInclusive,
		Shipping:     q.Shipping,
		Promotions:   q.Promotions,
	}
	for _, l := range q.Lines {
		st.Lines = append(st.Lines, stateLine{QuoteLine: l})

		li := lineitem.LineItem{
			ProductId:   l.ProductID,
			ProductSKU:  l.SKU,
			VariantId:   l.VariantID,
			VariantName: l.Title,
			VariantSKU:  l.SKU,
			Quantity:    l.Quantity,
		}
		li.ProductCachedValues.Price = currency.Cents(l.UnitCents)
		li.ProductCachedValues.Currency = cur
		li.ProductCachedValues.Taxable = l.TaxRate > 0
		o.Items = append(o.Items, li)
	}

	sum := summary(st)
	o.LineTotal = currency.Cents(sum.SubtotalCents)
	o.Discount = currency.Cents(sum.DiscountCents)
	o.Subtotal = currency.Cents(sum.SubtotalCents - sum.DiscountCents)
	o.TaxableLineTotal = o.Subtotal
	o.Shipping = currency.Cents(sum.ShippingCents)
	o.Tax = currency.Cents(sum.TaxCents)
	o.Total = currency.Cents(sum.TotalCents)

	if err := putState(o, st); err != nil {
		return nil, err
	}
	if err := o.Create(); err != nil {
		return nil, err
	}
	return o, nil
}

// supports reports whether the processor takes cur. A processor that lists no
// currencies is taken to take any.
func supports(p processor.PaymentProcessor, cur currency.Type) bool {
	have := p.SupportedCurrencies()
	if len(have) == 0 {
		return true
	}
	for _, c := range have {
		if strings.EqualFold(string(c), string(cur)) {
			return true
		}
	}
	return false
}

// drive carries an order from where it stands to an end: paid or cancelled. Every
// step is idempotent and persists its result, so it may be entered at any stage
// by a retry or a resume. It returns the order when it reached an end (with the
// refusal that ended a cancelled one), and nil with an error when it could not
// go on yet.
func (s *Service) drive(ctx context.Context, db *datastore.Datastore, id string, in PlaceIn) (*Order, error) {
	for range 8 {
		o, st, err := load(db, id)
		if err != nil {
			return nil, err
		}
		switch st.Stage {
		case stagePaid:
			return viewOf(o, st), nil
		case stageFailed:
			return viewOf(o, st), failureErr(st.Failure)
		case stageCreated:
			err = s.reserve(db, id, st)
		case stageReserved:
			err = s.authorize(ctx, db, id, st, o.Email, in)
		case stageAuthorized:
			err = s.capture(ctx, db, id, st)
		default:
			err = fmt.Errorf("retail: order %s is in unknown stage %q", id, st.Stage)
		}
		if err != nil {
			return nil, err
		}
	}
	return nil, fmt.Errorf("retail: order %s did not settle", id)
}

// fail ends an order unpaid: its stock is given back and it is cancelled.
func fail(db *datastore.Datastore, id string, st *state, code string) error {
	if err := release(db, st.HoldID, st.Lines); err != nil {
		return err
	}
	for _, l := range st.Lines {
		for _, a := range l.Allocs {
			if err := recordReservation(db, id+":"+l.LineID, a, 0); err != nil {
				return err
			}
		}
	}
	_, _, err := mutate(db, id, func(_ *order.Order, cur *state) error {
		if cur.Stage == stageFailed || cur.Stage == stagePaid {
			return errNoChange
		}
		cur.Stage = stageFailed
		cur.Failure = code
		return nil
	})
	return err
}

// reserve holds the stock.
func (s *Service) reserve(db *datastore.Datastore, id string, st *state) error {
	allocs, err := reserve(db, st.HoldID, st.Lines)
	if err != nil {
		if errors.Is(err, ErrOutOfStock) {
			return fail(db, id, st, failOutOfStock)
		}
		return err
	}
	for i, l := range st.Lines {
		for _, a := range allocs[i] {
			if err := recordReservation(db, id+":"+l.LineID, a, a.Qty); err != nil {
				return err
			}
		}
	}
	_, _, err = mutate(db, id, func(_ *order.Order, cur *state) error {
		if cur.Stage != stageCreated {
			return errNoChange
		}
		for i := range cur.Lines {
			cur.Lines[i].Allocs = allocs[i]
		}
		cur.Stage = stageReserved
		return nil
	})
	return err
}

// authorize asks the processor to authorize the payment, keyed by the order so a
// repeat after a crash is the processor's to de-duplicate.
func (s *Service) authorize(ctx context.Context, db *datastore.Datastore, id string, st *state, email string, in PlaceIn) error {
	total := summary(st).TotalCents
	if total == 0 {
		// A fully discounted order owes nothing: there is nothing to authorize.
		return s.settle(db, id, "", "", 0)
	}
	cur := currency.Type(strings.ToLower(st.Currency))
	res, err := s.Processor.Authorize(ctx, processor.PaymentRequest{
		Amount:         currency.Cents(total),
		Currency:       cur,
		Description:    "order " + id,
		CustomerID:     in.Payment.CustomerID,
		OrderID:        id,
		ReceiptEmail:   email,
		IdempotencyKey: "retail-" + id + "-authorize",
		Token:          in.Payment.Token,
		Metadata:       map[string]interface{}{"orderId": id, "key": st.Key},
	})
	switch {
	case err != nil:
		if declined(err) {
			return fail(db, id, st, failDeclined)
		}
		return fmt.Errorf("%w: %v", ErrPaymentUnknown, err)
	case res == nil:
		return fmt.Errorf("%w: the processor answered nothing", ErrPaymentUnknown)
	case !res.Success:
		if strings.EqualFold(res.Status, "requires_action") {
			return fail(db, id, st, failActionNeeded)
		}
		return fail(db, id, st, failDeclined)
	}
	txn := firstOf(res.TransactionID, res.ProcessorRef)
	if txn == "" {
		return fmt.Errorf("%w: the processor authorized with no transaction id", ErrPaymentUnknown)
	}
	_, _, err = mutate(db, id, func(_ *order.Order, cur *state) error {
		if cur.Stage != stageReserved {
			return errNoChange
		}
		cur.Stage = stageAuthorized
		cur.AuthID = txn
		cur.PaymentRef = txn
		return nil
	})
	return err
}

// capture captures what was authorized. The processor abstraction gives a capture
// no idempotency key; a repeat after an unknown outcome relies on the processor
// refusing a second capture of one authorization, which is surfaced as an error
// for reconciliation rather than hidden.
func (s *Service) capture(ctx context.Context, db *datastore.Datastore, id string, st *state) error {
	total := summary(st).TotalCents
	cur := currency.Type(strings.ToLower(st.Currency))
	res, err := s.Processor.Capture(ctx, st.AuthID, cur.Amount(currency.Cents(total)))
	switch {
	case err != nil:
		return fmt.Errorf("%w: capture: %v", ErrPaymentUnknown, err)
	case res == nil:
		return fmt.Errorf("%w: the processor answered nothing to the capture", ErrPaymentUnknown)
	case !res.Success:
		// The authorization stays with the processor, which has no void on the
		// abstraction; it lapses on its own.
		return fail(db, id, st, failCaptureDenied)
	}
	return s.settle(db, id, st.AuthID, firstOf(res.TransactionID, st.AuthID), total)
}

// settle records a captured payment and ends the order paid.
func (s *Service) settle(db *datastore.Datastore, id, authID, ref string, captured int64) error {
	_, _, err := mutate(db, id, func(_ *order.Order, cur *state) error {
		if cur.Stage == stagePaid || cur.Stage == stageFailed {
			return errNoChange
		}
		cur.Stage = stagePaid
		if authID != "" {
			cur.AuthID = authID
		}
		cur.PaymentRef = ref
		cur.CapturedCents = captured
		return nil
	})
	return err
}

// declined reports whether err is a processor saying no, as opposed to a
// processor that could not be reached.
func declined(err error) bool {
	return errors.Is(err, processor.ErrPaymentDeclined) ||
		errors.Is(err, processor.ErrInsufficientFunds) ||
		errors.Is(err, processor.ErrCurrencyNotSupported) ||
		errors.Is(err, processor.ErrInvalidPaymentRequest)
}

func firstOf(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// Get reads an order the organization holds. An order of another organization is
// not found: the organization's store has no such record.
func (s *Service) Get(ctx context.Context, org *organization.Organization, id string) (*Order, error) {
	db, err := scope(ctx, org)
	if err != nil {
		return nil, err
	}
	o, st, err := load(db, id)
	if err != nil {
		return nil, err
	}
	return viewOf(o, st), nil
}
