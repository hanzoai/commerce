// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package acp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hanzoai/commerce/agentic/basket"
	"github.com/hanzoai/commerce/agentic/seller"
	"github.com/hanzoai/commerce/checkout/retail"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/retailsession"
)

// Retail is the Backend over commerce's retail order core (checkout/retail), for
// physical goods; Commerce, the plan and credit backend, is the other. It is a
// Cart, a Markets and a Placed: the Service hands it whole requests.
//
// What it sells. An item id is a variant id of the seller's catalog. A line's
// quantity is the item's quantity (the discount examples of the spec send it; the
// released schema does not define it, so a seller of single items refuses it); an
// item named twice is one line of both counts. Several lines make a checkout. The
// destination, fulfillment_details.address, picks the seller's market, and the
// market fixes the currency (EUR and the like, never defaulted: a request that
// states another currency is refused, unsupported) and whether prices include tax.
// Shipping is a fulfillment option the seller lists, priced, for the destination;
// the agent chooses one with selected_fulfillment_options and until it does the
// session is not_ready_for_payment, with the totals of the goods alone.
//
// Totals follow the spec's own arithmetic: items_base_amount (list prices),
// items_discount, subtotal, fulfillment, tax, total, with total the sum. In a
// tax-inclusive market the prices already hold the tax and no tax total is added.
//
// A paid session carries the order (confirmed, processing or shipped, by what has
// shipped), and Order states it with its fulfillments and its refunds as
// adjustments; the host announces a change with Service.OrderEvent after it ships
// or refunds through checkout/retail.
//
// Who sells and who buys (current implementation; the buyer's identity is pending the
// CTO's decision and not settled). The seller is the store the request's host is
// verified to serve: the host the agent addressed, as the Service states it
// (Config.Host, the request's own Host by default), resolved by the host's own Sellers
// from verified domain claims, never a header a caller wrote, never the Caller's Org,
// never an organization's own list of websites. An unknown host is a 404 and there is
// no default store. The buyer is a person, never an
// organization: an authenticated customer (Caller.Customer, validated by the host's
// identity boundary) or a guest identified by the buyer email and a tokenized
// payment; a guest is made the seller's customer by email and the order records that
// customer. The holder of a session is the seller and the customer, or for a guest the
// seller and the bearer's client (Caller.Subject); the session's 128-bit id names it.
//
// Payment is a Stripe card instrument whose credential is a shared payment token (spt_),
// never raw card data, charged by the seller's own processor through retail.PlaceOrder.
// The token is held to its grant on the seller's own processor before anything is
// charged (basket.Desk.TokenMandate): another seller's token, a revoked or expired one,
// another currency or one without room for the total is refused, as the billing path
// refuses them. 3-D Secure is not run: a bank that asks is
// intervention_required.
//
// Not served: discount codes (a code earns the discount_code_invalid warning),
// fulfillment_groups, pickup and other fulfillment types, gift wrap, tips.
type Retail struct {
	// Desk opens, changes and pays baskets (agentic/basket).
	Desk *basket.Desk
	// Sellers resolves the store that sells at the canonical host a request addressed.
	// It MUST resolve only DNS-verified, globally unique host claims (seller.Resolver);
	// commerce decides nothing from an organization's own data. A host no verified claim
	// names is seller.ErrUnknownHost, answered 404. Nil refuses every request.
	Sellers seller.Resolver
	// Markets are the lowercase ISO 4217 codes the seller settles in, which the
	// discovery document lists.
	Markets []string
}

var (
	_ Cart    = (*Retail)(nil)
	_ Markets = (*Retail)(nil)
	_ Placed  = (*Retail)(nil)
)

// NewRetail validates r.
func NewRetail(r Retail) (*Retail, error) {
	if r.Desk == nil || r.Sellers == nil || len(r.Markets) == 0 {
		return nil, errors.New("acp: Retail needs Desk, Sellers and Markets")
	}
	return &r, nil
}

// Currency implements Backend. A retail seller has no one currency; Currencies
// lists them and every session states its market's.
func (*Retail) Currency() string { return "" }

// Currencies implements Markets.
func (r *Retail) Currencies() []string { return r.Markets }

