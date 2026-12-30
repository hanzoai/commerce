// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

// Package basket is the protocol-neutral retail checkout the UCP and ACP retail
// bindings share: a basket of variants and quantities that an agent opens, changes,
// reads, completes and cancels, priced and paid through checkout/retail.
//
// The retail core is request-free and keeps no cart: the cart is its input. A
// protocol checkout is a resource an agent comes back to (create, update the
// quantity, pick a shipping option, complete), so this package keeps the missing
// piece, the basket, as a models/retailsession in the SELLER's own store. It moves
// no money and prices nothing itself: every amount is checkout/retail's, the
// market's currency, tax and shipping included, and completing is
// retail.PlaceOrder with the seller's own processor.
//
// # Who sells, who buys (current implementation, buyer identity pending the CTO)
//
// How the seller is resolved is described below. How the buyer is identified (a buyer
// is not the seller; a guest is made the seller's customer by email) is the current
// implementation, pending the CTO's decision, and is not settled.
//
// The seller is the store a verified claim names for the host the request addressed:
// the merchant's storefront or agent endpoint. The mounting host resolves it
// (agentic/seller.Resolver), from DNS-verified, globally unique domain claims only: a
// host is a claim that must be proven, and an organization's own list of websites is
// something its admins write unverified, so commerce reads none. The canonical host
// comes from the host of the request itself (the signed @authority for a signed UCP
// request), never from a header the caller writes, is never defaulted, and is never the
// caller's own organization. An unknown host is a 404, and with no resolver everything
// is.
//
// The buyer is a person, never an organization. Either an authenticated customer, a
// principal the host's identity boundary validated (Payment.UserID, and the holder of
// the basket), or a guest: an email and a tokenized payment, no raw card data. A guest
// is made a customer of the seller by email, in the seller's own store, and the order
// records that customer. The holder, who may read and continue a basket, is for an
// authenticated buyer the seller and the principal; for a guest the seller and the
// agent client that opened it (the platform whose signature verified, or the bearer
// principal), and the basket's own 128-bit id is the capability to name it. A guest
// holder is bound to the client, not to the email: a read request carries no email, and
// the id that names the basket is unguessable.
//
// The payment credential is bound by its mandate, when it carries one (Mandate): the merchant a mandate names is exactly that verified canonical host.
//
// # What the basket can say
//
//   - A destination country is required to open a basket: it picks the market, and
//     the market fixes the currency. A currency is never defaulted.
//   - Until a shipping option is chosen the totals are the goods alone (their tax
//     included) and Checkout.Totals.Shipping is zero; the options that serve the
//     destination are listed in Checkout.Options, priced.
//   - Completing needs a buyer email, a full destination and a chosen option. What
//     is missing is a Problem on the checkout and an *Incomplete error on Complete.
//   - The total last shown to the buyer travels to retail.PlaceOrder as the
//     expected total, so a price that moved is retail.ErrPriceChanged and nothing
//     is charged.
//
// # Tax-inclusive markets
//
// In a market whose prices include tax, subtotal + shipping already is the total and
// the tax is the part of it that is tax. Neither protocol has a total type for
// "included", and a platform that sums the entries it is given must still reach the
// total, so the tax is never added: UCP states it outside the sum as the custom
// total "tax_included" (display text "Includes tax"), ACP, whose total types are
// closed, states none. A market that adds tax states it as the protocols' own "tax"
// total, in the sum.
//
// # What was shown is what is paid
//
// A basket remembers the total the agent was last shown, and Complete refuses
// (retail.ErrPriceChanged) to charge any other. Only a response that goes to the agent
// records it: Open, Change and Read do; Peek, which a server uses for its own state
// checks, never does.
//
// # A pending completion moves on its own key
//
// Completing claims the basket under the protocol's idempotency key and keeps only a
// digest of the payment, never the token or the billing address. A completion whose
// outcome was lost (the processor did not answer, the process died after the charge)
// leaves the basket Pending, and it moves only when the same key is sent again with
// the same payment: the retail core then resumes the same order and charges nothing
// twice. Another key is ErrConflict (ErrCompleting), another payment under the same
// key is ErrConflict. A sweep that finishes pending baskets by itself would need a
// token-free resume in the retail core; none exists, and none is built here.
//
// # Completing is keyed
//
// Complete takes the protocol's idempotency key. One key is one completion: a
// repeat answers the same checkout, never a second order, and a second key while
// the first is under way or after it paid is ErrConflict. A completion the
// processor refused leaves the basket usable; the next key is a new attempt with
// its own order key.
package basket

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"hanzo.ai/commerce/checkout/retail"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/retailsession"
)

