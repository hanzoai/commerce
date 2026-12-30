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
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"hanzo.ai/commerce/billing/engine"
	"hanzo.ai/commerce/checkout"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/billinginvoice"
	"hanzo.ai/commerce/models/idempotencykey"
	"hanzo.ai/commerce/models/invoicelink"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/paymentorg"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment/processor"
)

// holdInvoice takes the lease an order's invoice is changed under, waiting up to
// paymentWait for its holder.
func holdInvoice(db *datastore.Datastore, id string) (*idempotencykey.Lease, error) {
	lease, held, err := hold(db, invoiceLease, id)
	switch {
	case err != nil:
		return nil, saleRefusal{saleUnavailable, "billing could not be reached; try again"}
	case !held:
		return nil, saleRefusal{saleHeld, "the invoice is being changed; try again in a moment"}
	}
	return lease, nil
}

// loadOrder reads an order's invoice by id from org's books.
func loadOrder(db *datastore.Datastore, id string) (*billinginvoice.BillingInvoice, *order, error) {
	inv := billinginvoice.New(db)
	if err := inv.GetById(id); err != nil {
		if errors.Is(err, datastore.ErrNoSuchEntity) {
			return nil, nil, saleRefusal{saleMissing, "invoice not found"}
		}
		return nil, nil, saleRefusal{saleUnavailable, "the invoice could not be read; try again"}
	}
	o, ok := orderOf(inv)
	if !ok {
		return nil, nil, saleRefusal{saleRefused, fmt.Sprintf("invoice %s is not an order paid by wire", id)}
	}
	return inv, o, nil
}

// SettleIn is a wire that paid an order's invoice, as the bank states it: its
// receipt (the bank's reference for the payment), the amount received and when
// (zero is now). An amount that is not the invoice's is taken only when
// Difference says which way it misses: "short" or "over".
type SettleIn struct {
	InvoiceID   string
	Receipt     string
	AmountCents int64
	ReceivedAt  time.Time
	Difference  string
}

// Settled is a paid order: its invoice, the plan it opened, and the starting
// balance credited (BalanceID its receipt; nothing when the payment bought none).
// Reopened says a wire received before the invoice was voided re-opened it.
// Replayed says this answers a settlement already made in full: nothing moved
// now, and the buyer was told then.
type Settled struct {
	Order          *InvoiceOrder `json:"order"`
	Payment        string        `json:"payment"`
	SubscriptionID string        `json:"subscriptionId"`
	ReceivedCents  int64         `json:"receivedCents"`
	ShortCents     int64         `json:"shortCents,omitempty"`
	OverCents      int64         `json:"overCents,omitempty"`
	BalanceCents   int64         `json:"balanceCents,omitempty"`
	BalanceID      string        `json:"balanceId,omitempty"`
	Reopened       bool          `json:"reopened,omitempty"`
	Replayed       bool          `json:"replayed,omitempty"`
}

// WireKey is the one name a wire's bank receipt is kept under, whatever the bank
// or the person typing it did to it: "wire:" and the receipt's ASCII letters and
// digits, upper-cased, with any "wire:" it already carried dropped.
// "FED-2026-0001", "fed 2026 0001" and "wire:FED20260001" are one key; a receipt
// with no letter or digit is "". Cloud names a wire it records as credit the same
// way (apps/admin/core KeyOf of "wire:"+receipt), so one wire is one key on both
// rails.
func WireKey(receipt string) string {
	p := strings.TrimSpace(receipt)
	for len(p) >= len("wire:") && strings.EqualFold(p[:len("wire:")], "wire:") {
		p = strings.TrimSpace(p[len("wire:"):])
	}
	var b strings.Builder
	for _, r := range p {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r - 'a' + 'A')
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return string(processor.Wire) + ":" + b.String()
}