// host is the canonical host the request addressed, as the Service stated it.
func host(ctx context.Context) string { return seller.Canonical(HostOf(ctx)) }

// seller is the store the request's host is verified to serve, for a caller bound to a
// customer or a client. The host is asked of Sellers, which the mounting host supplies
// and which answers only from verified domain claims (seller.Resolver); with none
// supplied every request is refused, 404. The seller is never the Caller's Org: that is
// the agent's organization.
func (r *Retail) seller(ctx context.Context, who Caller) (*organization.Organization, error) {
	if who.Customer == "" && who.Subject == "" {
		return nil, unauthorized("The bearer token names no buyer.")
	}
	h := host(ctx)
	if h == "" || r.Sellers == nil {
		return nil, NotFound("No store is served at this host.")
	}
	o, err := r.Sellers(ctx, h)
	switch {
	case errors.Is(err, seller.ErrUnknownHost):
		return nil, NotFound("No store is served at this host.")
	case err != nil:
		return nil, err
	case o == nil:
		return nil, NotFound("No store is served at this host.")
	}
	return o, nil
}

// holder is who may read and continue a checkout: an authenticated customer of the
// seller, or for a guest the agent client that opened it at the seller. The session's
// own 128-bit id is the capability to name it.
func holder(org *organization.Organization, who Caller) string {
	if who.Customer != "" {
		return "u\x00" + org.Name + "\x00" + who.Customer
	}
	return "g\x00s\x00" + org.Name + "\x00" + who.Subject
}

// Open implements Backend for a single item; the Service opens a Cart through OpenCart.
func (r *Retail) Open(ctx context.Context, who Caller, item string) (*Checkout, error) {
	return r.OpenCart(ctx, who, &CreateRequest{LineItems: []Item{{ID: item}}})
}

// Change implements Backend for a single item.
func (r *Retail) Change(ctx context.Context, who Caller, id, item string) (*Checkout, error) {
	return r.ChangeCart(ctx, who, id, &UpdateRequest{LineItems: []Item{{ID: item}}})
}

// OpenCart implements Cart.
func (r *Retail) OpenCart(ctx context.Context, who Caller, req *CreateRequest) (*Checkout, error) {
	org, err := r.seller(ctx, who)
	if err != nil {
		return nil, err
	}
	if len(req.FulfillmentGroups) > 0 {
		return nil, Unsupported("$.fulfillment_groups", "This seller ships in one package.")
	}
	d := draftOf(req.LineItems, req.Buyer, req.FulfillmentDetails)
	d.Currency = req.Currency
	co, err := r.Desk.Open(ctx, org, holder(org, who), d)
	if err != nil {
		return nil, r.fault(err)
	}
	return r.checkout(co), nil
}

// ChangeCart implements Cart.
func (r *Retail) ChangeCart(ctx context.Context, who Caller, id string, req *UpdateRequest) (*Checkout, error) {
	org, err := r.seller(ctx, who)
	if err != nil {
		return nil, err
	}
	if len(req.FulfillmentGroups) > 0 {
		return nil, Unsupported("$.fulfillment_groups", "This seller ships in one package.")
	}
	cur, err := r.Desk.Peek(ctx, org, holder(org, who), id)
	if err != nil {
		return nil, r.fault(err)
	}
	d := draftOf(req.LineItems, req.Buyer, req.FulfillmentDetails)
	d.Currency = cur.Currency
	var chosen string
	for i, s := range req.SelectedFulfillmentOptions {
		if s.Type != "" && s.Type != "shipping" {
			return nil, Unsupported(fmt.Sprintf("$.selected_fulfillment_options[%d].type", i), "Only shipping is offered.")
		}
		if i > 0 && s.OptionID != chosen {
			return nil, Unsupported("$.selected_fulfillment_options", "This seller ships in one package, by one option.")
		}
		chosen = s.OptionID
		d.OptionID = &chosen
	}
	co, err := r.Desk.Change(ctx, org, holder(org, who), id, d)
	if err != nil {
		return nil, r.fault(err)
	}
	return r.checkout(co), nil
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
		return nil, r.fault(err)
	}
	return r.checkout(co), nil
}

