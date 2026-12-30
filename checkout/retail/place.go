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

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/idempotencykey"
	"hanzo.ai/commerce/models/lineitem"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/source/hub"
)

// scopePlace is the idempotency scope of order placement. The store is the
// organization's own, so a key is per organization.
const scopePlace = "retail-order"

// scopeDrive is the scope of the lease a request holds while it drives an order.
// Only the holder works on a key, so a second request with the same key is told
// the first is still running, and one that arrives after the first returned (even
// with its outcome unknown) resumes it at once.
const scopeDrive = "retail-drive"

// holdIDOf names the stock holds of the order a key places.
func holdIDOf(key string) string { return idempotencykey.DeterministicID(scopePlace, key) }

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
//     key stays open: sent again, the same request resumes at once and finishes
//     (the capture is reconciled with the processor first, so money already taken is
//     recorded, never captured twice);
//   - any refusal before the order exists (ErrInvalid, ErrNoMarket,
//     ErrNoCurrency, ErrNoPrice, ErrVariantUnavailable, ErrNotStocked,
//     ErrOutOfStock, ErrNoTaxRegion, ErrShippingUnavailable, ErrPromotion,
//     ErrPriceChanged): nothing was written and the key is free to use again.
func (s *Service) PlaceOrder(ctx context.Context, org *organization.Organization, in PlaceIn) (*Order, error) {
	db, err := scope(ctx, org)
	if err != nil {
		return nil, err
	}
	// A store that sells on Shopify is not charged here. Unknown is refused too.
	if sellers, err := hub.ShopifySellers(ctx, org.Name); err != nil || len(sellers) > 0 {
		return nil, errors.Join(ErrSoldElsewhere, err)
	}
	if s.Processor == nil {
		return nil, fmt.Errorf("%w: no payment processor", ErrInvalid)
	}
	if !Offered(s.Processor) {
		return nil, fmt.Errorf("%w: %s", ErrProcessorNotOffered, s.Processor.Type())
	}
	key := strings.TrimSpace(in.IdempotencyKey)
	if err := validatePlace(in, key); err != nil {
		return nil, err
	}
	facts, err := factsOf(in)
	if err != nil {
		return nil, err
	}

	// One request works on a key at a time. A request that cannot take the lease
	// answers a finished order, or says the first attempt is still running.
	lease, taken, err := idempotencykey.Hold(db, scopeDrive, key)
	if err != nil {
		return nil, err
	}
	if !taken {
		return sighted(db, key, facts)
	}
	defer lease.Release()

	rec, replay, err := idempotencykey.Begin(db, scopePlace, key)
	if err != nil {
		return nil, err
	}
	if replay && rec.Status == idempotencykey.StatusCompleted {
		return replayed(db, rec, facts)
	}
	// A guard still open is an earlier attempt that returned without finishing (or
	// died); holding the lease, this request is its continuation.
	if rec.Facts != "" && rec.Facts != facts {
		return nil, ErrKeyReused
	}

	holdID := holdIDOf(key)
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
	case in.ExpectedTotalCents != nil && *in.ExpectedTotalCents < 0:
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

// sighted answers a request that could not take the lease: another request is
// working on the key. If the key's order has finished, that is the answer.
func sighted(db *datastore.Datastore, key, facts string) (*Order, error) {
	rec := idempotencykey.New(db)
	err := rec.Get(db.NewKey(rec.Kind(), idempotencykey.DeterministicID(scopePlace, key), 0, nil))
	switch {
	case err == nil && rec.Status == idempotencykey.StatusCompleted:
		return replayed(db, rec, facts)
	case err == nil && rec.Facts != "" && rec.Facts != facts:
		return nil, ErrKeyReused
	case err == nil || errors.Is(err, datastore.ErrNoSuchEntity):
		return nil, ErrInProgress
	}
	return nil, err
}

// create prices the cart and writes the order, at stage created: nothing is held
// and nothing taken yet. It is idempotent per key: the order carries the key's
// hold id as its CartId (the checkout it was placed from), and an order already
// carrying it, left by an attempt that died before noting its id, is the order.
func (s *Service) create(db *datastore.Datastore, in PlaceIn, key, holdID string) (*order.Order, error) {
	prior := order.New(db)
	found, err := prior.Query().Filter("CartId=", holdID).Get()
	if err != nil {
		return nil, err
	}
	if found {
		return prior, nil
	}

	q, err := s.quote(db, in.QuoteIn)
	if err != nil {
		return nil, err
	}
	if in.ExpectedTotalCents != nil && *in.ExpectedTotalCents != q.TotalCents {
		return nil, fmt.Errorf("%w: expected %d, the total is %d %s", ErrPriceChanged, *in.ExpectedTotalCents, q.TotalCents, q.Currency)
	}
	cur := currency.Type(strings.ToLower(q.Currency))
	if !supports(s.Processor, cur) {
		return nil, fmt.Errorf("%w: %s", processor.ErrCurrencyNotSupported, q.Currency)
	}

	o := order.New(db)
	o.CartId = holdID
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

// Offered reports whether the core sells through the processor. A processor is
// offered by what it can do, not by its name. The core's no-double-charge argument
// needs two things of it:
//
//   - Authorize honours the idempotency key (processor.AuthorizeIdempotent), so an
//     authorization whose answer was lost and is sent again is the same payment, not
//     a second hold. Adyen and Braintree send no key; PayPal's does not bind to the
//     capture it becomes;
//   - it can say whether an authorization was captured (processor.CaptureReader),
//     from its own statuses, so a capture whose reply was lost is settled by what the
//     processor says and never taken twice, and a refund has the capture to refer to.
//     PayPal cannot: its documented API does not say which capture an authorization
//     became, and an authorization reads CAPTURED while its capture may be PENDING.
//
// Of the repository's processors only Square and Stripe declare both. A processor
// that declares neither is refused, whatever it is called.
//
// Offered is the ONE predicate: PlaceOrder and Refund refuse by it and a protocol layer
// advertises by it, so what is offered and what is accepted cannot differ.
func Offered(p processor.PaymentProcessor) bool {
	if _, ok := p.(processor.CaptureReader); !ok {
		return false
	}
	k, ok := p.(processor.AuthorizeIdempotent)
	return ok && k.IdempotentAuthorize()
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
			err = s.reserve(ctx, db, id, st)
		case stageReserved:
			err = s.authorize(ctx, db, id, st, o.Email, in)
		case stageAuthorized, stageCapturing:
			err = s.capture(ctx, db, id, st)
		default:
			err = fmt.Errorf("%w: order %s is in unknown stage %q", ErrInternal, id, st.Stage)
		}
		if err != nil {
			return nil, err
		}
	}
	return nil, fmt.Errorf("%w: order %s did not settle", ErrInternal, id)
}

