package basket

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"hanzo.ai/commerce/checkout/retail"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/guestcustomer"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/retailsession"
	"hanzo.ai/commerce/payment/processor"
)

// Placed is an order an agent's basket became.
type Placed struct {
	// CheckoutID is the basket that placed it.
	CheckoutID string
	Order      *retail.Order
}

// Order reads the order a basket placed, for the holder that opened the basket.
func (d *Desk) Order(ctx context.Context, seller *organization.Organization, holder, orderID string) (*Placed, error) {
	svc, db, err := d.service(ctx, seller)
	if err != nil {
		return nil, err
	}
	orderID = strings.TrimSpace(orderID)
	if orderID == "" || strings.TrimSpace(holder) == "" {
		return nil, ErrNotFound
	}
	s := retailsession.New(db)
	found, err := s.Query().Filter("OrderID=", orderID).Get()
	if err != nil {
		return nil, err
	}
	if !found || s.Holder != holder || s.OrderID != orderID {
		return nil, ErrNotFound
	}
	o, err := svc.Get(ctx, seller, orderID)
	if errors.Is(err, retail.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &Placed{CheckoutID: s.Id(), Order: o}, nil
}

// price prices a cart now and reports what stops it being completed.
func (d *Desk) price(ctx context.Context, svc *retail.Service, seller *organization.Organization, cart *cartDoc) (*Checkout, error) {
	country := strings.ToUpper(strings.TrimSpace(cart.Dest.Country))
	if country == "" {
		return nil, ErrNeedsDestination
	}
	dest := cart.Dest
	dest.Country = country
	options, err := svc.ShippingOptions(ctx, seller, country, dest.State, "")
	if err != nil {
		return nil, err
	}
	use := cart.Option
	if use == "" {
		if len(options) == 0 {
			return nil, fmt.Errorf("%w: nothing ships to %s", retail.ErrShippingUnavailable, country)
		}
		// Lines are priced under the cheapest option; its shipping is not shown
		// until the buyer chooses.
		use = options[0].OptionID
	}
	q, err := svc.Quote(ctx, seller, retail.QuoteIn{Lines: cart.Lines, ShippingAddress: dest, ShippingOptionID: use})
	if err != nil {
		return nil, err
	}
	co := &Checkout{
		Seller: seller.Name, Buyer: cart.Buyer, Destination: dest, OptionID: cart.Option,
		Currency: q.Currency, Country: q.Country, Lines: q.Lines, Options: options,
	}
	if cart.Option != "" {
		co.Shipping = q.Shipping
		co.Totals = Totals{Subtotal: q.SubtotalCents, Discount: q.DiscountCents, Shipping: q.ShippingCents, Tax: q.TaxCents, Total: q.TotalCents, TaxInclusive: q.TaxInclusive}
	} else {
		t := Totals{Subtotal: q.SubtotalCents, TaxInclusive: q.TaxInclusive}
		for _, l := range q.Lines {
			t.Discount += l.DiscountCents
			t.Tax += l.TaxCents
			t.Total += l.TotalCents
		}
		co.Totals = t
	}
	co.Problems = problems(cart, dest)
	return co, nil
}

func problems(cart *cartDoc, dest retail.Address) []Problem {
	var out []Problem
	if !strings.Contains(cart.Buyer.Email, "@") {
		out = append(out, Problem{ProblemBuyerEmail, "buyer.email", "The buyer's email is required."})
	}
	for _, f := range []struct{ name, v string }{
		{"name", dest.Name}, {"line1", dest.Line1}, {"city", dest.City}, {"postal_code", dest.PostalCode},
	} {
		if strings.TrimSpace(f.v) == "" {
			out = append(out, Problem{ProblemDestination, "destination." + f.name, "The destination's " + f.name + " is required."})
		}
	}
	if cart.Option == "" {
		out = append(out, Problem{ProblemOption, "shipping_option", "A shipping option must be chosen."})
	}
	return out
}

// view renders a session: a basket still being bought is priced now, a paid one is
// read back from its order.
func (d *Desk) view(ctx context.Context, svc *retail.Service, seller *organization.Organization, s *retailsession.Session) (*Checkout, error) {
	cart, err := decodeCart(s)
	if err != nil {
		return nil, err
	}
	var co *Checkout
	if s.Status == retailsession.Complete {
		o, err := svc.Get(ctx, seller, s.OrderID)
		if err != nil {
			return nil, err
		}
		co = &Checkout{
			Seller: seller.Name, Buyer: cart.Buyer, Destination: o.ShippingAddress, OptionID: o.Shipping.OptionID,
			Currency: o.Currency, Country: o.Country, Shipping: o.Shipping, OrderID: o.ID, Order: o,
			Options: []retail.QuoteShipping{o.Shipping},
			Totals:  Totals{Subtotal: o.SubtotalCents, Discount: o.DiscountCents, Shipping: o.ShippingCents, Tax: o.TaxCents, Total: o.TotalCents, TaxInclusive: o.TaxInclusive},
		}
		for _, l := range o.Lines {
			co.Lines = append(co.Lines, l.QuoteLine)
		}
	} else {
		if co, err = d.price(ctx, svc, seller, cart); err != nil {
			return nil, err
		}
	}
	co.ID, co.Status, co.Failure = s.Id(), s.Status, s.Failure
	return co, nil
}

// Complete pays a basket through the retail core. key is the protocol's
// idempotency key: one key is one completion.
//
// The checkout is returned beside every error that has one worth showing:
// *Incomplete, retail.ErrPriceChanged (the basket now shows the new total, which
// the response to the agent carries), a refused payment and retail.ErrPaymentUnknown.
//
// A completion ends the basket Failed only in a refusal the retail core states as
// terminal (see Terminal). Any other error, and any error with an order beside it,
// leaves the basket Pending under the same key: that key resumes it (Complete again,
// or Resume), another key is ErrConflict, and nothing is charged twice.
func (d *Desk) Complete(ctx context.Context, seller *organization.Organization, holder, id, key string, pay Payment) (*Checkout, error) {
	svc, db, err := d.service(ctx, seller)
	if err != nil {
		return nil, err
	}
	key = strings.TrimSpace(key)
	if key == "" || strings.TrimSpace(pay.Token) == "" {
		return nil, fmt.Errorf("%w: a key and a payment token are required", ErrInvalid)
	}
	s, err := d.load(db, holder, id)
	if err != nil {
		return nil, err
	}
	switch s.Status {
	case retailsession.Complete:
		if s.Claim != key {
			return nil, fmt.Errorf("%w: the checkout is already paid", ErrConflict)
		}
		return d.view(ctx, svc, seller, s)
	case retailsession.Canceled:
		return nil, fmt.Errorf("%w: the checkout is canceled", ErrConflict)
	case retailsession.Pending:
		if s.Claim != key {
			return nil, fmt.Errorf("%w: %w", ErrConflict, ErrCompleting)
		}
		if s.Pay != digestOf(pay) {
			return nil, fmt.Errorf("%w: another payment is being made for this checkout", ErrConflict)
		}
		// The digest above proves this payment carries the claim's terms. How far the
		// mandate is held depends on whether the processor may already have been asked:
		// the order records the time it first was, before asking.
		//
		// Never asked (no order yet, or none that reached the processor): nothing of the
		// mandate was used, so it is held in full as a new completion is (expiry now,
		// revocation, room), but to the basket the claim recorded: the agent agreed to
		// those lines and that total and nothing was charged, so a price that moved
		// since is not a reason to refuse it. A refusal here is final: the processor
		// was provably never asked, so the completion is ended, its order cancelled and
		// its stock released (withdraw), where leaving it pending would hold the stock
		// for ever under a key nothing could move.
		//
		// Asked: an answer lost after the processor consumed the grant leaves its room
		// and active state used up by our own attempt, and holding that again would
		// refuse the resume for ever with the stock held. The merchant and the expiry at
		// the time of the attempt are held; the rest is the processor's, which replays
		// its own answer to the same idempotency key ("retail-<order>-authorize") and
		// refuses a token it did not take.
		asked, err := d.attempted(ctx, svc, seller, s)
		if err != nil {
			return nil, err
		}
		if !asked.IsZero() {
			err = d.CheckAttempted(pay.Host, pay.Mandate, asked)
		} else {
			err = d.checkClaimed(s, pay)
		}
		if err != nil {
			var me *MandateError
			if asked.IsZero() && errors.As(err, &me) {
				return d.withdraw(ctx, svc, db, seller, s, me)
			}
			co, _ := d.view(ctx, svc, seller, s)
			return co, err
		}
		return d.drive(ctx, svc, db, seller, s, pay)
	case retailsession.Failed:
		if s.Claim == key {
			co, err := d.view(ctx, svc, seller, s)
			if err != nil {
				return nil, err
			}
			return co, failureOf(s.Failure)
		}
	}

	cart, err := decodeCart(s)
	if err != nil {
		return nil, err
	}
	if pay.Buyer != nil {
		cart.Buyer = *pay.Buyer
	}
	co, err := d.price(ctx, svc, seller, cart)
	if err != nil {
		return nil, err
	}
	co.ID, co.Status, co.Seller = id, s.Status, seller.Name
	if len(co.Problems) > 0 {
		return co, &Incomplete{Problems: co.Problems}
	}
	if cart.Shown != co.Totals.Total || cart.Currency != co.Currency {
		// The price moved since the buyer was shown it: show the new one, charge nothing.
		if _, err := d.show(db, id, co); err != nil {
			return nil, err
		}
		return co, fmt.Errorf("%w: it was %d and is %d %s", retail.ErrPriceChanged, cart.Shown, co.Totals.Total, co.Currency)
	}
	if err := d.CheckMandate(pay.Host, co, pay.Mandate); err != nil {
		return co, err
	}
	digest := digestOf(pay)

	// Claim the completion under this key, but only for the basket that was priced:
	// a change that landed since is a conflict, never a charge for something else.
	var rival string
	claimed, _, err := retailsession.Change(db, id, func(x *retailsession.Session) bool {
		if x.Status != retailsession.Open && x.Status != retailsession.Failed {
			rival = "the checkout is " + x.Status
			return false
		}
		cur, derr := decodeCart(x)
		if derr != nil {
			rival = derr.Error()
			return false
		}
		if !sameBasket(cur, cart) {
			rival = "the checkout changed while it was being completed"
			return false
		}
		cur.Buyer = cart.Buyer
		doc, derr := encodeCart(cur)
		if derr != nil {
			rival = derr.Error()
			return false
		}
		x.Cart, x.Status, x.Claim, x.Failure, x.Pay = doc, retailsession.Pending, key, "", digest
		x.Attempt++
		return true
	})
	if err != nil {
		return nil, err
	}
	if claimed == nil || claimed.Status != retailsession.Pending || claimed.Claim != key {
		if claimed != nil && claimed.Status == retailsession.Complete && claimed.Claim == key {
			return d.view(ctx, svc, seller, claimed) // a request with this key paid it meanwhile
		}
		if rival == "" {
			rival = "the checkout is not open"
		}
		return nil, fmt.Errorf("%w: %s", ErrConflict, rival)
	}
	return d.drive(ctx, svc, db, seller, claimed, pay)
}

// attempted reads when the processor was first asked to authorize this claim's order:
// zero when there is no order or it never got that far.
func (d *Desk) attempted(ctx context.Context, svc *retail.Service, seller *organization.Organization, s *retailsession.Session) (time.Time, error) {
	o, err := svc.Attempt(ctx, seller, s.Id()+"/"+strconv.Itoa(s.Attempt))
	if err != nil || o == nil {
		return time.Time{}, err
	}
	return o.PaymentAttemptedAt, nil
}

// checkClaimed holds the claimed basket, as the claim recorded it (its lines, the total
// the buyer was shown and its currency, never a fresh quote), to the whole mandate, for a
// resume the processor cannot have heard of.
func (d *Desk) checkClaimed(s *retailsession.Session, pay Payment) error {
	if pay.Mandate == nil {
		return nil
	}
	cart, err := decodeCart(s)
	if err != nil {
		return err
	}
	co := &Checkout{Currency: cart.Currency, Totals: Totals{Total: cart.Shown}}
	for _, l := range cart.Lines {
		co.Lines = append(co.Lines, retail.QuoteLine{VariantID: l.VariantID, Quantity: l.Quantity})
	}
	return d.CheckMandate(pay.Host, co, pay.Mandate)
}

// withdraw ends a claimed completion whose mandate no longer holds and whose processor
// was never asked: the retail core cancels the order it may hold (releasing its stock,
// under the lease a drive works under, and only while the processor is still unasked),
// and the session goes Failed with the refusal's code. The same key is then answered
// that refusal, and another key may pay. If the order cannot be withdrawn (a drive is
// running, or the processor was asked meanwhile) the session is left Pending under its
// key, as any completion whose outcome is unknown.
func (d *Desk) withdraw(ctx context.Context, svc *retail.Service, db *datastore.Datastore, seller *organization.Organization, s *retailsession.Session, me *MandateError) (*Checkout, error) {
	if err := svc.CancelUnasked(ctx, seller, s.Id()+"/"+strconv.Itoa(s.Attempt)); err != nil {
		co, _ := d.view(ctx, svc, seller, s)
		if co != nil {
			co.Status = retailsession.Pending
		}
		return co, err
	}
	cur, _, err := retailsession.Change(db, s.Id(), func(x *retailsession.Session) bool {
		if x.Status != retailsession.Pending || x.Claim != s.Claim {
			return false
		}
		x.Status, x.Failure, x.Pay = retailsession.Failed, me.Code, ""
		return true
	})
	if err != nil {
		return nil, err
	}
	if cur == nil {
		cur = s
	}
	co, verr := d.view(ctx, svc, seller, cur)
	if verr != nil {
		return nil, me
	}
	co.Status, co.Failure = retailsession.Failed, me.Code
	return co, me
}

// sameBasket reports whether two baskets are the one that was priced: the lines,
// the destination, the chosen option, the total shown and the currency.
func sameBasket(a, b *cartDoc) bool {
	x, y := *a, *b
	x.Buyer, y.Buyer = Buyer{}, Buyer{}
	bx, ex := json.Marshal(x)
	by, ey := json.Marshal(y)
	return ex == nil && ey == nil && string(bx) == string(by)
}

// digestOf is the digest a pending session keeps of its payment: a retry of the
// completion must present the same payment to move it.
func digestOf(p Payment) string {
	b, _ := json.Marshal(struct {
		Token   string
		Billing *retail.Address
		Host    string
		Mandate *terms
	}{p.Token, p.Billing, strings.ToLower(p.Host), termsOf(p.Mandate)})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// drive places the order of a claimed (pending) session, from the basket the claim
// stored and the payment the request presents (its digest matched the claim's), and ends the session by what the retail core answers.
func (d *Desk) drive(ctx context.Context, svc *retail.Service, db *datastore.Datastore, seller *organization.Organization, claimed *retailsession.Session, pay Payment) (*Checkout, error) {
	id, key := claimed.Id(), claimed.Claim
	cart, err := decodeCart(claimed)
	if err != nil {
		return nil, err
	}
	dest := cart.Dest
	dest.Country = strings.ToUpper(strings.TrimSpace(dest.Country))
	shown := cart.Shown
	userID := pay.UserID
	if userID == "" {
		// A guest is the seller's customer by email, fixed on the session so that
		// every drive of this completion orders for the same one.
		userID = claimed.Customer
		if userID == "" {
			made, err := customerOf(db, seller.Name, cart.Buyer)
			if err != nil {
				return nil, err
			}
			cur, _, err := retailsession.Change(db, id, func(x *retailsession.Session) bool {
				if x.Customer != "" {
					return false
				}
				x.Customer = made
				return true
			})
			if err != nil || cur == nil {
				return nil, fmt.Errorf("basket: checkout %s: its customer could not be recorded: %v", id, err)
			}
			userID = cur.Customer
		}
	}
	in := retail.PlaceIn{
		QuoteIn:            retail.QuoteIn{Lines: cart.Lines, ShippingAddress: dest, ShippingOptionID: cart.Option},
		Customer:           retail.Customer{UserID: userID, Email: strings.TrimSpace(cart.Buyer.Email)},
		Payment:            retail.PaymentIn{Token: pay.Token},
		IdempotencyKey:     id + "/" + strconv.Itoa(claimed.Attempt),
		ExpectedTotalCents: &shown,
	}
	if pay.Billing != nil {
		in.BillingAddress = *pay.Billing
	}
	ord, perr := svc.PlaceOrder(ctx, seller, in)
	end := func(f func(*retailsession.Session)) (*retailsession.Session, error) {
		cur, _, err := retailsession.Change(db, id, func(x *retailsession.Session) bool {
			if x.Status != retailsession.Pending || x.Claim != key {
				return false
			}
			f(x)
			return true
		})
		return cur, err
	}
	switch {
	case perr == nil && ord != nil:
		cur, err := end(func(x *retailsession.Session) { x.Status, x.OrderID, x.Pay = retailsession.Complete, ord.ID, "" })
		if err != nil {
			return nil, err
		}
		return d.view(ctx, svc, seller, cur)
	case perr == nil:
		perr = errors.New("basket: the order core answered no order")
	}
	if !Terminal(perr) || (ord != nil && ord.CapturedCents > 0) {
		// An outcome that is not an explicit refusal, or one with money captured
		// beside it: the charge may have happened. Stay pending under this key.
		co, _ := d.view(ctx, svc, seller, claimed)
		if co != nil {
			co.Status = retailsession.Pending
		}
		return co, perr
	}
	code := failureCode(perr)
	cur, err := end(func(x *retailsession.Session) { x.Status, x.Failure, x.Pay = retailsession.Failed, code, "" })
	if err != nil {
		return nil, err
	}
	if cur == nil {
		cur = claimed
	}
	co, verr := d.view(ctx, svc, seller, cur)
	if verr != nil {
		return nil, perr
	}
	co.Status, co.Failure = retailsession.Failed, code
	return co, perr
}

// failures are the refusals of the retail core that end a completion, by the code
// a session keeps. Each is explicit and terminal: either nothing was written, or
// the order was cancelled with its stock released and nothing captured.
var failures = []struct {
	code string
	err  error
}{
	{"payment_declined", retail.ErrPaymentDeclined},
	{"payment_action_required", retail.ErrPaymentActionRequired},
	{"capture_refused", retail.ErrCaptureRefused},
	{"out_of_stock", retail.ErrOutOfStock},
	{"price_changed", retail.ErrPriceChanged},
	{"shipping_unavailable", retail.ErrShippingUnavailable},
	{"variant_unavailable", retail.ErrVariantUnavailable},
	{"no_price", retail.ErrNoPrice},
	{"no_market", retail.ErrNoMarket},
	{"no_currency", retail.ErrNoCurrency},
	{"not_stocked", retail.ErrNotStocked},
	{"no_tax_region", retail.ErrNoTaxRegion},
	{"promotion", retail.ErrPromotion},
	{"invalid", retail.ErrInvalid},
	{"processor_not_offered", retail.ErrProcessorNotOffered},
}

// Terminal reports whether err is one of the retail core's explicit refusals, the
// only outcomes that end a completion Failed. Anything else (a lost processor
// answer, a store error, a key reused, an attempt still running) is not known to
// have taken nothing.
func Terminal(err error) bool { return failureCode(err) != "" }

func failureCode(err error) string {
	var me *MandateError
	if errors.As(err, &me) {
		// A mandate refusal ends a completion only where the basket ends it itself
		// (withdraw): the processor was never asked.
		return me.Code
	}
	if errors.Is(err, processor.ErrCurrencyNotSupported) {
		// The seller's processor does not take the market's currency; the retail core
		// refuses before it holds stock or asks the processor for anything.
		return "no_currency"
	}
	for _, f := range failures {
		if errors.Is(err, f.err) {
			return f.code
		}
	}
	return ""
}

func failureOf(code string) error {
	if strings.HasPrefix(code, "mandate_") {
		return &MandateError{Code: code, Message: "the payment's mandate no longer held when the completion resumed; nothing was charged"}
	}
	for _, f := range failures {
		if f.code == code {
			return f.err
		}
	}
	return fmt.Errorf("basket: the last completion ended in an unknown refusal %q", code)
}

// FailureError is the retail refusal a Failed basket's Failure code stands for.
func FailureError(code string) error { return failureOf(code) }

// customerOf is the customer an order is recorded for, for a guest: the seller's guest
// record of that email (models/guestcustomer), made once however many first purchases
// race. It is never a models/user: a guest by email must not attach to an account that
// has credentials, so an order can never be read through, or credited to, someone who
// merely registered the same address.
func customerOf(db *datastore.Datastore, seller string, b Buyer) (string, error) {
	email := strings.ToLower(strings.TrimSpace(b.Email))
	if !strings.Contains(email, "@") {
		return "", fmt.Errorf("%w: a guest buyer needs an email", ErrInvalid)
	}
	return guestcustomer.Ensure(db, seller, email, strings.TrimSpace(b.Name))
}