// Pay implements Backend.
func (r *Retail) Pay(ctx context.Context, who Caller, id, key string, pay Charge) (*Checkout, error) {
	switch {
	case pay.Handler.PSP != "stripe":
		return nil, Unsupported("$.payment_data.handler_id", "Only Stripe payment handlers are accepted.")
	case pay.Instrument != "card":
		return nil, Unsupported("$.payment_data.instrument.type", "Only card instruments are accepted.")
	case pay.Credential != "spt":
		return nil, Unsupported("$.payment_data.instrument.credential.type", "Only shared payment tokens (spt) are accepted.")
	case !strings.HasPrefix(pay.Token, "spt_"):
		return nil, Unsupported("$.payment_data.instrument.credential.token", "Only Stripe shared payment tokens (spt_...) are accepted.")
	}
	org, err := r.seller(ctx, who)
	if err != nil {
		return nil, err
	}
	if ok, err := r.Desk.Offers(ctx, org); err != nil || !ok {
		return nil, Unsupported("$.payment_data.handler_id", "This seller does not accept this payment method.")
	}
	p := basket.Payment{Token: pay.Token, UserID: who.Customer, Host: host(ctx)}
	m, merr := r.Desk.TokenMandate(ctx, org, host(ctx), pay.Token)
	var me0 *basket.MandateError
	if errors.As(merr, &me0) {
		co, err := r.Desk.Peek(ctx, org, holder(org, who), id)
		if err != nil {
			return nil, r.fault(err)
		}
		c := r.checkout(co)
		c.Refusal = mandateRefusal(me0)
		return c, nil
	}
	if merr != nil {
		return nil, r.fault(merr)
	}
	p.Mandate = m
	if b := pay.Billing; b != nil {
		p.Billing = &retail.Address{Name: b.Name, Line1: b.LineOne, Line2: deref(b.LineTwo), City: b.City, State: b.State, PostalCode: b.PostalCode, Country: b.Country}
	}
	if pay.Buyer != nil {
		b := buyerOf(pay.Buyer, nil)
		p.Buyer = &b
	}
	co, err := r.Desk.Complete(ctx, org, holder(org, who), id, key, p)
	if err == nil {
		return r.checkout(co), nil
	}
	var me *basket.MandateError
	if errors.As(err, &me) && co != nil {
		c := r.checkout(co)
		c.Refusal = mandateRefusal(me)
		if co.Status == retailsession.Failed {
			c.State = Failed // a resume the mandate no longer covered, ended with nothing charged
		}
		return c, nil
	}
	if co == nil {
		return nil, r.fault(err)
	}
	c := r.checkout(co)
	var inc *basket.Incomplete
	if errors.As(err, &inc) {
		return c, nil // not_ready_for_payment, the messages say what is missing
	}
	if basket.Terminal(err) {
		// Failed is a completion that was attempted and refused. A refusal before the
		// claim (a moved price) leaves the basket Open, and the state says so.
		c.Refusal = refusalOf(err)
		if co.Status == retailsession.Failed {
			c.State = Failed
		}
		return c, nil
	}
	return nil, r.fault(err)
}

// Cancel implements Backend.
func (r *Retail) Cancel(ctx context.Context, who Caller, id string) (*Checkout, error) {
	org, err := r.seller(ctx, who)
	if err != nil {
		return nil, err
	}
	co, err := r.Desk.Cancel(ctx, org, holder(org, who), id)
	if errors.Is(err, basket.ErrConflict) {
		return nil, NotCancelable("The checkout session cannot be canceled now.")
	}
	if err != nil {
		return nil, r.fault(err)
	}
	return r.checkout(co), nil
}

// Order implements Placed: the order a paid session placed, as ACP states it.
func (r *Retail) Order(ctx context.Context, who Caller, id string) (*Order, error) {
	org, err := r.seller(ctx, who)
	if err != nil {
		return nil, err
	}
	p, err := r.Desk.Order(ctx, org, holder(org, who), id)
	if err != nil {
		return nil, r.fault(err)
	}
	return orderOf(p.CheckoutID, p.Order), nil
}

