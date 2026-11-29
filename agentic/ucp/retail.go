// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package ucp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hanzoai/commerce/agentic/basket"
	"github.com/hanzoai/commerce/agentic/seller"
	"github.com/hanzoai/commerce/checkout/retail"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/retailsession"
)

// Retail is a Backend, and an Orders, over commerce's retail order core
// (checkout/retail) for physical goods. Commerce, the plan and credit backend, is
// the other implementation of the same interfaces; a host mounts one or the other
// behind a Server.
//
// What it sells. A line's item.id is a variant id of the seller's catalog and its
// quantity is any count of whole items, several lines to a checkout. The seller's
// market, taken from the destination's country, fixes the currency (EUR and the
// like, never defaulted) and whether prices include tax; every amount is the retail
// core's: line totals, a fulfillment total for the shipping option the platform
// chose and a tax total. The destination and the option travel in the Fulfillment
// extension (dev.ucp.shopping.fulfillment): a method of type shipping with
// destinations, selected_destination_id and one group whose options are listed,
// priced, and whose selected_option_id the platform sets on update. The buyer is
// the request's buyer object: an authenticated caller's own customer, else a guest, who
// is recorded as the seller's guest customer by email (models/guestcustomer). No
// models/user account is created or linked.
// Without a Fulfillment extension a destination country may come from
// context.address_country, which prices the goods and lists the options.
//
// Totals. subtotal is the goods at list price, discount the promotions' (negative),
// fulfillment the chosen option, tax the tax, total what is charged. In a
// tax-inclusive market the prices already hold the tax, so it is not added again:
// the entry is "tax_included" (display text "Includes tax"), outside the sum.
//
// Who sells and who buys (current implementation; the buyer's identity is pending the
// CTO's decision and not settled). The seller is the store the request's host is
// verified to serve: the host the platform addressed, as the server states it
// (Config.Host, the request's own Host by default; with a Verifier it must be the
// signed @authority), resolved by the host's own Sellers from verified domain claims,
// never a header a caller wrote, never the Caller's Org, never an organization's own
// list of websites. An unknown host is a 404 and there is no default store. The buyer is a person, never
// an organization: an authenticated customer (Caller.Customer, validated by the
// host's identity boundary) or a guest identified by the buyer email and a tokenized
// payment; a guest is made the seller's customer by email and the order records
// that customer. The holder of a checkout is the seller and the customer, or for a
// guest the seller and the verified platform (Caller.Platform, else Caller.Subject);
// a request with neither is unauthorized.
//
// Payment is one instrument of the handler named by Handler, whose credential.token
// is the tokenized payment; raw card data (a number, a security code, an expiry) in the
// instrument is refused and never read. It is charged by the seller's own processor
// through retail.PlaceOrder. A shared payment token (spt_) is held to its grant on the
// seller's own processor before anything is charged (basket.Desk.TokenMandate): another
// seller's token, a revoked or expired one, another currency or one without room for
// the total is refused. A token that is not a grant is bound by the total the platform
// was shown and the processor's token alone. 3-D Secure is not run: a payment that needs
// the buyer is a recoverable payment_failed.
//
// Not served: UCP discounts, cart, catalog; pickup and other fulfillment method
// types; a payment that needs the buyer to act (continue_url).
type Retail struct {
	// Desk opens, changes and pays baskets (agentic/basket).
	Desk *basket.Desk
	// Sellers resolves the store that sells at the canonical host a request addressed.
	// It MUST resolve only DNS-verified, globally unique host claims (seller.Resolver);
	// commerce decides nothing from an organization's own data. A host no verified claim
	// names is seller.ErrUnknownHost, which the server answers 404. Nil refuses every
	// request.
	Sellers seller.Resolver
	// Handler is the id of the payment handler instance whose instruments carry
	// shared payment tokens.
	Handler string
	// Permalink returns the absolute https URL of an order on the seller's site.
	Permalink func(orderID string) string
}

// OffersPayment implements HandlerGate: false when the seller's processor is one the
// retail core does not sell through, or the seller cannot be found.
func (r *Retail) OffersPayment(ctx context.Context, who Caller) bool {
	org, err := r.seller(ctx, who)
	if err != nil {
		return false
	}
	ok, err := r.Desk.Offers(ctx, org)
	return err == nil && ok
}

