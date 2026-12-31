package billing

// An organization orders a plan by invoice and pays it by wire. The order raises
// an OPEN invoice and activates nothing; the invoice is shared by a link
// (models/invoicelink) that shows it and renders its PDF; staff mark it paid
// against the bank's receipt, which opens the plan and credits its starting
// balance through the payment's record (paymentorg) exactly as a card sale's
// payment does; an invoice unpaid past its due date and grace is voided. A plan
// is sold by invoice when its row states limits.invoiceDays.

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"hanzo.ai/commerce/api/promo"
	"hanzo.ai/commerce/billing/engine"
	"hanzo.ai/commerce/checkout"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/billinginvoice"
	"hanzo.ai/commerce/models/idempotencykey"
	"hanzo.ai/commerce/models/invoicelink"
	"hanzo.ai/commerce/models/organization"
	storemodel "hanzo.ai/commerce/models/store"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/payment/processor"
	types "hanzo.ai/commerce/types"
)

// InvoiceNotice is what a buyer who orders by invoice is told wherever the order
// is shown: nothing starts before the money is seen.
const InvoiceNotice = "Your plan starts when we confirm your payment."

// OrderIn is an organization's order of a plan by invoice: the order a card
// sale takes (SubscribeIn), less the card and the coupon. Subject is the
// organization itself, bounded by the caller; Email is the address the invoice is
// sent to. Host is where the buyer ordered, which names the brand whose bank
// receives the wire. Net says the organization is approved to start before it
// pays: the plan opens with the order, and the invoice stays open.
type OrderIn struct {
	Subject        string
	Email          string
	PlanID         string
	Quantity       int
	Lines          []LineIn
	Level          int
	Interval       types.Interval
	BalanceCents   int64
	StoreID        string
	IdempotencyKey string
	Host           string
	Net            bool
	Promo          *promo.Promo
}

// OrderLine is one line of an invoice as its buyer reads it.
type OrderLine struct {
	Description string `json:"description"`
	Quantity    int64  `json:"quantity,omitempty"`
	UnitCents   int64  `json:"unitCents,omitempty"`
	AmountCents int64  `json:"amountCents"`
}

// InvoiceOrder is an order by invoice as its buyer reads it: the invoice, what
// it is for, when it is due and when it is voided if unpaid, how to pay it while
// it is open — the bank with the reference (Wire) and the same one field to a line
// (HowToPay), both read from one live read of the bank — and the link it is shown
// by (only on the answer to the order). Active and SubscriptionID say the plan is
// open: once paid, or at once under net terms (Net). Replaced is the paid plan
// the org held that this one ended when it opened; Payment the wire that paid it
// (WireKey). Cloud's client.InvoiceOrder is this shape, field for field, less
// what cloud keeps to itself (Email, Brand, Link, Net).
type InvoiceOrder struct {
	InvoiceID      string            `json:"invoiceId"`
	Number         string            `json:"number"`
	Reference      string            `json:"reference"`
	Status         string            `json:"status"`
	PlanID         string            `json:"planId"`
	Category       string            `json:"category,omitempty"`
	Seats          int64             `json:"seats"`
	AmountCents    int64             `json:"amountCents"`
	BalanceCents   int64             `json:"balanceCents,omitempty"`
	Currency       string            `json:"currency"`
	IssuedAt       time.Time         `json:"issuedAt"`
	DueAt          time.Time         `json:"dueAt"`
	VoidAt         time.Time         `json:"voidAt"`
	PaidAt         *time.Time        `json:"paidAt,omitempty"`
	VoidedAt       *time.Time        `json:"voidedAt,omitempty"`
	Lines          []OrderLine       `json:"lines"`
	Wire           *WireInstructions `json:"wire,omitempty"`
	HowToPay       []string          `json:"howToPay,omitempty"`
	Link           string            `json:"link,omitempty"`
	Active         bool              `json:"active"`
	SubscriptionID string            `json:"subscriptionId,omitempty"`
	Replaced       string            `json:"replaced,omitempty"`
	Payment        string            `json:"payment,omitempty"`
	Net            bool              `json:"net,omitempty"`
	Email          string            `json:"email,omitempty"`
	Brand          string            `json:"brand"`
	Notice         string            `json:"notice"`
	Unpaid         string            `json:"unpaid"`
}