// fault states a basket or retail refusal as the Fault the Service answers with.
func (r *Retail) fault(err error) error {
	var f *Fault
	switch {
	case errors.As(err, &f):
		return err
	case errors.Is(err, basket.ErrNotFound):
		return NotFound("Checkout session not found.")
	case errors.Is(err, basket.ErrConflict):
		return Conflict(err.Error())
	case errors.Is(err, basket.ErrNeedsDestination):
		return missing("$.fulfillment_details.address", "A destination address is required: its country picks the market and the currency.")
	case errors.Is(err, basket.ErrCurrency):
		return Unsupported("$.currency", err.Error())
	case errors.Is(err, basket.ErrInvalid), errors.Is(err, retail.ErrInvalid):
		return Invalid("", err.Error())
	case errors.Is(err, retail.ErrNoMarket), errors.Is(err, retail.ErrNoCurrency), errors.Is(err, retail.ErrNoTaxRegion):
		return Unsupported("$.fulfillment_details.address.country", err.Error())
	case errors.Is(err, retail.ErrShippingUnavailable):
		return Unsupported("$.selected_fulfillment_options", err.Error())
	case errors.Is(err, retail.ErrVariantUnavailable), errors.Is(err, retail.ErrNoPrice), errors.Is(err, retail.ErrNotStocked):
		return fault(http.StatusBadRequest, TypeInvalidRequest, "invalid_item_id", err.Error(), "$.line_items")
	case errors.Is(err, retail.ErrOutOfStock):
		return fault(http.StatusBadRequest, TypeInvalidRequest, "out_of_stock", err.Error(), "$.line_items")
	case errors.Is(err, retail.ErrPaymentUnknown), errors.Is(err, retail.ErrInProgress):
		return Unavailable("The payment is being processed; send the same request again.")
	}
	return err
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// buyerOf is a basket buyer from the request's buyer, and from the fulfillment
// details where the buyer states less.
func buyerOf(b *Buyer, fd *FulfillmentDetails) basket.Buyer {
	var out basket.Buyer
	if b != nil {
		out = basket.Buyer{Email: strings.TrimSpace(b.Email), Phone: b.PhoneNumber, Name: strings.TrimSpace(b.FullName)}
		if out.Name == "" {
			out.Name = strings.TrimSpace(b.FirstName + " " + b.LastName)
		}
	}
	if fd != nil {
		if out.Email == "" {
			out.Email = strings.TrimSpace(fd.Email)
		}
		if out.Phone == "" {
			out.Phone = fd.PhoneNumber
		}
		if out.Name == "" {
			out.Name = strings.TrimSpace(fd.Name)
		}
	}
	return out
}

// draftOf reads what a request states of the basket. Repeated items are one line.
func draftOf(items []Item, b *Buyer, fd *FulfillmentDetails) basket.Draft {
	var d basket.Draft
	if len(items) > 0 {
		d.Lines = []retail.Line{}
		at := map[string]int{}
		for _, it := range items {
			q := 1
			if it.Quantity.Set {
				q = it.Quantity.N
			}
			id := strings.TrimSpace(it.ID)
			if i, ok := at[id]; ok {
				d.Lines[i].Quantity += q
				continue
			}
			at[id] = len(d.Lines)
			d.Lines = append(d.Lines, retail.Line{VariantID: id, Quantity: q})
		}
	}
	if b != nil || fd != nil {
		by := buyerOf(b, fd)
		d.Buyer = &by
	}
	if fd != nil && fd.Address != nil {
		a := fd.Address
		name := strings.TrimSpace(a.Name)
		if name == "" {
			name = strings.TrimSpace(fd.Name)
		}
		d.Destination = &retail.Address{
			Name: name, Line1: a.LineOne, Line2: deref(a.LineTwo), City: a.City, State: a.State,
			PostalCode: a.PostalCode, Country: a.Country,
		}
	}
	return d
}

func lower(s string) string { return strings.ToLower(s) }

// checkout states a basket as a Checkout.
func (r *Retail) checkout(co *basket.Checkout) *Checkout {
	c := &Checkout{ID: co.ID, Total: co.Totals.Total}
	switch co.Status {
	case retailsession.Complete:
		c.State = Paid
		c.Receipt = &Receipt{ID: co.OrderID}
	case retailsession.Pending:
		c.State = Paying
	case retailsession.Canceled:
		c.State = Canceled
	case retailsession.Failed:
		c.State = Failed
	default:
		c.State = Open
	}
	cur := lower(co.Currency)
	b := &Basket{Currency: cur, NotReady: len(co.Problems) > 0}
	for _, l := range co.Lines {
		unit := l.UnitCents
		li := LineItem{
			ID: l.LineID, Item: Item{ID: l.VariantID, UnitAmount: &unit}, Quantity: l.Quantity, Name: l.Title,
			UnitAmount: &unit, ProductID: l.ProductID, SKU: l.SKU, VariantID: l.VariantID,
			Totals: lineTotals(l, co.Totals.TaxInclusive),
		}
		b.Lines = append(b.Lines, li)
	}
	if len(co.Lines) > 0 {
		c.Item = Product{ID: co.Lines[0].VariantID, Name: co.Lines[0].Title}
	}
	b.Totals = sessionTotals(co.Totals, co.Lines, co.OptionID != "")
	if bu := co.Buyer; bu.Email != "" {
		first, last, _ := strings.Cut(bu.Name, " ")
		b.Buyer = &Buyer{FirstName: first, LastName: last, FullName: bu.Name, Email: bu.Email, PhoneNumber: bu.Phone}
	}
	if d := co.Destination; !d.Empty() {
		addr := &Address{Name: d.Name, LineOne: d.Line1, City: d.City, State: d.State, Country: d.Country, PostalCode: d.PostalCode}
		if d.Line2 != "" {
			l2 := d.Line2
			addr.LineTwo = &l2
		}
		b.FulfillmentDetails = &FulfillmentDetails{Name: co.Buyer.Name, Email: co.Buyer.Email, PhoneNumber: co.Buyer.Phone, Address: addr}
	}
	for _, o := range co.Options {
		b.FulfillmentOptions = append(b.FulfillmentOptions, FulfillmentOption{
			Type: "shipping", ID: o.OptionID, Title: o.Name,
			Totals: []Total{{Type: "total", DisplayText: "Shipping", Amount: o.PriceCents}},
		})
	}
	if co.OptionID != "" {
		var ids []string
		for _, l := range co.Lines {
			ids = append(ids, l.LineID)
		}
		b.Selected = []SelectedFulfillmentOption{{Type: "shipping", OptionID: co.OptionID, ItemIDs: ids}}
	}
	for _, p := range co.Problems {
		param := "$." + p.Path
		switch {
		case p.Code == basket.ProblemBuyerEmail:
			param = "$.buyer.email"
		case p.Code == basket.ProblemOption:
			param = "$.selected_fulfillment_options"
		default:
			param = "$.fulfillment_details.address." + strings.NewReplacer("destination.", "", "line1", "line_one").Replace(p.Path)
		}
		b.Messages = append(b.Messages, Message{Type: "error", Code: "missing", Resolution: "recoverable", Param: param, ContentType: "plain", Content: p.Message})
	}
	if co.Order != nil {
		b.Order = orderOf(co.ID, co.Order)
	}
	if co.Status == retailsession.Failed && co.Failure != "" {
		c.Refusal = refusalOf(basket.FailureError(co.Failure))
	}
	c.Basket = b
	return c
}

func lineTotals(l retail.QuoteLine, inclusive bool) []Total {
	out := []Total{{Type: "subtotal", DisplayText: "Subtotal", Amount: l.ListCents}}
	if l.DiscountCents > 0 {
		out = append(out, Total{Type: "items_discount", DisplayText: "Discount", Amount: l.DiscountCents})
	}
	if !inclusive {
		out = append(out, Total{Type: "tax", DisplayText: "Tax", Amount: l.TaxCents})
	}
	return append(out, Total{Type: "total", DisplayText: "Total", Amount: l.TotalCents})
}

// sessionTotals states a basket's totals as the spec adds them: the list prices
// (items_base_amount) less the lines' discounts (items_discount) are the subtotal,
// plus fulfillment, net of the discount on shipping, and tax is the total. The
// retail core's one discount figure counts the lines' and shipping's, so the shipping
// part is what remains of it after the lines'. A tax-inclusive market adds no tax.
func sessionTotals(t basket.Totals, lines []retail.QuoteLine, shipped bool) []Total {
	var itemsDiscount int64
	for _, l := range lines {
		itemsDiscount += l.DiscountCents
	}
	out := []Total{{Type: "items_base_amount", DisplayText: "Item(s) total", Amount: t.Subtotal}}
	if itemsDiscount > 0 {
		out = append(out, Total{Type: "items_discount", DisplayText: "Discount", Amount: itemsDiscount})
	}
	out = append(out, Total{Type: "subtotal", DisplayText: "Subtotal", Amount: t.Subtotal - itemsDiscount})
	if shipped {
		out = append(out, Total{Type: "fulfillment", DisplayText: "Shipping", Amount: t.Shipping - (t.Discount - itemsDiscount)})
	}
	if !t.TaxInclusive {
		out = append(out, Total{Type: "tax", DisplayText: "Tax", Amount: t.Tax})
	}
	return append(out, Total{Type: "total", DisplayText: "Total", Amount: t.Total})
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// orderOf states a retail order as an ACP order, without type or permalink.
func orderOf(checkout string, o *retail.Order) *Order {
	out := &Order{ID: o.ID, CheckoutSessionID: checkout}
	if o.Number > 0 {
		out.OrderNumber = fmt.Sprintf("ORD-%d", o.Number)
	}
	shipped, ordered := 0, 0
	for _, l := range o.Lines {
		f := l.Fulfilled
		st := "processing"
		switch {
		case f == l.Quantity:
			st = "fulfilled"
		case f > 0:
			st = "partial"
		}
		unit, list := l.UnitCents, l.ListCents
		out.LineItems = append(out.LineItems, OrderLineItem{
			ID: l.LineID, Title: l.Title, ProductID: l.ProductID,
			Quantity:  OrderLineItemQuantity{Ordered: l.Quantity, Current: l.Quantity, Fulfilled: &f},
			UnitPrice: &unit, Subtotal: &list, Status: st,
		})
		shipped += f
		ordered += l.Quantity
	}
	switch {
	case ordered > 0 && shipped == ordered:
		out.Status = "shipped"
	case shipped > 0:
		out.Status = "processing"
	default:
		out.Status = "confirmed"
	}
	a := o.ShippingAddress
	dest := &Address{Name: a.Name, LineOne: a.Line1, City: a.City, State: a.State, Country: a.Country, PostalCode: a.PostalCode}
	if a.Line2 != "" {
		l2 := a.Line2
		dest.LineTwo = &l2
	}
	for _, f := range o.Fulfilments {
		ful := Fulfillment{
			ID: "ful_" + f.Key, Type: "shipping", Status: "shipped", Carrier: f.Carrier, TrackingNumber: f.TrackingNumber, Destination: dest,
			Events: []FulfillmentEvent{{ID: "evt_" + f.Key, Type: "shipped", OccurredAt: stamp(f.CreatedAt)}},
		}
		for _, it := range f.Items {
			ful.LineItems = append(ful.LineItems, LineItemReference{ID: it.LineID, Quantity: it.Quantity})
		}
		out.Fulfillments = append(out.Fulfillments, ful)
	}
	for _, rf := range o.Refunds {
		st := map[string]string{"succeeded": "completed", "pending": "pending", "failed": "failed"}[rf.Status]
		if st == "" {
			st = rf.Status
		}
		amount := rf.Cents
		out.Adjustments = append(out.Adjustments, Adjustment{
			ID: rf.ID, Type: "refund", OccurredAt: stamp(rf.CreatedAt), Status: st, Amount: &amount,
			Currency: lower(o.Currency), Description: rf.Reason,
		})
	}
	out.Totals = sessionTotals(basket.Totals{
		Subtotal: o.SubtotalCents, Discount: o.DiscountCents, Shipping: o.ShippingCents, Tax: o.TaxCents, Total: o.TotalCents, TaxInclusive: o.TaxInclusive,
	}, quoteLines(o), true)
	if o.RefundedCents > 0 {
		out.Totals = append(out.Totals, Total{Type: "amount_refunded", DisplayText: "Refunded", Amount: o.RefundedCents})
	}
	return out
}

func quoteLines(o *retail.Order) []retail.QuoteLine {
	var out []retail.QuoteLine
	for _, l := range o.Lines {
		out = append(out, l.QuoteLine)
	}
	return out
}

// refusalOf states a retail refusal that ended a completion as a Refusal, each with
// its own code.
func refusalOf(err error) *Refusal {
	var me *basket.MandateError
	switch {
	case errors.As(err, &me):
		return mandateRefusal(me)
	case errors.Is(err, retail.ErrPriceChanged):
		return &Refusal{Code: "conflict", Resolution: "requires_buyer_review",
			Message: "The price changed since the checkout session was quoted. Update the session to see the new price."}
	case errors.Is(err, retail.ErrOutOfStock):
		return &Refusal{Code: "out_of_stock", Param: "$.line_items", Resolution: "recoverable", Message: err.Error()}
	case errors.Is(err, retail.ErrPaymentActionRequired):
		return &Refusal{Code: "intervention_required", Resolution: "requires_buyer_input",
			Message: "The card's bank requires authentication that this seller cannot complete for an agent. The buyer must pay on the seller's site."}
	case errors.Is(err, retail.ErrPaymentDeclined), errors.Is(err, retail.ErrCaptureRefused):
		return &Refusal{Code: "payment_declined", Resolution: "recoverable", Message: "The payment was declined."}
	case errors.Is(err, retail.ErrProcessorNotOffered):
		return &Refusal{Code: "unsupported", Param: "$.payment_data.handler_id", Resolution: "requires_buyer_input", Message: "This seller does not accept this payment method."}
	case errors.Is(err, retail.ErrNoMarket), errors.Is(err, retail.ErrNoCurrency), errors.Is(err, retail.ErrNoTaxRegion):
		return &Refusal{Code: "region_restricted", Param: "$.fulfillment_details.address.country", Resolution: "recoverable", Message: err.Error()}
	case errors.Is(err, retail.ErrShippingUnavailable):
		return &Refusal{Code: "unsupported", Param: "$.selected_fulfillment_options", Resolution: "recoverable", Message: err.Error()}
	}
	return &Refusal{Code: "conflict", Resolution: "recoverable", Message: err.Error()}
}

// mandateRefusal states a payment mandate the session does not satisfy as the spec's
// message, with nothing charged: a token granted to another seller or revoked is
// declined as the billing path declines it, an expired one is expired, and a total or
// items that moved are a conflict the buyer reviews.
func mandateRefusal(me *basket.MandateError) *Refusal {
	switch me.Code {
	case basket.MandateExpired:
		return &Refusal{Code: "expired", Param: "$.payment_data.instrument.credential.token", Resolution: "recoverable", Message: me.Message}
	case basket.MandateAmount, basket.MandateItems, basket.MandateCurrency:
		return &Refusal{Code: "conflict", Resolution: "requires_buyer_review", Message: me.Message}
	}
	return &Refusal{Code: "payment_declined", Param: "$.payment_data.instrument.credential.token", Resolution: "recoverable", Message: me.Message}
}

// Handlers wraps the host's payment handler list so that a seller whose processor the
// retail core does not sell through (PayPal) is offered none: a session never
// advertises a payment method a completion would refuse. Set it as Config.Handlers.
func (r *Retail) Handlers(base func(context.Context, Caller) ([]PaymentHandler, error)) func(context.Context, Caller) ([]PaymentHandler, error) {
	return func(ctx context.Context, who Caller) ([]PaymentHandler, error) {
		org, err := r.seller(ctx, who)
		if err != nil {
			return nil, err
		}
		if ok, err := r.Desk.Offers(ctx, org); err != nil {
			return nil, err
		} else if !ok {
			return []PaymentHandler{}, nil
		}
		return base(ctx, who)
	}
}