// SettleInvoice marks an order's invoice paid by a wire, in one step that is done
// once however often it is asked, under the invoice's lease: the payment is
// recorded under its receipt's key (WireKey; paymentorg, as a card sale's payment
// is) and held for this invoice alone, the plan opens (or the one net terms
// opened is kept), the invoice is paid for the plan's first period, and the
// starting balance is credited through the payment's record and lease into both
// books (endow). A short payment is short of the balance first and never of the
// seats. The same receipt again answers the same; a receipt that settled another
// payment, a paid invoice, a received date after tomorrow or before the invoice
// was issued, are refused. A void invoice is re-opened and paid only when the bank
// received the wire before it was voided.
func SettleInvoice(ctx context.Context, org *organization.Organization, in SettleIn) (*Settled, error) {
	payment := WireKey(in.Receipt)
	now := time.Now()
	switch {
	case org == nil:
		return nil, errors.New("invoice: no organization")
	case payment == "":
		return nil, saleRefusal{saleRefused, "receipt is required: the bank's reference for the payment"}
	case in.AmountCents <= 0:
		return nil, saleRefusal{saleRefused, "amountCents is required: what the bank received"}
	case in.ReceivedAt.After(now.Add(receivedSkew)):
		return nil, saleRefusal{saleRefused, fmt.Sprintf("receivedAt %s is in the future: send the date the bank received the wire", fmtDate(in.ReceivedAt))}
	}
	db := datastore.New(org.Namespaced(ctx))
	lease, err := holdInvoice(db, in.InvoiceID)
	if err != nil {
		return nil, err
	}
	defer lease.Release()
	inv, o, err := loadOrder(db, in.InvoiceID)
	if err != nil {
		return nil, err
	}
	if issued := inv.CreatedAt.UTC().Truncate(24 * time.Hour); !in.ReceivedAt.IsZero() && in.ReceivedAt.Before(issued) {
		return nil, saleRefusal{saleRefused, fmt.Sprintf("receivedAt %s is before invoice %s was issued (%s)", fmtDate(in.ReceivedAt), inv.NumberStr, fmtDate(inv.CreatedAt))}
	}
	switch inv.Status {
	case billinginvoice.Paid:
		if inv.PaymentRef != payment {
			return nil, saleRefusal{saleHeld, fmt.Sprintf("invoice %s is already paid by %s", inv.NumberStr, inv.PaymentRef)}
		}
		// Settled in full before: its credit was decided and has landed.
		po, found, err := paymentorg.Get(payment)
		if err != nil {
			return nil, saleRefusal{saleUnavailable, "billing could not be reached; try again"}
		}
		out, err := paid(ctx, db, org, inv, o, payment)
		if out != nil {
			out.Replayed = found && po.Credited && (po.Credit == 0 || po.Deposit != "")
		}
		return out, err
	case billinginvoice.Void:
		if in.ReceivedAt.IsZero() || !in.ReceivedAt.Before(inv.VoidedAt) {
			return nil, saleRefusal{saleHeld, fmt.Sprintf("invoice %s was voided on %s, so it cannot be paid: a wire the bank received before then re-opens it (send receivedAt)",
				inv.NumberStr, fmtDate(inv.VoidedAt))}
		}
		voided := inv.VoidedAt
		inv.Status, inv.VoidedAt = billinginvoice.Open, time.Time{}
		o.Voided, o.Reopened = &voided, &now
	case billinginvoice.Open:
	default:
		return nil, saleRefusal{saleHeld, fmt.Sprintf("invoice %s is %s, so it cannot be paid", inv.NumberStr, inv.Status)}
	}
	diff := in.AmountCents - inv.AmountDue
	switch {
	case diff < 0 && in.Difference != "short":
		return nil, saleRefusal{saleRefused, fmt.Sprintf("the invoice is %s and %s was received: send difference \"short\" to take a short payment",
			fmtAmount(inv.Currency, inv.AmountDue), fmtAmount(inv.Currency, in.AmountCents))}
	case diff > 0 && in.Difference != "over":
		return nil, saleRefusal{saleRefused, fmt.Sprintf("the invoice is %s and %s was received: send difference \"over\" to take an overpayment",
			fmtAmount(inv.Currency, inv.AmountDue), fmtAmount(inv.Currency, in.AmountCents))}
	case diff == 0 && in.Difference != "":
		return nil, saleRefusal{saleRefused, "the amount received is the invoice's: send no difference"}
	}
	if seats := inv.AmountDue - o.Balance; in.AmountCents < seats {
		return nil, saleRefusal{saleRefused, fmt.Sprintf("a short payment is short of the starting balance only: the seats are %s and %s was received",
			fmtAmount(inv.Currency, seats), fmtAmount(inv.Currency, in.AmountCents))}
	}
	// A receipt names one payment, and the payment one invoice: it is recorded,
	// then held for this invoice in one swap, so a receipt that settled (or is
	// settling) another invoice, here or in another org, is refused.
	if err := paymentorg.Open(payment, org.Name, inv.UserId, "", string(processor.Wire), max(o.Balance+min(diff, 0), 0), org.TestMode()); err != nil {
		return nil, saleRefusal{saleUnavailable, "the payment could not be recorded; try again"}
	}
	mine := false
	if _, _, err := paymentorg.Change(payment, func(r *paymentorg.PaymentOrg) bool {
		mine = strings.EqualFold(r.Org, org.Name) && (r.Invoice == "" || r.Invoice == inv.Id())
		if !mine || r.Invoice == inv.Id() {
			return false
		}
		r.Invoice = inv.Id()
		return true
	}); err != nil {
		return nil, saleRefusal{saleUnavailable, "the payment could not be recorded; try again"}
	}
	if !mine {
		return nil, saleRefusal{saleHeld, fmt.Sprintf("receipt %s already settled another payment", strings.TrimPrefix(payment, "wire:"))}
	}
	sub, err := openPlan(ctx, db, org, inv, o)
	if err != nil {
		return nil, err
	}
	inv.SubscriptionId, inv.PeriodStart, inv.PeriodEnd = sub.Id(), sub.PeriodStart, sub.PeriodEnd
	for i := range inv.LineItems {
		inv.LineItems[i].PeriodStart, inv.LineItems[i].PeriodEnd = sub.PeriodStart, sub.PeriodEnd
	}
	if err := inv.MarkPaid(string(processor.Wire), payment); err != nil {
		return nil, saleRefusal{saleHeld, err.Error()}
	}
	inv.AmountPaid = in.AmountCents
	if !in.ReceivedAt.IsZero() {
		inv.PaidAt = in.ReceivedAt
	}
	o.Received = in.AmountCents
	o.keep(inv)
	if err := inv.Update(); err != nil {
		return nil, saleRefusal{saleUnavailable, "the invoice could not be written; try again"}
	}
	return paid(ctx, db, org, inv, o, payment)
}