// order is what an invoice raised for an order keeps of it (Metadata "order"), so
// the invoice alone is enough to show, pay, void or refund it.
type order struct {
	Plan      string         `json:"plan"`
	Level     int            `json:"level,omitempty"`
	Interval  types.Interval `json:"interval"`
	Quantity  int            `json:"quantity"`
	Lines     []LineIn       `json:"lines,omitempty"`
	Seats     int64          `json:"seats"`
	Category  string         `json:"category,omitempty"`
	Balance   int64          `json:"balance,omitempty"`
	Reference string         `json:"reference"`
	Host      string         `json:"host"`
	Promo     int            `json:"promo,omitempty"`
	PromoName string         `json:"promoName,omitempty"`
	Net       bool           `json:"net,omitempty"`
	VoidAt    time.Time      `json:"voidAt"`
	Reason    string         `json:"reason,omitempty"`
	Received  int64          `json:"received,omitempty"`
	// Replaced is the paid plan the org held that this order's plan ended when it
	// opened, as a card sale ends the one it replaces.
	Replaced string `json:"replaced,omitempty"`
	// Reopened is when a wire the bank received before the invoice was voided
	// re-opened it to be paid, and Voided when that void was; Reason keeps why.
	Reopened *time.Time `json:"reopened,omitempty"`
	Voided   *time.Time `json:"voided,omitempty"`
}

// orderOf is the order an invoice was raised for, or false for an invoice that
// was not raised for one.
func orderOf(inv *billinginvoice.BillingInvoice) (*order, bool) {
	raw, ok := inv.Metadata["order"]
	if !ok || inv.PaymentMethod != string(processor.Wire) {
		return nil, false
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, false
	}
	o := new(order)
	if json.Unmarshal(b, o) != nil || o.Plan == "" {
		return nil, false
	}
	return o, true
}

// keep writes o back onto inv's metadata.
func (o *order) keep(inv *billinginvoice.BillingInvoice) {
	if inv.Metadata == nil {
		inv.Metadata = types.Map{}
	}
	inv.Metadata["order"] = o
}

// invoiceScope and invoiceLease name an order's retry guard and the lease every
// change of an order's invoice — paid, voided, expired — is made under, one at a
// time, so a payment and a void that cross are applied one after the other.
const (
	invoiceScope = "billing-invoice:"
	invoiceLease = "billing-invoice-lease:"
)

// expiry is why the sweep voids an invoice unpaid past its due date and grace.
const expiry = "unpaid past due"

// receivedSkew is how far past now a bank's received date may read: its clock
// and ours may disagree by up to a day, never more.
const receivedSkew = 24 * time.Hour