// Sentinel errors. Refusals of the retail core are its own sentinels (retail.Err*),
// returned wrapped.
var (
	// ErrNotFound is a basket this seller does not hold for this holder.
	ErrNotFound = errors.New("basket: checkout not found")
	// ErrConflict is a change or completion the basket's state does not allow.
	ErrConflict = errors.New("basket: conflict")
	// ErrCompleting is a conflict because a completion of the checkout under another
	// key is under way (it wraps ErrConflict too).
	ErrCompleting = errors.New("basket: a completion of this checkout is under way")
	// ErrNeedsDestination is a basket opened or changed with no destination
	// country: the country picks the market, and the market the currency.
	ErrNeedsDestination = errors.New("basket: a destination country is required")
	// ErrCurrency is a basket whose market settles in another currency than the
	// protocol request stated (Draft.Currency).
	ErrCurrency = errors.New("basket: the market settles in another currency")
	// ErrInvalid is a malformed request.
	ErrInvalid = errors.New("basket: invalid request")
)

// Problem is something that stops a basket being completed, or that the last
// change could not honour.
type Problem struct {
	// Code is one of the Problem* codes.
	Code string
	// Path names the request member at fault, in the protocol-neutral spelling
	// "buyer.email", "destination.line1", "shipping_option".
	Path    string
	Message string
}

// Problem codes.
const (
	ProblemBuyerEmail  = "buyer_email_missing"
	ProblemDestination = "destination_incomplete"
	ProblemOption      = "shipping_option_missing"
)

// Incomplete is returned by Complete when the basket lacks what an order needs.
type Incomplete struct{ Problems []Problem }

func (e *Incomplete) Error() string {
	if len(e.Problems) == 0 {
		return "basket: incomplete"
	}
	return "basket: incomplete: " + e.Problems[0].Message
}

// Buyer is the guest an order is for.
type Buyer struct {
	Email string `json:"email,omitempty"`
	Name  string `json:"name,omitempty"`
	Phone string `json:"phone,omitempty"`
}

// Draft is what a protocol request states. A nil member leaves what the basket
// holds; Lines, when non-nil, replace the basket's lines.
type Draft struct {
	Lines       []retail.Line
	Buyer       *Buyer
	Destination *retail.Address
	// OptionID is the chosen shipping option; a pointer to "" clears the choice.
	OptionID *string
	// Currency, when set, is the ISO 4217 currency the protocol request stated. The
	// market the destination picks must settle in it, or the basket is refused with
	// ErrCurrency before anything is stored.
	Currency string
}

// Payment is what an agent pays with.
type Payment struct {
	// Host is the canonical host this seller was verified at, the merchant a mandate
	// must name. The protocol layer sets it from the host it resolved the seller by.
	Host string
	// UserID is the authenticated customer paying: a principal the host's identity
	// boundary validated. Empty is a guest, who is recorded as a customer by email.
	UserID string
	// Mandate is what the credential is bound to, when the protocol carries one
	// (see Mandate); it is checked before anything is charged.
	Mandate *Mandate
	// Token is the processor's own payment-source token (a shared payment token).
	Token string
	// Billing is the billing address, when the protocol carried one.
	Billing *retail.Address
	// Buyer, when set, replaces the buyer before the order is placed.
	Buyer *Buyer
}

// Totals are a basket's amounts in minor units of its currency.
//
//	Subtotal - Discount + Shipping (+ Tax when the market adds it) = Total
//
// In a tax-inclusive market Tax is the part of the prices that is tax and is not
// added again.
type Totals struct {
	Subtotal, Discount, Shipping, Tax, Total int64
	TaxInclusive                             bool
}

// Checkout is a basket as the protocol layer reads it.
type Checkout struct {
	ID     string
	Status string // a retailsession status
	Seller string

	Buyer       Buyer
	Destination retail.Address
	// OptionID is the chosen shipping option, empty until one is chosen.
	OptionID string

	Currency string // ISO 4217, upper case
	Country  string
	Lines    []retail.QuoteLine
	// Shipping is the chosen option, zero until one is.
	Shipping retail.QuoteShipping
	Totals   Totals
	// Options are the shipping options that serve the destination, cheapest
	// first. They are listed while the basket is open.
	Options []retail.QuoteShipping

	Problems []Problem
	// Failure is why the last completion was refused, a retail sentinel's text.
	Failure string

	// OrderID and Order are set once the basket is paid.
	OrderID string
	Order   *retail.Order
}