// paid credits a paid order's starting balance (endow) and answers it. It is
// the last step of SettleInvoice and all of its retry.
func paid(ctx context.Context, db *datastore.Datastore, org *organization.Organization, inv *billinginvoice.BillingInvoice, o *order, payment string) (*Settled, error) {
	po, err := endow(ctx, nil, org, db, inv.Currency, payment)
	if err != nil {
		return nil, err
	}
	sub, err := opened(db, inv.UserId, org.TestMode(), "invoice:"+inv.Id())
	if err != nil || sub == nil {
		return nil, saleRefusal{saleUnavailable, "the subscription could not be read; try again"}
	}
	out := &Settled{
		Order: orderView(inv, o, nil, sub), Payment: payment, SubscriptionID: sub.Id(), ReceivedCents: o.Received,
		BalanceCents: po.Credit, BalanceID: po.Deposit, Reopened: o.Reopened != nil,
	}
	if d := o.Received - inv.AmountDue; d < 0 {
		out.ShortCents = -d
	} else {
		out.OverCents = d
	}
	return out, nil
}

// VoidOrder voids an order's open invoice, activating nothing — or, under net
// terms, ending the plan the order opened — and keeps why. A paid invoice is
// refunded, never voided; a void one answers as it is.
func VoidOrder(ctx context.Context, org *organization.Organization, id, reason string) (*InvoiceOrder, error) {
	if org == nil {
		return nil, errors.New("invoice: no organization")
	}
	db := datastore.New(org.Namespaced(ctx))
	lease, err := holdInvoice(db, id)
	if err != nil {
		return nil, err
	}
	defer lease.Release()
	inv, o, err := loadOrder(db, id)
	if err != nil {
		return nil, err
	}
	switch inv.Status {
	case billinginvoice.Void:
		return orderView(inv, o, nil, nil), nil
	case billinginvoice.Paid:
		return nil, saleRefusal{saleHeld, fmt.Sprintf("invoice %s is paid: refund it instead", inv.NumberStr)}
	}
	if err := inv.MarkVoid(); err != nil {
		return nil, saleRefusal{saleHeld, err.Error()}
	}
	o.Reason = strings.TrimSpace(reason)
	o.keep(inv)
	if err := inv.Update(); err != nil {
		return nil, saleRefusal{saleUnavailable, "the invoice could not be written; try again"}
	}
	if sub, err := opened(db, inv.UserId, org.TestMode(), "invoice:"+inv.Id()); err == nil && sub != nil && sub.Status != subscription.Canceled {
		if err := engine.CancelSubscription(sub, false); err == nil {
			_ = sub.Update()
		}
	}
	return orderView(inv, o, nil, nil), nil
}