// OrderInvoice raises the invoice for in's order and activates nothing: an OPEN
// invoice of the seats at the row's price and the starting balance, due the row's
// invoiceDays from now, with the link it is shown by and how to pay it. Under net
// terms the plan opens now. It answers the order, and whether it answers an
// earlier identical request (a retry under the same key): the invoice that order
// raised, as it stands now, with a new link and the bank read again, since the
// guard keeps neither a working link nor a bank detail.
//
// It refuses what a card sale refuses (price), and a plan whose row states no
// invoiceDays; a brand with no bank to receive the wire is unavailable. One order
// of a subject is in flight at a time (holdSale), an org that already pays for the
// plan is told so, and an order for a plan with an invoice still open names that
// invoice rather than raise a second. An org that let an order under net terms
// expire unpaid (defaulted) is not started before it pays again: its next order
// opens nothing until it is paid, whatever its terms.
func OrderInvoice(ctx context.Context, org *organization.Organization, in OrderIn) (*InvoiceOrder, bool, error) {
	if org == nil {
		return nil, false, errors.New("invoice: no organization")
	}
	if in.Subject == "" {
		return nil, false, errors.New("invoice: no subject")
	}
	db := datastore.New(org.Namespaced(ctx))
	planID := strings.TrimSpace(in.PlanID)
	if planID == "" {
		return nil, false, saleRefusal{saleRefused, "planId is required"}
	}
	if in.StoreID != "" {
		if err := storemodel.New(db).GetById(in.StoreID); err != nil {
			return nil, false, saleRefusal{saleMissing, "store not found"}
		}
	}
	sale := SubscribeIn{
		Subject: in.Subject, PlanID: planID, Quantity: in.Quantity, Lines: in.Lines, Level: in.Level,
		Interval: in.Interval, BalanceCents: in.BalanceCents, StoreID: in.StoreID, Promo: in.Promo,
	}
	q, err := price(db, org, sale, planID, "")
	if err != nil {
		return nil, false, err
	}
	l := q.plan.Limits
	if l == nil || l.InvoiceDays == nil || *l.InvoiceDays <= 0 {
		return nil, false, coded(saleRefused, "not_sold_by_invoice", fmt.Sprintf("plan %q is not sold by invoice", q.slug))
	}
	grace := 0
	if l.GraceDays != nil {
		grace = max(*l.GraceDays, 0)
	}
	wire, err := WireFor(ctx, in.Host, in.Subject)
	if err != nil {
		log.Error("invoice: no bank receives a wire on %q: %v", in.Host, err)
		return nil, false, coded(saleUnavailable, "wire_not_configured", "payment by bank transfer is not set up here, so nothing was ordered")
	}

	facts := "invoice:" + factsOf(sale)
	guard := in.IdempotencyKey
	if guard == "" {
		guard = windowKey(facts)
	}
	rec, replay, err := idempotencykey.Begin(db, invoiceScope+in.Subject, guard)
	switch {
	case err != nil:
		return nil, false, saleRefusal{saleUnavailable, "billing could not be reached; nothing was ordered, try again"}
	case rec.Facts != "" && rec.Facts != facts:
		return nil, false, coded(saleHeld, "key_reused", "this X-Idempotency-Key was used for another order: send a new key for a new order")
	case replay && rec.Status == idempotencykey.StatusCompleted && rec.Response != "":
		out, err := reread(ctx, db, org, rec.Response)
		return out, err == nil, err
	case replay:
		return nil, false, coded(saleHeld, "order_placing", "this order is already being placed")
	}
	rec.Facts = facts
	abandon := func() { _ = rec.Delete() }
	lease, err := holdSale(db, in.Subject)
	if err != nil {
		abandon()
		return nil, false, err
	}
	defer lease.Release()

	held, err := billingSubscription(db, in.Subject, org.TestMode())
	if err != nil {
		abandon()
		return nil, false, saleRefusal{saleUnavailable, "billing could not be reached; nothing was ordered, try again"}
	}
	if held != nil && held.Status != subscription.Trialing && subscriptionSlug(held) == q.slug {
		abandon()
		return nil, false, coded(saleHeld, "plan_held", fmt.Sprintf("this account already pays for the %q plan (subscription %s)", q.slug, held.Id()))
	}
	if open, err := openOrder(db, in.Subject, q.slug); err != nil {
		abandon()
		return nil, false, saleRefusal{saleUnavailable, "billing could not be reached; nothing was ordered, try again"}
	} else if open != nil {
		abandon()
		r := coded(saleHeld, "invoice_open", fmt.Sprintf("invoice %s for plan %q is open (%s): pay it, or ask us to void it, before ordering again", open.NumberStr, q.slug, open.Id()))
		r.Open = standing(org, open)
		return nil, false, r
	}
	net := in.Net
	if net {
		gone, err := defaulted(db, in.Subject)
		if err != nil {
			abandon()
			return nil, false, saleRefusal{saleUnavailable, "billing could not be reached; nothing was ordered, try again"}
		}
		net = !gone
	}

	now := time.Now()
	inv := billinginvoice.New(db)
	inv.UserId, inv.CustomerEmail, inv.Currency = in.Subject, in.Email, q.cur
	inv.PaymentMethod = string(processor.Wire)
	inv.LineItems = orderLines(q)
	inv.RecalculateSubtotal()
	if q.promoPercent > 0 {
		fee := inv.Subtotal - q.balance
		if d := fee - engine.Discounted(fee, q.promoPercent); d > 0 {
			inv.Discount, inv.DiscountName = d, q.promoName
		}
	}
	inv.DueDate = now.AddDate(0, 0, *l.InvoiceDays)
	if err := engine.Issue(db, inv); err != nil {
		abandon()
		return nil, false, err
	}
	o := &order{
		Plan: q.slug, Level: in.Level, Interval: q.plan.Interval, Quantity: q.qty, Lines: in.Lines,
		Seats: q.seats, Category: q.plan.Category, Balance: q.balance,
		Reference: invoiceReference(org.Name, inv.Number), Host: in.Host,
		Promo: q.promoPercent, PromoName: q.promoName, Net: net,
		VoidAt: inv.DueDate.AddDate(0, 0, grace),
	}
	o.keep(inv)
	if err := inv.Create(); err != nil {
		abandon()
		return nil, false, saleRefusal{saleUnavailable, "the invoice could not be written; nothing was ordered, try again"}
	}
	// What the order wrote is undone whole when a later step fails: the invoice is
	// voided, so a retry finds no open invoice in its way.
	undo := func() {
		if inv.MarkVoid() == nil {
			_ = inv.Update()
		}
		abandon()
	}
	link, err := invoicelink.New(org.Name, inv.Id(), org.TestMode())
	if err != nil {
		undo()
		return nil, false, saleRefusal{saleUnavailable, "the invoice could not be written; nothing was ordered, try again"}
	}
	var sub *subscription.Subscription
	if net {
		if sub, err = openPlan(ctx, db, org, inv, o); err != nil {
			undo()
			return nil, false, err
		}
		o.keep(inv)
		if err := inv.Update(); err != nil {
			log.Error("invoice %s: the plan it opened (%s) was not recorded on it: %v", inv.Id(), sub.Id(), err)
		}
	}
	wire.Reference, wire.Memo = o.Reference, o.Reference
	out := orderView(inv, o, &wirePay{wire: wire, voidAt: o.VoidAt}, sub)
	out.Link = link
	// The guard keeps the order without its link or its bank: a link is kept only as
	// its digest, and bank details are never stored. A retry reads them again.
	sealed := *out
	sealed.Wire, sealed.HowToPay, sealed.Link = nil, nil, ""
	if body, err := json.Marshal(&sealed); err == nil {
		_ = idempotencykey.Complete(rec, string(body))
	}
	return out, false, nil
}