// fail ends an order unpaid: an authorization it holds is voided where the
// processor can, its stock is given back and it is cancelled. A void the processor
// cannot answer leaves the order as it is, to be failed again by a retry, so the
// buyer's funds are not forgotten.
func (s *Service) fail(ctx context.Context, db *datastore.Datastore, id string, st *state, code string) error {
	if st.AuthID != "" && st.CapturedCents == 0 {
		if v, ok := s.Processor.(interface {
			CancelAuthorization(ctx context.Context, id string) error
		}); ok {
			if err := v.CancelAuthorization(ctx, st.AuthID); err != nil && !answered(err) && !s.gone(ctx, st.AuthID) {
				return fmt.Errorf("%w: void of %s: %v", ErrPaymentUnknown, st.AuthID, err)
			}
		}
	}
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

// gone reports that the processor says an authorization is over (voided, canceled,
// failed, expired): a void that failed against it has nothing left to do.
func (s *Service) gone(ctx context.Context, authID string) bool {
	tx, err := s.Processor.GetTransaction(ctx, authID)
	return err == nil && tx != nil && processor.Voided(tx.Status)
}

// reserve holds the stock.
func (s *Service) reserve(ctx context.Context, db *datastore.Datastore, id string, st *state) error {
	allocs, err := reserve(db, st.HoldID, st.Lines)
	if err != nil {
		if errors.Is(err, ErrOutOfStock) {
			return s.fail(ctx, db, id, st, failOutOfStock)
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
	if st.AuthID != "" {
		// An earlier answer carried the authorization's handle and was not a success:
		// the processor replays that answer to the same key, so ask it where the
		// authorization stands instead.
		return s.resume(ctx, db, id, st)
	}
	// Record that the processor is about to be asked, before it is: an answer that is
	// lost leaves this behind, and it is how a caller tells an order the processor may
	// hold a payment for from one it never heard of. The first request's time stays.
	at := s.now()
	if _, _, err := mutate(db, id, func(_ *order.Order, cur *state) error {
		if cur.Stage != stageReserved || !cur.AuthAskedAt.IsZero() {
			return errNoChange
		}
		cur.AuthAskedAt = at
		return nil
	}); err != nil {
		return err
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
		switch {
		case actionRequired(err):
			return s.fail(ctx, db, id, st, failActionNeeded)
		case declined(err):
			return s.fail(ctx, db, id, st, failDeclined)
		}
		return fmt.Errorf("%w: %v", ErrPaymentUnknown, err)
	case res == nil:
		return fmt.Errorf("%w: the processor answered nothing", ErrPaymentUnknown)
	case !res.Success:
		if strings.EqualFold(res.Status, "requires_action") {
			return s.fail(ctx, db, id, st, failActionNeeded)
		}
		// Only an answered refusal (processor.Answered, ErrPaymentDeclined) is a
		// decline, and those arrive as the error above. A result that is not a
		// success and says nothing recognisable (Stripe's "processing") is an
		// unknown outcome: the order stays open. When the answer names the
		// authorization, the handle is kept, so the resume reads it from the
		// processor (resume) rather than sending the key again.
		if handle := firstOf(res.ProcessorRef, res.TransactionID); handle != "" {
			if _, _, err := mutate(db, id, func(_ *order.Order, cur *state) error {
				if cur.Stage != stageReserved || cur.AuthID != "" {
					return errNoChange
				}
				cur.AuthID = handle
				return nil
			}); err != nil {
				return err
			}
		}
		return fmt.Errorf("%w: the processor answered %q without success", ErrPaymentUnknown, res.Status)
	}
	// The handle Capture takes: ProcessorRef (PayPal's authorization id, where
	// TransactionID is the order's), else TransactionID.
	txn := firstOf(res.ProcessorRef, res.TransactionID)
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

// resume continues an order whose authorization the processor answered without a
// success but with its handle (st.AuthID, stage reserved). It reads where the
// authorization stands: held goes on to capture, as an authorization that succeeded
// at once does; captured goes on to capture too, which settles it by what the
// processor says without capturing again; over is an answered refusal; and one
// still undecided, or one the processor cannot be asked about, stays unknown.
func (s *Service) resume(ctx context.Context, db *datastore.Datastore, id string, st *state) error {
	r, ok := s.Processor.(processor.AuthorizationReader)
	if !ok {
		return fmt.Errorf("%w: authorization %s is not decided, and the processor cannot be asked", ErrPaymentUnknown, st.AuthID)
	}
	where, err := r.Authorization(ctx, st.AuthID)
	if err != nil {
		return fmt.Errorf("%w: authorization %s could not be read: %v", ErrPaymentUnknown, st.AuthID, err)
	}
	switch where {
	case processor.AuthHeld, processor.AuthCaptured:
		_, _, err := mutate(db, id, func(_ *order.Order, cur *state) error {
			if cur.Stage != stageReserved {
				return errNoChange
			}
			cur.Stage = stageAuthorized
			cur.PaymentRef = cur.AuthID
			return nil
		})
		return err
	case processor.AuthOver:
		return s.fail(ctx, db, id, st, failDeclined)
	}
	return fmt.Errorf("%w: authorization %s is not decided yet", ErrPaymentUnknown, st.AuthID)
}

// capture takes the authorized money. It is the one step whose repeat is not safe
// by the processor's own key (a capture carries none), so it is made safe here:
//
//   - the order is recorded as capturing BEFORE the processor is asked, so a crash
//     leaves a record that money may have moved;
//   - on that record, and after any answer that is not a clean success, the
//     processor is asked whether the authorization was captured, through its
//     CaptureReader (the provider's own statuses; GetTransaction's are not a
//     contract). Money already taken is recorded as taken and never captured twice;
//   - a processor that cannot say, or a read that fails, leaves the outcome UNKNOWN:
//     never paid and never refused;
//   - only a refusal the processor itself answered, for an authorization seen NOT to
//     be captured, cancels the order (and voids the authorization). A capture that
//     is merely not done yet (processing, pending) is not a refusal.
func (s *Service) capture(ctx context.Context, db *datastore.Datastore, id string, st *state) error {
	if st.Stage == stageAuthorized {
		_, _, err := mutate(db, id, func(_ *order.Order, cur *state) error {
			if cur.Stage != stageAuthorized {
				return errNoChange
			}
			cur.Stage = stageCapturing
			return nil
		})
		return err
	}

	total := summary(st).TotalCents
	cur := currency.Type(strings.ToLower(st.Currency))
	ref := st.AuthID
	var res *processor.PaymentResult
	var err error
	got, in, known := s.taken(ctx, st.AuthID)
	if got == 0 {
		res, err = s.Processor.Capture(ctx, st.AuthID, cur.Amount(currency.Cents(total)))
		if err == nil && res != nil && res.Success {
			ref = firstOf(res.TransactionID, ref)
		}
		got, in, known = s.taken(ctx, st.AuthID)
	}

	// Only what the processor says it took makes an order paid: an "already
	// captured" refusal, a lost reply and a success all end here.
	switch {
	case got > 0 && (int64(got) != total || !strings.EqualFold(string(in), string(cur))):
		return fmt.Errorf("%w: capture of %s took %d %s for an order of %d %s", ErrPaymentUnknown, st.AuthID, got, in, total, cur)
	case got > 0:
		return s.settle(db, id, st.AuthID, ref, total)
	case !known:
		return fmt.Errorf("%w: capture of %s, and its state could not be read: %v", ErrPaymentUnknown, st.AuthID, err)
	case (err != nil && answered(err)) || (err == nil && res != nil && res.Error != nil && answered(res.Error)):
		return s.fail(ctx, db, id, st, failCaptureDenied)
	case err != nil:
		return fmt.Errorf("%w: capture: %v", ErrPaymentUnknown, err)
	}
	status := ""
	if res != nil {
		status = res.Status
	}
	return fmt.Errorf("%w: the capture is not done (status %q)", ErrPaymentUnknown, status)
}

// taken asks the processor what it has captured on the authorization. known is
// false when it could not say: it holds no CaptureReader, or the read failed.
func (s *Service) taken(ctx context.Context, authID string) (got currency.Cents, cur currency.Type, known bool) {
	r, ok := s.Processor.(processor.CaptureReader)
	if !ok {
		return 0, "", false
	}
	got, cur, err := r.Captured(ctx, authID)
	if err != nil {
		return 0, "", false
	}
	return got, cur, true
}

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
	return answered(err) ||
		errors.Is(err, processor.ErrPaymentDeclined) ||
		errors.Is(err, processor.ErrInsufficientFunds) ||
		errors.Is(err, processor.ErrCurrencyNotSupported) ||
		errors.Is(err, processor.ErrInvalidPaymentRequest)
}

// answered reports that err is the processor's own answer: the call reached it,
// it said no, and nothing it was asked to do was done. The repository's processors
// return their refusals this way (*processor.Answer, *processor.ActionRequired).
func answered(err error) bool {
	var a interface{ Answered() bool }
	return errors.As(err, &a) && a.Answered()
}

// actionRequired reports that err is an authentication challenge for the payer.
func actionRequired(err error) bool {
	var a *processor.ActionRequired
	return errors.As(err, &a)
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