// RefundOrder gives back amount of a paid order's wire, under ref (the bank's
// reference for the refund): as a card sale's refund is (takeOrder), the starting
// balance first — netted from a credit not yet decided, taken from the wallet
// after — and the rest recorded on the invoice; a refund of the whole ends the
// period it paid (periodPaid). It never gives back more than was paid, the
// balance's part counted (refunded), and the same ref again changes nothing.
func RefundOrder(ctx context.Context, org *organization.Organization, id string, amount int64, ref string) (*InvoiceOrder, error) {
	ref = strings.TrimSpace(ref)
	switch {
	case org == nil:
		return nil, errors.New("invoice: no organization")
	case ref == "":
		return nil, saleRefusal{saleRefused, "reference is required: the bank's reference for the refund"}
	case amount <= 0:
		return nil, saleRefusal{saleRefused, "amountCents is required"}
	}
	db := datastore.New(org.Namespaced(ctx))
	inv, o, err := loadOrder(db, id)
	if err != nil {
		return nil, err
	}
	if inv.Status != billinginvoice.Paid {
		return nil, saleRefusal{saleHeld, fmt.Sprintf("invoice %s is %s: only a paid invoice is refunded", inv.NumberStr, inv.Status)}
	}
	lease, held, err := holdPayment(db, inv.PaymentRef)
	switch {
	case err != nil:
		return nil, saleRefusal{saleUnavailable, "billing could not be reached; try again"}
	case !held:
		return nil, saleRefusal{saleHeld, "the payment is being changed; try again in a moment"}
	}
	defer lease.Release()
	where, found, err := paymentorg.Get(inv.PaymentRef)
	if err != nil || !found || inv.GetById(inv.Id()) != nil {
		return nil, saleRefusal{saleUnavailable, "the payment could not be read; try again"}
	}
	// Bounded under the payment's lease, so two refunds read one another.
	if left := inv.AmountPaid - refunded(inv, where); where.Took("refund:"+ref) == nil && amount > left {
		return nil, saleRefusal{saleRefused, fmt.Sprintf("invoice %s holds %s to refund", inv.NumberStr, fmtAmount(inv.Currency, left))}
	}
	if err := takeOrder(ctx, db, where, "refund.wire", "refund:"+ref, ref, inv.PaymentRef, currency.Cents(amount), inv.Currency, "", 0, time.Time{}); err != nil {
		return nil, saleRefusal{saleUnavailable, err.Error()}
	}
	if err := inv.GetById(inv.Id()); err != nil {
		return nil, saleRefusal{saleUnavailable, "the invoice could not be read; try again"}
	}
	return orderView(inv, o, nil, nil), nil
}

// refunded is what refunds gave back of an order's wire. Its invoice holds the
// starting balance beside the seats, and a refund takes that balance first, on
// the payment's record (takeOrder), recording only the rest on the invoice; so
// both are counted, never past what was paid.
func refunded(inv *billinginvoice.BillingInvoice, po *paymentorg.PaymentOrg) int64 {
	return min(inv.Refunded()+po.Refunded(), inv.AmountPaid)
}

// Expired is an order's invoice the sweep voided: unpaid past its due date and
// grace.
type Expired struct {
	Org   string        `json:"org"`
	Order *InvoiceOrder `json:"order"`
}