var _ HandlerGate = (*Retail)(nil)

// ScopedByHost implements HostScoped.
func (*Retail) ScopedByHost() {}

// OffersAtHost implements HostGate: whether the store verified at the request's host
// can take payment through the retail core. An unknown host offers nothing.
func (r *Retail) OffersAtHost(ctx context.Context) bool {
	h := host(ctx)
	if h == "" || r.Sellers == nil {
		return false
	}
	org, err := r.Sellers(ctx, h)
	if err != nil || org == nil {
		return false
	}
	ok, err := r.Desk.Offers(ctx, org)
	return err == nil && ok
}

var (
	_ HostScoped = (*Retail)(nil)
	_ HostGate   = (*Retail)(nil)
)

// ResumesCompletion implements Resumes.
func (*Retail) ResumesCompletion() {}

var (
	_ Resumes = (*Retail)(nil)
	_ Backend = (*Retail)(nil)
	_ Orders  = (*Retail)(nil)
)

// NewRetail validates r.
func NewRetail(r Retail) (*Retail, error) {
	if r.Desk == nil || r.Sellers == nil || r.Handler == "" || r.Permalink == nil {
		return nil, errors.New("ucp: Retail needs Desk, Sellers, Handler and Permalink")
	}
	return &r, nil
}

// host is the canonical host the request addressed, as the server stated it.
func host(ctx context.Context) string { return seller.Canonical(HostOf(ctx)) }

// seller is the store the request's host is verified to serve, and the caller must be
// bound to some client: a validated customer, or for a guest the verified platform or
// the bearer principal. The host is asked of Sellers, which the mounting host supplies
// and which answers only from verified domain claims (seller.Resolver); with none
// supplied every request is refused, 404. The seller is never the Caller's Org: that is
// the agent's organization, not a store.
func (r *Retail) seller(ctx context.Context, who Caller) (*organization.Organization, error) {
	if who.Customer == "" && who.Platform == "" && who.Subject == "" {
		return nil, ErrUnauthorized
	}
	h := host(ctx)
	if h == "" || r.Sellers == nil {
		return nil, ErrUnknownSeller
	}
	o, err := r.Sellers(ctx, h)
	switch {
	case errors.Is(err, seller.ErrUnknownHost):
		return nil, ErrUnknownSeller
	case err != nil:
		return nil, err
	case o == nil:
		return nil, ErrUnknownSeller
	}
	return o, nil
}

// holder is who may read and continue a checkout: an authenticated customer of the
// seller, or for a guest the agent client that opened it (the platform whose
// signature verified, else the bearer principal) at the seller. The two guest kinds
// live in separate namespaces, so a platform URL can never be taken for a subject. The
// checkout's own 128-bit id is the capability to name it.
func holder(org *organization.Organization, who Caller) string {
	if who.Customer != "" {
		return "u\x00" + org.Name + "\x00" + who.Customer
	}
	if who.Platform != "" {
		return "g\x00p\x00" + org.Name + "\x00" + who.Platform
	}
	return "g\x00s\x00" + org.Name + "\x00" + who.Subject
}

type addressIn struct {
	ID string `json:"id"`
	Address
}

type groupIn struct {
	ID               string `json:"id"`
	SelectedOptionID string `json:"selected_option_id"`
}