// reread answers an order sent again under its key from the order the guard
// sealed: the invoice it raised as it stands now, a new link to it, and while it
// is open the bank read live, so its bank and its steps come from one read.
func reread(ctx context.Context, db *datastore.Datastore, org *organization.Organization, sealed string) (*InvoiceOrder, error) {
	var prev InvoiceOrder
	if json.Unmarshal([]byte(sealed), &prev) != nil || prev.InvoiceID == "" {
		return nil, saleRefusal{saleUnavailable, "the order could not be read; try again"}
	}
	inv, o, err := loadOrder(db, prev.InvoiceID)
	if err != nil {
		return nil, err
	}
	out, err := present(ctx, db, org, inv, o)
	if err != nil {
		return nil, err
	}
	if out.Link, err = invoicelink.New(org.Name, inv.Id(), org.TestMode()); err != nil {
		return nil, saleRefusal{saleUnavailable, "the link could not be written; try again"}
	}
	return out, nil
}

// present is an order's invoice as it stands: how to pay it while it is open, the
// bank read now, and the plan it opened.
func present(ctx context.Context, db *datastore.Datastore, org *organization.Organization, inv *billinginvoice.BillingInvoice, o *order) (*InvoiceOrder, error) {
	var pay *wirePay
	if inv.Status == billinginvoice.Open {
		var err error
		if pay, err = payOf(ctx, inv, o); err != nil {
			return nil, err
		}
	}
	sub, err := opened(db, inv.UserId, org.TestMode(), "invoice:"+inv.Id())
	if err != nil {
		return nil, saleRefusal{saleUnavailable, "the subscriptions could not be read; try again"}
	}
	return orderView(inv, o, pay, sub), nil
}

// standing is the open invoice an order was refused for, as its buyer reads it,
// with a new link to it: a link is kept only as its digest, so the one the order
// was answered with cannot be shown again, and every link minted for an invoice
// stays valid beside the others. A link that cannot be written leaves the view
// without one.
func standing(org *organization.Organization, inv *billinginvoice.BillingInvoice) *InvoiceOrder {
	o, ok := orderOf(inv)
	if !ok {
		return nil
	}
	view := orderView(inv, o, nil, nil)
	link, err := invoicelink.New(org.Name, inv.Id(), org.TestMode())
	if err != nil {
		log.Error("invoice %s: a link to it was not written: %v", inv.Id(), err)
		return view
	}
	view.Link = link
	return view
}