// ExpireInvoices voids every order invoice in every org unpaid past its due date
// and grace at now (VoidOrder), and answers them, so the caller tells their
// buyers. One that cannot be voided is logged and left for the next sweep.
func ExpireInvoices(ctx context.Context, now time.Time) ([]Expired, error) {
	orgs := make([]*organization.Organization, 0)
	if _, err := organization.Query(datastore.New(ctx)).GetAll(&orgs); err != nil {
		return nil, err
	}
	out := make([]Expired, 0)
	for _, org := range orgs {
		db := datastore.New(org.Namespaced(ctx))
		invs := make([]*billinginvoice.BillingInvoice, 0)
		if _, err := billinginvoice.Query(db).Filter("Status=", string(billinginvoice.Open)).Filter("PaymentMethod=", string(processor.Wire)).GetAll(&invs); err != nil {
			log.Error("invoice expiry: the open invoices of %s could not be read: %v", org.Name, err)
			continue
		}
		for _, inv := range invs {
			o, ok := orderOf(inv)
			if !ok || o.VoidAt.IsZero() || now.Before(o.VoidAt) {
				continue
			}
			view, err := VoidOrder(ctx, org, inv.Id(), expiry)
			if err != nil {
				log.Error("invoice expiry: invoice %s of %s was not voided: %v", inv.Id(), org.Name, err)
				continue
			}
			out = append(out, Expired{Org: org.Name, Order: view})
		}
	}
	return out, nil
}

// Order is an order's invoice in org's books as staff read it: as its buyer reads
// it, with how to pay it while it is open (the bank read now) and the plan it
// opened, and the payment that paid it. It mints no link.
func Order(ctx context.Context, org *organization.Organization, id string) (*InvoiceOrder, error) {
	if org == nil {
		return nil, errors.New("invoice: no organization")
	}
	db := datastore.New(org.Namespaced(ctx))
	inv, o, err := loadOrder(db, strings.TrimSpace(id))
	if err != nil {
		return nil, err
	}
	return present(ctx, db, org, inv, o)
}

// Orders is org's order invoices, newest first: those of status when it names one
// ("open", "paid", "void"), else every one. A list reads no bank and no plan; Order
// reads one invoice whole.
func Orders(ctx context.Context, org *organization.Organization, status string) ([]*InvoiceOrder, error) {
	if org == nil {
		return nil, errors.New("invoice: no organization")
	}
	q := billinginvoice.Query(datastore.New(org.Namespaced(ctx))).Filter("PaymentMethod=", string(processor.Wire))
	if s := strings.ToLower(strings.TrimSpace(status)); s != "" {
		q = q.Filter("Status=", s)
	}
	invs := make([]*billinginvoice.BillingInvoice, 0)
	if _, err := q.GetAll(&invs); err != nil {
		return nil, saleRefusal{saleUnavailable, "the invoices could not be read; try again"}
	}
	out := make([]*InvoiceOrder, 0, len(invs))
	for _, inv := range invs {
		if o, ok := orderOf(inv); ok {
			out = append(out, orderView(inv, o, nil, nil))
		}
	}
	slices.SortFunc(out, func(a, b *InvoiceOrder) int { return b.IssuedAt.Compare(a.IssuedAt) })
	return out, nil
}

// InvoiceLink mints another link to an order's invoice in org's books, for a
// reader of the org who lost the first.
func InvoiceLink(ctx context.Context, org *organization.Organization, id string) (string, error) {
	if org == nil {
		return "", errors.New("invoice: no organization")
	}
	inv, _, err := loadOrder(datastore.New(org.Namespaced(ctx)), id)
	if err != nil {
		return "", err
	}
	link, err := invoicelink.New(org.Name, inv.Id(), org.TestMode())
	if err != nil {
		return "", saleRefusal{saleUnavailable, "the link could not be written; try again"}
	}
	return link, nil
}

// Hosted is an order's invoice as anyone holding its link reads it: the order —
// what it is for, when it is due, and while it is open how to pay it — and who
// bills whom. The order is nested, as cloud's client.HostedInvoice and the pay
// page read it. It never carries the buyer's address or the receipt that paid it.
type Hosted struct {
	Order         *InvoiceOrder `json:"order"`
	Issuer        string        `json:"issuer"`
	IssuerAddress string        `json:"issuerAddress,omitempty"`
	BillTo        string        `json:"billTo"`
}

// HostedInvoice reads the order invoice a link shows, on the brand it is read on:
// a link is read only on the brand that issued its invoice. An unknown link, or
// one read on another brand, is a miss, never a hint that one exists.
func HostedInvoice(ctx context.Context, link, brand string) (*Hosted, error) {
	org, inv, o, err := linked(ctx, link, brand)
	if err != nil {
		return nil, err
	}
	var pay *wirePay
	if inv.Status == billinginvoice.Open {
		if pay, err = payOf(ctx, inv, o); err != nil {
			return nil, err
		}
	}
	view := orderView(inv, o, pay, nil)
	view.Email, view.Payment = "", ""
	is := issuerFor(view.Brand)
	return &Hosted{Order: view, Issuer: is.legal, IssuerAddress: is.address, BillTo: billedName(org, inv)}, nil
}