// cartDoc is the basket document kept on the session.
type cartDoc struct {
	Lines  []retail.Line  `json:"lines"`
	Buyer  Buyer          `json:"buyer"`
	Dest   retail.Address `json:"dest"`
	Option string         `json:"option,omitempty"`
	// Shown is the total the buyer was last shown.
	Shown    int64  `json:"shown"`
	Currency string `json:"currency,omitempty"`
}

// Desk opens, changes, reads, completes and cancels baskets.
type Desk struct {
	// Retail returns the order core for a seller, holding the seller's own payment
	// processor. Money moves through it and nowhere else.
	Retail func(ctx context.Context, seller *organization.Organization) (*retail.Service, error)
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

func (d *Desk) service(ctx context.Context, seller *organization.Organization) (*retail.Service, *datastore.Datastore, error) {
	if seller == nil || strings.TrimSpace(seller.Name) == "" {
		return nil, nil, fmt.Errorf("%w: a seller is required", ErrInvalid)
	}
	if d.Retail == nil {
		return nil, nil, errors.New("basket: Desk.Retail is required")
	}
	svc, err := d.Retail(ctx, seller)
	if err != nil {
		return nil, nil, err
	}
	if svc == nil {
		return nil, nil, errors.New("basket: Desk.Retail returned no service")
	}
	return svc, datastore.NewNamespaced(seller.Namespaced(ctx)), nil
}

func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "rs_" + hex.EncodeToString(b[:]), nil
}

func sameCurrency(stated, market string) error {
	if stated != "" && !strings.EqualFold(stated, market) {
		return fmt.Errorf("%w: %s, not %s", ErrCurrency, strings.ToUpper(market), strings.ToUpper(stated))
	}
	return nil
}

func apply(c *cartDoc, d Draft) {
	if d.Lines != nil {
		c.Lines = append([]retail.Line(nil), d.Lines...)
	}
	if d.Buyer != nil {
		c.Buyer = *d.Buyer
	}
	if d.Destination != nil {
		c.Dest = *d.Destination
	}
	if d.OptionID != nil {
		c.Option = strings.TrimSpace(*d.OptionID)
	}
}

func decodeCart(s *retailsession.Session) (*cartDoc, error) {
	c := new(cartDoc)
	if err := json.Unmarshal([]byte(s.Cart), c); err != nil {
		return nil, fmt.Errorf("basket: checkout %s: unreadable basket: %w", s.Id(), err)
	}
	return c, nil
}

func encodeCart(c *cartDoc) (string, error) {
	b, err := json.Marshal(c)
	return string(b), err
}

// Open starts a basket. It prices the basket first, so a variant that does not
// exist, a destination no market sells to or stock that cannot cover it is
// refused before anything is stored.
func (d *Desk) Open(ctx context.Context, seller *organization.Organization, holder string, in Draft) (*Checkout, error) {
	svc, db, err := d.service(ctx, seller)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(holder) == "" {
		return nil, fmt.Errorf("%w: a holder is required", ErrInvalid)
	}
	if len(in.Lines) == 0 {
		return nil, fmt.Errorf("%w: no lines", ErrInvalid)
	}
	cart := new(cartDoc)
	apply(cart, in)
	co, err := d.price(ctx, svc, seller, cart)
	if err != nil {
		return nil, err
	}
	if err := sameCurrency(in.Currency, co.Currency); err != nil {
		return nil, err
	}
	cart.Shown, cart.Currency = co.Totals.Total, co.Currency
	doc, err := encodeCart(cart)
	if err != nil {
		return nil, err
	}
	id, err := newID()
	if err != nil {
		return nil, err
	}
	s := &retailsession.Session{Holder: holder, Status: retailsession.Open, Cart: doc}
	ok, err := retailsession.Create(db, id, s)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("basket: a new checkout id was already taken")
	}
	co.ID, co.Status, co.Seller = id, retailsession.Open, seller.Name
	return co, nil
}

// load reads a session the holder owns.
func (d *Desk) load(db *datastore.Datastore, holder, id string) (*retailsession.Session, error) {
	s, found, err := retailsession.Get(db, id)
	if err != nil {
		return nil, err
	}
	if !found || s.Holder != holder || holder == "" {
		return nil, ErrNotFound
	}
	return s, nil
}

// Peek answers where a basket stands, priced now, and writes nothing. It is what a
// server's own checks read: only a response that reaches the agent may record what
// the agent was shown (Read, Open, Change).
func (d *Desk) Peek(ctx context.Context, seller *organization.Organization, holder, id string) (*Checkout, error) {
	svc, db, err := d.service(ctx, seller)
	if err != nil {
		return nil, err
	}
	s, err := d.load(db, holder, id)
	if err != nil {
		return nil, err
	}
	return d.view(ctx, svc, seller, s)
}