// defaulted reports whether subject let an order under net terms expire unpaid: an
// invoice the sweep voided (expiry) whose plan had opened before it was paid.
func defaulted(db *datastore.Datastore, subject string) (bool, error) {
	invs := make([]*billinginvoice.BillingInvoice, 0)
	if _, err := billinginvoice.Query(db).Filter("UserId=", subject).Filter("Status=", string(billinginvoice.Void)).GetAll(&invs); err != nil {
		return false, err
	}
	for _, inv := range invs {
		if o, ok := orderOf(inv); ok && o.Net && o.Reason == expiry {
			return true, nil
		}
	}
	return false, nil
}

// orderLines are an order's invoice lines: each seat type's seats at its price for
// the period, then the starting balance.
func orderLines(q *priced) []billinginvoice.LineItem {
	per := "year"
	if q.plan.Interval != types.Yearly {
		per = "month"
	}
	seatLine := func(plan, name string, n, cents int64) billinginvoice.LineItem {
		desc := fmt.Sprintf("%s: %d seat", name, n)
		if n != 1 {
			desc += "s"
		}
		desc += fmt.Sprintf(" × %s/seat/%s", fmtAmount(q.cur, cents), per)
		return billinginvoice.LineItem{
			Id: "li_plan_" + plan, Type: billinginvoice.LineSubscription, Description: desc,
			PlanId: plan, PlanName: name, Quantity: n, UnitPrice: cents, Amount: cents * n, Currency: q.cur,
		}
	}
	lines := []billinginvoice.LineItem{seatLine(q.slug, q.plan.Name, q.seatMult, int64(q.plan.Price))}
	for _, l := range q.lines {
		lines = append(lines, seatLine(l.Plan, l.Name, int64(l.Quantity), int64(l.Price)))
	}
	if q.balance > 0 {
		lines = append(lines, billinginvoice.LineItem{
			Id: "li_balance", Type: billinginvoice.LineOneOff, Description: "Initial usage balance",
			Amount: q.balance, Currency: q.cur,
		})
	}
	return lines
}