// draftOf reads a request's line items, buyer, context and Fulfillment extension.
// Lines are the request's when lines is non-nil.
func draftOf(lines []LineItem, buyer *Buyer, ctx *Context, extra map[string]json.RawMessage) (basket.Draft, *Message) {
	var d basket.Draft
	if lines != nil {
		d.Lines = make([]retail.Line, 0, len(lines))
		for i, l := range lines {
			if qu := l.Item.QuantityUnit; qu != nil {
				scale := 0
				if qu.Scale != nil {
					scale = *qu.Scale
				}
				if qu.Unit != "C62" || scale != 0 {
					m := Err("quantity_unit_mismatch", Unrecoverable, fmt.Sprintf("$.line_items[%d].item.quantity_unit", i),
						"item %s is sold by the each; the quantity is a count of whole items", l.Item.ID)
					return d, &m
				}
			}
			d.Lines = append(d.Lines, retail.Line{VariantID: strings.TrimSpace(l.Item.ID), Quantity: int(l.Quantity)})
		}
	}
	if buyer != nil {
		d.Buyer = &basket.Buyer{
			Email: strings.TrimSpace(buyer.Email), Phone: buyer.PhoneNumber,
			Name: strings.TrimSpace(buyer.FirstName + " " + buyer.LastName),
		}
	}
	if ctx != nil && strings.TrimSpace(ctx.AddressCountry) != "" {
		d.Destination = &retail.Address{Country: strings.TrimSpace(ctx.AddressCountry), State: ctx.AddressRegion, PostalCode: ctx.PostalCode}
	}
	raw, ok := extra["fulfillment"]
	if !ok {
		return d, nil
	}
	var f struct {
		Methods []struct {
			Type                  string      `json:"type"`
			SelectedDestinationID string      `json:"selected_destination_id"`
			Destinations          []addressIn `json:"destinations"`
			Groups                []groupIn   `json:"groups"`
		} `json:"methods"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		m := Err("invalid", Recoverable, "$.fulfillment", "the fulfillment extension is not valid: %v", err)
		return d, &m
	}
	if len(f.Methods) > 1 {
		m := Err("fulfillment_unsupported", Unrecoverable, "$.fulfillment.methods", "a checkout ships by one method")
		return d, &m
	}
	for _, mt := range f.Methods {
		if mt.Type != "" && mt.Type != "shipping" {
			m := Err("fulfillment_unsupported", Unrecoverable, "$.fulfillment.methods[0].type", "only shipping is offered")
			return d, &m
		}
		var dest *addressIn
		for i := range mt.Destinations {
			if mt.SelectedDestinationID == mt.Destinations[i].ID || (mt.SelectedDestinationID == "" && len(mt.Destinations) == 1) {
				dest = &mt.Destinations[i]
			}
		}
		if dest != nil {
			a := retail.Address{
				Name:  strings.TrimSpace(dest.FirstName + " " + dest.LastName),
				Line1: dest.StreetAddress, Line2: dest.ExtendedAddress, City: dest.AddressLocality,
				State: dest.AddressRegion, PostalCode: dest.PostalCode, Country: dest.AddressCountry,
			}
			if a.Name == "" && d.Buyer != nil {
				a.Name = d.Buyer.Name
			}
			d.Destination = &a
		}
		if len(mt.Groups) > 1 {
			m := Err("fulfillment_unsupported", Unrecoverable, "$.fulfillment.methods[0].groups", "a checkout ships in one package")
			return d, &m
		}
		for _, g := range mt.Groups {
			opt := g.SelectedOptionID
			d.OptionID = &opt
		}
	}
	return d, nil
}

// refusal states a basket or retail refusal as the Refusal a Backend returns, with
// current, when set, the checkout the message is about.
func (r *Retail) refusal(err error, current *Checkout) error {
	msg := func(code, sev, path string) error {
		return &Refusal{Current: current, Messages: []Message{Err(code, sev, path, "%s", err.Error())}}
	}
	var inc *basket.Incomplete
	switch {
	case errors.Is(err, basket.ErrNotFound):
		return ErrNotFound
	case errors.As(err, &inc):
		return &Refusal{Current: current, Messages: problemMessages(inc.Problems)}
	case errors.Is(err, basket.ErrNeedsDestination):
		return msg("missing", Recoverable, "$.fulfillment.methods[0].destinations")
	case errors.Is(err, basket.ErrCompleting):
		return msg("in_progress", Recoverable, "")
	case errors.Is(err, basket.ErrConflict):
		return msg("not_modifiable", Unrecoverable, "")
	case errors.Is(err, basket.ErrInvalid), errors.Is(err, retail.ErrInvalid):
		return msg("invalid", Recoverable, "")
	case errors.Is(err, retail.ErrPriceChanged):
		return msg("totals_changed", Recoverable, "$.totals")
	case errors.Is(err, retail.ErrOutOfStock):
		return msg("out_of_stock", Recoverable, "$.line_items")
	case errors.Is(err, retail.ErrVariantUnavailable), errors.Is(err, retail.ErrNoPrice), errors.Is(err, retail.ErrNotStocked):
		return msg("item_unavailable", Unrecoverable, "$.line_items")
	case errors.Is(err, retail.ErrNoMarket), errors.Is(err, retail.ErrNoCurrency), errors.Is(err, retail.ErrNoTaxRegion):
		return msg("destination_unsupported", Unrecoverable, "$.fulfillment.methods[0].destinations")
	case errors.Is(err, retail.ErrShippingUnavailable):
		return msg("fulfillment_unavailable", Recoverable, "$.fulfillment.methods[0].groups[0].selected_option_id")
	case errors.Is(err, retail.ErrProcessorNotOffered):
		return msg("payment_failed", Unrecoverable, "$.payment.instruments[0].handler_id")
	case errors.Is(err, retail.ErrPaymentDeclined), errors.Is(err, retail.ErrCaptureRefused):
		return msg("payment_failed", Recoverable, "$.payment.instruments[0]")
	case errors.Is(err, retail.ErrPaymentActionRequired):
		return &Refusal{Current: current, Messages: []Message{Err("payment_failed", Recoverable, "$.payment.instruments[0]",
			"The card's bank requires authentication that this seller cannot run for an agent.")}}
	case errors.Is(err, retail.ErrPaymentUnknown), errors.Is(err, retail.ErrInProgress):
		return &Unavailable{RetryAfter: 1}
	case errors.Is(err, retail.ErrKeyReused):
		return msg("not_modifiable", Unrecoverable, "")
	}
	return err
}

func problemMessages(ps []basket.Problem) []Message {
	var out []Message
	for _, p := range ps {
		path := "$." + p.Path
		switch {
		case p.Code == basket.ProblemBuyerEmail:
			path = "$.buyer.email"
		case p.Code == basket.ProblemOption:
			path = "$.fulfillment.methods[0].groups[0].selected_option_id"
		case p.Code == basket.ProblemDestination:
			path = "$.fulfillment.methods[0].destinations[0]." + strings.TrimPrefix(p.Path, "destination.")
		}
		out = append(out, Err("missing", Recoverable, path, "%s", p.Message))
	}
	return out
}

// Create implements Backend.
func (r *Retail) Create(ctx context.Context, who Caller, in *CreateRequest) (*Checkout, error) {
	org, err := r.seller(ctx, who)
	if err != nil {
		return nil, err
	}
	d, m := draftOf(in.LineItems, in.Buyer, in.Context, in.Extra)
	if m != nil {
		return nil, &Refusal{Messages: []Message{*m}}
	}
	co, err := r.Desk.Open(ctx, org, holder(org, who), d)
	if err != nil {
		return nil, r.refusal(err, nil)
	}
	return r.render(co), nil
}

// Read implements Backend.
func (r *Retail) Read(ctx context.Context, who Caller, id string) (*Checkout, error) {
	org, err := r.seller(ctx, who)
	if err != nil {
		return nil, err
	}
	read := r.Desk.Read
	if IsQuiet(ctx) {
		read = r.Desk.Peek
	}
	co, err := read(ctx, org, holder(org, who), id)
	if err != nil {
		return nil, r.refusal(err, nil)
	}
	return r.render(co), nil
}

// peek reads a checkout without recording it as shown: for the backend's own use.
func (r *Retail) peek(ctx context.Context, who Caller, id string) (*Checkout, error) {
	return r.Read(quiet(ctx), who, id)
}

// Update implements Backend: the request's line items replace the checkout's, and
// the buyer, the destination and the chosen option replace theirs when stated.
func (r *Retail) Update(ctx context.Context, who Caller, id string, in *UpdateRequest) (*Checkout, error) {
	org, err := r.seller(ctx, who)
	if err != nil {
		return nil, err
	}
	cur, err := r.peek(ctx, who, id)
	if err != nil {
		return nil, err
	}
	d, m := draftOf(in.LineItems, in.Buyer, in.Context, in.Extra)
	if m != nil {
		m.Severity = Recoverable
		return nil, &Refusal{Current: cur, Messages: []Message{*m}}
	}
	co, err := r.Desk.Change(ctx, org, holder(org, who), id, d)
	if err != nil {
		return nil, r.refusal(err, cur)
	}
	return r.render(co), nil
}

// Complete implements Backend.
func (r *Retail) Complete(ctx context.Context, who Caller, id, key string, in *CompleteRequest) (*Checkout, error) {
	org, err := r.seller(ctx, who)
	if err != nil {
		return nil, err
	}
	// Nothing is read before the order core: a read that recorded what it priced
	// would turn a moved price into the price the agent was shown.
	refuse := func(path, format string, args ...any) error {
		cur, err := r.peek(ctx, who, id)
		if err != nil {
			return err
		}
		if cur.Status == ReadyForComplete {
			cur.Status = Incomplete // a pending or paid checkout stays what it is
		}
		return &Refusal{Current: cur, Messages: []Message{Err("payment_failed", Recoverable, path, format, args...)}}
	}
	if in.Payment == nil || len(in.Payment.Instruments) != 1 {
		return nil, refuse("$.payment.instruments", "A checkout is paid with exactly one payment instrument")
	}
	inst := in.Payment.Instruments[0]
	if inst.HandlerID != r.Handler {
		return nil, refuse("$.payment.instruments[0].handler_id", "Payment handler %q cannot be honoured for this checkout", inst.HandlerID)
	}
	if rawCard(inst) {
		return nil, refuse("$.payment.instruments[0]", "Raw card data is never accepted; pay with a tokenized credential")
	}
	token := ""
	if inst.Credential != nil {
		token = strings.TrimSpace(inst.Credential.Token)
	}
	if token == "" {
		return nil, refuse("$.payment.instruments[0].credential", "The instrument carries no shared payment token")
	}
	pay := basket.Payment{Token: token, UserID: who.Customer, Host: host(ctx)}
	if strings.HasPrefix(pay.Token, "spt_") {
		m, err := r.Desk.TokenMandate(ctx, org, host(ctx), pay.Token)
		if err != nil {
			return nil, r.mandateRefusal(err, refuse)
		}
		pay.Mandate = m
	}
	if b := inst.BillingAddress; b != nil {
		pay.Billing = &retail.Address{
			Name: strings.TrimSpace(b.FirstName + " " + b.LastName), Line1: b.StreetAddress, Line2: b.ExtendedAddress,
			City: b.AddressLocality, State: b.AddressRegion, PostalCode: b.PostalCode, Country: b.AddressCountry,
		}
	}
	co, err := r.Desk.Complete(ctx, org, holder(org, who), id, key, pay)
	var me *basket.MandateError
	if errors.As(err, &me) {
		return nil, r.mandateRefusal(err, refuse)
	}
	if err != nil {
		var current *Checkout
		if co != nil {
			current = r.render(co)
			if current.Status != Completed && current.Status != CompleteInProgress {
				current.Status = Incomplete
			}
		}
		return nil, r.refusal(err, current)
	}
	return r.render(co), nil
}

// Cancel implements Backend.
func (r *Retail) Cancel(ctx context.Context, who Caller, id string) (*Checkout, error) {
	org, err := r.seller(ctx, who)
	if err != nil {
		return nil, err
	}
	cur, err := r.peek(ctx, who, id)
	if err != nil {
		return nil, err
	}
	co, err := r.Desk.Cancel(ctx, org, holder(org, who), id)
	if err != nil {
		if errors.Is(err, basket.ErrConflict) {
			return nil, &Refusal{Current: cur, Messages: []Message{Err("not_cancelable", Recoverable, "", "%s", err.Error())}}
		}
		return nil, r.refusal(err, cur)
	}
	return r.render(co), nil
}

func total(typ, text string, amount int64) Total {
	return Total{Type: typ, DisplayText: text, Amount: amount}
}

// totalsOf states a basket's totals; shipped says a shipping option is chosen. In a tax-inclusive market tax is a total
// outside the sum.
func totalsOf(t basket.Totals, shipped bool) []Total {
	out := []Total{{Type: "subtotal", Amount: t.Subtotal}}
	if t.Discount > 0 {
		out = append(out, Total{Type: "discount", Amount: -t.Discount})
	}
	if shipped {
		out = append(out, Total{Type: "fulfillment", Amount: t.Shipping})
	}
	if t.TaxInclusive {
		out = append(out, total("tax_included", "Includes tax", t.Tax))
	} else {
		out = append(out, Total{Type: "tax", Amount: t.Tax})
	}
	return append(out, Total{Type: "total", Amount: t.Total})
}

func lineTotals(l retail.QuoteLine, inclusive bool) []Total {
	out := []Total{{Type: "subtotal", Amount: l.ListCents}}
	if l.DiscountCents > 0 {
		out = append(out, Total{Type: "discount", Amount: -l.DiscountCents})
	}
	if !inclusive {
		out = append(out, Total{Type: "tax", Amount: l.TaxCents})
	}
	return append(out, Total{Type: "total", Amount: l.TotalCents})
}

func itemOf(l retail.QuoteLine) Item {
	price := l.UnitCents
	return Item{ID: l.VariantID, Title: l.Title, Price: &price}
}

// render states a basket as a UCP checkout (without the envelope).
func (r *Retail) render(co *basket.Checkout) *Checkout {
	out := &Checkout{ID: co.ID, Currency: co.Currency, Totals: totalsOf(co.Totals, co.OptionID != "")}
	for _, l := range co.Lines {
		out.LineItems = append(out.LineItems, LineItem{
			ID: l.LineID, Item: itemOf(l), Quantity: int64(l.Quantity), Totals: lineTotals(l, co.Totals.TaxInclusive),
		})
	}
	if b := co.Buyer; b.Email != "" || b.Name != "" || b.Phone != "" {
		first, last, _ := strings.Cut(b.Name, " ")
		out.Buyer = &Buyer{Email: b.Email, PhoneNumber: b.Phone, FirstName: first, LastName: last}
	}
	out.Extra = map[string]json.RawMessage{"fulfillment": r.fulfilment(co)}
	switch co.Status {
	case retailsession.Complete:
		out.Status = Completed
		out.Order = &OrderRef{ID: co.OrderID, PermalinkURL: r.Permalink(co.OrderID)}
	case retailsession.Canceled:
		out.Status = Canceled
	case retailsession.Pending:
		out.Status = CompleteInProgress
	default:
		out.Status = ReadyForComplete
		if len(co.Problems) > 0 {
			out.Status = Incomplete
			out.Messages = problemMessages(co.Problems)
		}
		if co.Status == retailsession.Failed {
			out.Status = Incomplete
			out.Messages = append(out.Messages, Err("payment_failed", Recoverable, "$.payment.instruments[0]",
				"The last payment was refused (%s); update the checkout and pay again.", co.Failure))
		}
	}
	return out
}

// fulfilment is the Fulfillment extension of a checkout: one shipping method to the
// destination, one package, the options that serve it, the chosen one selected.
func (r *Retail) fulfilment(co *basket.Checkout) json.RawMessage {
	type option struct {
		ID     string  `json:"id"`
		Title  string  `json:"title"`
		Totals []Total `json:"totals"`
	}
	opts := []option{}
	for _, o := range co.Options {
		opts = append(opts, option{ID: o.OptionID, Title: o.Name, Totals: []Total{{Type: "total", Amount: o.PriceCents}}})
	}
	var ids []string
	for _, l := range co.Lines {
		ids = append(ids, l.LineID)
	}
	d := co.Destination
	first, last, _ := strings.Cut(d.Name, " ")
	dest := map[string]any{"type": "shipping_address", "id": "dest_1", "address_country": d.Country}
	for k, v := range map[string]string{
		"street_address": d.Line1, "extended_address": d.Line2, "address_locality": d.City, "address_region": d.State,
		"postal_code": d.PostalCode, "first_name": first, "last_name": last,
	} {
		if v != "" {
			dest[k] = v
		}
	}
	group := map[string]any{"id": "package_1", "line_item_ids": ids, "options": opts}
	if co.OptionID != "" {
		group["selected_option_id"] = co.OptionID
	}
	b, _ := json.Marshal(map[string]any{"methods": []any{map[string]any{
		"id": "shipping_1", "type": "shipping", "line_item_ids": ids,
		"selected_destination_id": "dest_1", "destinations": []any{dest}, "groups": []any{group},
	}}})
	return b
}

// Order implements Orders: the order a completed checkout placed, with what has
// shipped (events) and what has been refunded (adjustments).
func (r *Retail) Order(ctx context.Context, who Caller, id string) (*Order, error) {
	org, err := r.seller(ctx, who)
	if err != nil {
		return nil, err
	}
	p, err := r.Desk.Order(ctx, org, holder(org, who), id)
	if err != nil {
		if errors.Is(err, basket.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return r.orderOf(p), nil
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func (r *Retail) orderOf(p *basket.Placed) *Order {
	o := p.Order
	out := &Order{
		ID: o.ID, CheckoutID: p.CheckoutID, PermalinkURL: r.Permalink(o.ID), Currency: o.Currency,
		LineItems: []OrderLine{}, Adjustments: []Adjustment{},
	}
	if o.Number > 0 {
		out.Label = "#" + strconv.Itoa(o.Number)
	}
	var all []LineQty
	for _, l := range o.Lines {
		q := int64(l.Quantity)
		oq := OrderQuantity{Original: &q, Total: q, Fulfilled: int64(l.Fulfilled)}
		out.LineItems = append(out.LineItems, OrderLine{
			ID: l.LineID, Item: itemOf(l.QuoteLine), Quantity: oq, Totals: lineTotals(l.QuoteLine, o.TaxInclusive), Status: oq.Status(),
		})
		all = append(all, LineQty{ID: l.LineID, Quantity: q})
	}
	a := o.ShippingAddress
	first, last, _ := strings.Cut(a.Name, " ")
	out.Fulfillment = OrderFulfilment{Expectations: []Expectation{{
		ID: "exp_1", LineItems: all, MethodType: "shipping", Description: o.Shipping.Name,
		Destination: Address{
			StreetAddress: a.Line1, ExtendedAddress: a.Line2, AddressLocality: a.City, AddressRegion: a.State,
			PostalCode: a.PostalCode, AddressCountry: a.Country, FirstName: first, LastName: last,
		},
	}}}
	for _, f := range o.Fulfilments {
		ev := Event{ID: "ful_" + f.Key, OccurredAt: stamp(f.CreatedAt), Type: "shipped", TrackingNumber: f.TrackingNumber, Carrier: f.Carrier, LineItems: []LineQty{}}
		for _, it := range f.Items {
			ev.LineItems = append(ev.LineItems, LineQty{ID: it.LineID, Quantity: int64(it.Quantity)})
		}
		out.Fulfillment.Events = append(out.Fulfillment.Events, ev)
	}
	for _, rf := range o.Refunds {
		st := map[string]string{"succeeded": "completed", "pending": "pending", "failed": "failed"}[rf.Status]
		if st == "" {
			st = rf.Status
		}
		out.Adjustments = append(out.Adjustments, Adjustment{
			ID: rf.ID, Type: "refund", OccurredAt: stamp(rf.CreatedAt), Status: st,
			Totals: []Total{{Type: "total", Amount: -rf.Cents}}, Description: rf.Reason,
		})
	}
	out.Totals = totalsOf(basket.Totals{
		Subtotal: o.SubtotalCents, Discount: o.DiscountCents, Shipping: o.ShippingCents, Tax: o.TaxCents, Total: o.TotalCents, TaxInclusive: o.TaxInclusive,
	}, true)
	return out
}

// rawCardKeys are members whose presence in an instrument or its credential means
// raw card data, which is never accepted.
var rawCardKeys = []string{"number", "card_number", "cardnumber", "pan", "cvc", "cvv", "cvv2", "cid", "security_code", "expiry", "expiration", "exp_month", "exp_year", "expiry_month", "expiry_year"}

// rawCard reports whether an instrument carries raw card data.
func rawCard(in Instrument) bool {
	for _, m := range []map[string]json.RawMessage{in.Extra, credExtra(in)} {
		for k := range m {
			if slices.Contains(rawCardKeys, strings.ToLower(k)) {
				return true
			}
		}
	}
	return false
}

func credExtra(in Instrument) map[string]json.RawMessage {
	if in.Credential == nil {
		return nil
	}
	return in.Credential.Extra
}

// mandateRefusal states a payment mandate the checkout does not satisfy as the
// checkout's own refusal, charging nothing: a changed total or items are
// totals_changed, everything else payment_failed.
func (r *Retail) mandateRefusal(err error, refuse func(path, format string, args ...any) error) error {
	var me *basket.MandateError
	if !errors.As(err, &me) {
		return r.refusal(err, nil) // a grant that could not be read is retryable, not a refusal of the mandate
	}
	if me.Code == basket.MandateAmount || me.Code == basket.MandateItems {
		cur := refuse("$.payment.instruments[0]", "%s", me.Message)
		var ref *Refusal
		if errors.As(cur, &ref) && len(ref.Messages) == 1 {
			ref.Messages[0].Code, ref.Messages[0].Path = "totals_changed", "$.totals"
		}
		return cur
	}
	return refuse("$.payment.instruments[0].credential", "%s (%s)", me.Message, me.Code)
}