// Read answers where a basket stands, priced now, for a response that goes to the
// agent. A basket still open remembers the total it showed, which is what Complete
// holds the order to; call Peek for a read the agent does not see.
func (d *Desk) Read(ctx context.Context, seller *organization.Organization, holder, id string) (*Checkout, error) {
	co, err := d.Peek(ctx, seller, holder, id)
	if err != nil {
		return nil, err
	}
	if co.Status == retailsession.Open || co.Status == retailsession.Failed {
		_, db, err := d.service(ctx, seller)
		if err != nil {
			return nil, err
		}
		if _, err := d.show(db, id, co); err != nil {
			return nil, err
		}
	}
	return co, nil
}

// show records the total a buyer is being shown, while the basket can still be paid.
func (d *Desk) show(db *datastore.Datastore, id string, co *Checkout) (bool, error) {
	var bad error
	_, changed, err := retailsession.Change(db, id, func(s *retailsession.Session) bool {
		if s.Status != retailsession.Open && s.Status != retailsession.Failed {
			return false
		}
		cart, err := decodeCart(s)
		if err != nil {
			bad = err
			return false
		}
		if cart.Shown == co.Totals.Total && cart.Currency == co.Currency {
			return false
		}
		cart.Shown, cart.Currency = co.Totals.Total, co.Currency
		doc, err := encodeCart(cart)
		if err != nil {
			bad = err
			return false
		}
		s.Cart = doc
		return true
	})
	if bad != nil {
		return false, bad
	}
	return changed, err
}

// Change replaces what the draft states in an open basket. The changed basket is
// priced before it is stored: a refusal (an unknown variant, no stock, a market no
// region lists) leaves the basket as it was and is returned.
func (d *Desk) Change(ctx context.Context, seller *organization.Organization, holder, id string, in Draft) (*Checkout, error) {
	svc, db, err := d.service(ctx, seller)
	if err != nil {
		return nil, err
	}
	s, err := d.load(db, holder, id)
	if err != nil {
		return nil, err
	}
	if s.Status != retailsession.Open && s.Status != retailsession.Failed {
		return nil, fmt.Errorf("%w: the checkout is %s and cannot be changed", ErrConflict, s.Status)
	}
	var co *Checkout
	var failed error
	_, changed, err := retailsession.Change(db, id, func(cur *retailsession.Session) bool {
		if cur.Status != retailsession.Open && cur.Status != retailsession.Failed {
			failed = fmt.Errorf("%w: the checkout is %s and cannot be changed", ErrConflict, cur.Status)
			return false
		}
		cart, err := decodeCart(cur)
		if err != nil {
			failed = err
			return false
		}
		apply(cart, in)
		if len(cart.Lines) == 0 {
			failed = fmt.Errorf("%w: no lines", ErrInvalid)
			return false
		}
		priced, err := d.price(ctx, svc, seller, cart)
		if err != nil {
			failed = err
			return false
		}
		if err := sameCurrency(in.Currency, priced.Currency); err != nil {
			failed = err
			return false
		}
		cart.Shown, cart.Currency = priced.Totals.Total, priced.Currency
		doc, err := encodeCart(cart)
		if err != nil {
			failed = err
			return false
		}
		cur.Cart, cur.Status, cur.Failure = doc, retailsession.Open, ""
		co = priced
		return true
	})
	switch {
	case failed != nil:
		return nil, failed
	case err != nil:
		return nil, err
	case !changed || co == nil:
		return nil, errors.New("basket: the change was not stored")
	}
	co.ID, co.Status, co.Seller = id, retailsession.Open, seller.Name
	return co, nil
}

// Cancel abandons a basket that is open or whose payment was refused.
func (d *Desk) Cancel(ctx context.Context, seller *organization.Organization, holder, id string) (*Checkout, error) {
	svc, db, err := d.service(ctx, seller)
	if err != nil {
		return nil, err
	}
	s, err := d.load(db, holder, id)
	if err != nil {
		return nil, err
	}
	cur, changed, err := retailsession.Change(db, id, func(x *retailsession.Session) bool {
		if x.Status != retailsession.Open && x.Status != retailsession.Failed {
			return false
		}
		x.Status, x.Failure = retailsession.Canceled, ""
		return true
	})
	if err != nil {
		return nil, err
	}
	if !changed {
		st := s.Status
		if cur != nil {
			st = cur.Status
		}
		return nil, fmt.Errorf("%w: the checkout is %s and cannot be canceled", ErrConflict, st)
	}
	return d.view(ctx, svc, seller, cur)
}