// HostedInvoicePDF renders the order invoice a link shows on the brand it is read
// on, with how to pay it while it is open. It bills the org by name and prints no
// buyer's address: the address is the buyer's sign-in, never one they chose to
// print, and a link travels.
func HostedInvoicePDF(ctx context.Context, link, brand string) (*Document, error) {
	org, inv, o, err := linked(ctx, link, brand)
	if err != nil {
		return nil, err
	}
	var pay *wirePay
	if inv.Status == billinginvoice.Open {
		if pay, err = payOf(ctx, inv, o); err != nil {
			return nil, err
		}
	}
	inv.CustomerEmail = ""
	return &Document{Filename: inv.NumberStr, Body: renderInvoicePDF(inv, billedName(org, inv), checkout.BrandSlugForHost(o.Host), pay)}, nil
}

// linked resolves a link to the order invoice it shows, when brand issued it.
func linked(ctx context.Context, link, brand string) (*organization.Organization, *billinginvoice.BillingInvoice, *order, error) {
	l, found, err := invoicelink.Find(link)
	switch {
	case err != nil:
		return nil, nil, nil, saleRefusal{saleUnavailable, "the invoice could not be read; try again"}
	case !found:
		return nil, nil, nil, saleRefusal{saleMissing, "invoice not found"}
	}
	org, err := orgNamed(ctx, l.Org)
	if err != nil {
		return nil, nil, nil, saleRefusal{saleMissing, "invoice not found"}
	}
	inv, o, err := loadOrder(datastore.New(org.Namespaced(ctx)), l.Invoice)
	if err != nil {
		return nil, nil, nil, err
	}
	if !strings.EqualFold(checkout.BrandSlugForHost(o.Host), strings.TrimSpace(brand)) {
		return nil, nil, nil, saleRefusal{saleMissing, "invoice not found"}
	}
	return org, inv, o, nil
}

// billedName is who an invoice bills: the org's name as it states it.
func billedName(org *organization.Organization, inv *billinginvoice.BillingInvoice) string {
	if org.FullName != "" {
		return org.FullName
	}
	return org.Name
}

// wirePay is how an open order invoice is paid: the receiving bank, the
// reference, and when it is voided if unpaid.
type wirePay struct {
	wire   WireInstructions
	voidAt time.Time
}

// payOf reads the bank an order's wire is sent to, now, with its reference.
func payOf(ctx context.Context, inv *billinginvoice.BillingInvoice, o *order) (*wirePay, error) {
	w, err := WireFor(ctx, o.Host, inv.UserId)
	if err != nil {
		log.Error("invoice %s: no bank receives a wire on %q: %v", inv.Id(), o.Host, err)
		return nil, saleRefusal{saleUnavailable, "payment by bank transfer is not set up here"}
	}
	w.Reference, w.Memo = o.Reference, o.Reference
	return &wirePay{wire: w, voidAt: o.VoidAt}, nil
}

// steps are how to pay, one field to a line so each copies on its own: the amount
// and the date, the reference to send exactly, then the bank, then what starts
// when and what happens if it is not paid.
func (p *wirePay) steps(amount, due string) []string {
	w := p.wire
	out := []string{
		"Amount due: " + amount,
		"Due date: " + due,
		"Reference: " + w.Reference,
		"Include this reference exactly, so we can match your payment.",
		"Bank: " + w.BankName,
	}
	if w.BankAddress != "" {
		out = append(out, "Bank address: "+w.BankAddress)
	}
	out = append(out, "Account name: "+w.AccountName)
	if w.AccountNumber != "" {
		out = append(out, "Account number: "+w.AccountNumber)
	}
	if w.RoutingNumber != "" {
		out = append(out, "Routing number: "+w.RoutingNumber)
	}
	if w.IBAN != "" {
		out = append(out, "IBAN: "+w.IBAN)
	}
	if w.SwiftCode != "" {
		out = append(out, "SWIFT: "+w.SwiftCode)
	}
	return append(out, InvoiceNotice, unpaidText(p.voidAt))
}