// invoiceReference is the reference an order's wire is sent with, naming the org
// and the invoice in the alphabet a bank's memo keeps ([A-Z0-9-]), then a check
// of the org's exact name and the number: "INV-ACME-IO-0042-K7Q2MZ3D". A bank
// drops separators, so "acme-io" and "acmeio", or "acme1" invoice 42 and "acme"
// invoice 10042, read alike without it; the check is 40 bits of SHA-256 over
// both, so two such references differ in it.
func invoiceReference(org string, number int) string {
	var b strings.Builder
	b.WriteString("INV-")
	for _, r := range strings.ToUpper(org) {
		switch {
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	sum := sha256.Sum256([]byte(org + "\n" + strconv.Itoa(number)))
	fmt.Fprintf(&b, "-%04d-%s", number, base32.StdEncoding.EncodeToString(sum[:5]))
	return b.String()
}

// unpaidText says what happens to an invoice that is not paid.
func unpaidText(voidAt time.Time) string {
	return fmt.Sprintf("If it is not paid by %s, the invoice is voided and nothing starts.", fmtDate(voidAt))
}

// orderView is how an order's invoice reads to its buyer. How to pay it (pay) is
// shown only while it is open; sub is the plan it opened, if any.
func orderView(inv *billinginvoice.BillingInvoice, o *order, pay *wirePay, sub *subscription.Subscription) *InvoiceOrder {
	out := &InvoiceOrder{
		InvoiceID: inv.Id(), Number: inv.NumberStr, Reference: o.Reference, Status: string(inv.Status),
		PlanID: o.Plan, Category: o.Category, Seats: o.Seats, AmountCents: inv.AmountDue,
		BalanceCents: o.Balance, Currency: string(inv.Currency), IssuedAt: inv.CreatedAt,
		DueAt: inv.DueDate, VoidAt: o.VoidAt, Email: inv.CustomerEmail, Replaced: o.Replaced, Payment: inv.PaymentRef, Net: o.Net,
		Brand: checkout.BrandSlugForHost(o.Host), Notice: InvoiceNotice, Unpaid: unpaidText(o.VoidAt),
	}
	if out.IssuedAt.IsZero() {
		out.IssuedAt = time.Now()
	}
	for _, li := range inv.LineItems {
		out.Lines = append(out.Lines, OrderLine{Description: li.Description, Quantity: li.Quantity, UnitCents: li.UnitPrice, AmountCents: li.Amount})
	}
	if !inv.PaidAt.IsZero() {
		at := inv.PaidAt
		out.PaidAt = &at
	}
	if !inv.VoidedAt.IsZero() {
		at := inv.VoidedAt
		out.VoidedAt = &at
	}
	if inv.Status == billinginvoice.Open && pay != nil {
		w := pay.wire
		out.Wire = &w
		out.HowToPay = pay.steps(fmtAmount(inv.Currency, inv.AmountDue), fmtDate(inv.DueDate))
	}
	if sub != nil {
		out.Active, out.SubscriptionID = sub.Status != subscription.Canceled, sub.Id()
	}
	return out
}

// openOrder is subject's open order invoice for plan slug, or nil.
func openOrder(db *datastore.Datastore, subject, slug string) (*billinginvoice.BillingInvoice, error) {
	invs := make([]*billinginvoice.BillingInvoice, 0)
	if _, err := billinginvoice.Query(db).Filter("UserId=", subject).Filter("Status=", string(billinginvoice.Open)).GetAll(&invs); err != nil {
		return nil, err
	}
	for _, inv := range invs {
		if o, ok := orderOf(inv); ok && o.Plan == slug {
			return inv, nil
		}
	}
	return nil, nil
}

// openPlan opens the plan an order's invoice is for — once: the subscription the
// invoice opened before (net terms, or a payment run again) is found by it, and
// stands again if a void ended it — at the order's seats, priced at the period
// ordered, the invoice its current one. The plan is collected outside commerce
// (External): its period was paid by this wire, so no renewal ever takes the
// next one from the org's balance or card. A paid plan the org held is ended as a
// card sale ends the one it replaces, its reload switched off, and named on the
// order (Replaced).
func openPlan(ctx context.Context, db *datastore.Datastore, org *organization.Organization, inv *billinginvoice.BillingInvoice, o *order) (*subscription.Subscription, error) {
	key := "invoice:" + inv.Id()
	sub, err := opened(db, inv.UserId, org.TestMode(), key)
	if err != nil {
		return nil, saleRefusal{saleUnavailable, "the subscriptions could not be read; try again"}
	}
	held, err := billingSubscription(db, inv.UserId, org.TestMode())
	if err != nil {
		return nil, saleRefusal{saleUnavailable, "the subscriptions could not be read; try again"}
	}
	switch {
	case sub != nil && sub.Status == subscription.Canceled:
		sub.Status, sub.Canceled, sub.CanceledAt, sub.Ended, sub.EndCancel = subscription.Active, false, time.Time{}, time.Time{}, false
	case sub == nil:
		p, err := resolveSubscriptionPlan(db, o.Plan)
		if err != nil {
			return nil, saleRefusal{saleUnavailable, "the plan could not be read; try again"}
		}
		if p, err = planAt(p, o.Level, o.Interval); err != nil {
			return nil, saleRefusal{saleRefused, err.Error()}
		}
		lines, err := linesAt(db, p, o.Lines, p.Interval, inv.Currency)
		if err != nil {
			return nil, saleRefusal{saleRefused, err.Error()}
		}
		if sub, err = createSubscription(db, p, &createSubscriptionRequest{
			UserId: inv.UserId, PlanId: o.Plan, DefaultPaymentMethod: string(processor.Wire),
			Quantity: o.Quantity, Metadata: map[string]interface{}{"source": "subscribe/invoice", "payment": key},
			Test: org.TestMode(), priced: lines,
		}); err != nil {
			return nil, err
		}
	}
	sub.Type = subscription.External
	sub.DiscountPercent, sub.DiscountName = o.Promo, o.PromoName
	sub.CurrentInvoiceId = inv.Id()
	if err := sub.Update(); err != nil {
		return nil, saleRefusal{saleUnavailable, "the subscription could not be written; try again"}
	}
	if held != nil && held.Id() != sub.Id() {
		was := subscription.New(db)
		if err := was.GetById(held.Id()); err == nil && was.Status != subscription.Canceled {
			_ = engine.CancelSubscription(was, false)
			if err := was.Update(); err != nil {
				log.Error("invoice %s: the plan it replaced (%s) was not ended: %v", inv.Id(), was.Id(), err)
			}
			if slug := subscriptionSlug(was); slug != o.Plan {
				disarm(ctx, org, inv.UserId, slug)
			}
		}
		o.Replaced = held.Id()
	}
	return sub, nil
}
