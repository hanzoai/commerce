package billing

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"hanzo.ai/commerce/billing/creditledger"
	"hanzo.ai/commerce/billing/engine"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/mintauth"
	"hanzo.ai/commerce/models/billingevent"
	"hanzo.ai/commerce/models/billinginvoice"
	"hanzo.ai/commerce/models/dispute"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/paymentorg"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/models/transaction"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/util/nscontext"

	// Blank-import the provider barrel so every provider's init() registers
	// with processor.Global() before HandleProviderWebhook runs. Without this
	// the global registry is empty and tryValidateWebhook can never reach any
	// provider's ValidateWebhook (the per-org payment.ProcessorsForOrg path is
	// separate and unaffected). This is the single owning import for the
	// generic webhook dispatcher; do not scatter barrel imports elsewhere.
	_ "hanzo.ai/commerce/payment/providers"
)

// pickSignatureHeader returns the signature header for the given provider.
// We check the most common header names regardless of hint so a misconfigured
// Stripe endpoint (e.g. /webhooks/paypal) still validates correctly.
func pickSignatureHeader(h http.Header, providerHint string) string {
	candidates := []string{
		"Stripe-Signature",
		"X-Square-Hmacsha256-Signature", // Square (HMAC-SHA256 over notificationURL+body)
		"Paypal-Transmission-Sig",
		"X-Adyen-Signature",
		"X-Paypal-Auth-Algo",
		"X-CC-Webhook-Signature", // Coinbase Commerce
		"X-Webhook-Signature",    // Hanzo MPC (hex HMAC-SHA256 over the raw body)
		"X-Signature",
	}
	if providerHint != "" {
		// Try a provider-specific guess first.
		switch providerHint {
		case "stripe":
			if v := h.Get("Stripe-Signature"); v != "" {
				return v
			}
		case "square":
			if v := h.Get("X-Square-Hmacsha256-Signature"); v != "" {
				return v
			}
		case "paypal":
			if v := encodePayPalWebhookHeaders(h); v != "" {
				return v
			}
		case "coinbase":
			if v := h.Get("X-CC-Webhook-Signature"); v != "" {
				return v
			}
		case "mpc":
			if v := h.Get("X-Webhook-Signature"); v != "" {
				return v
			}
		}
	}
	for _, name := range candidates {
		if v := h.Get(name); v != "" {
			if name == "Paypal-Transmission-Sig" {
				return encodePayPalWebhookHeaders(h)
			}
			return v
		}
	}
	return ""
}

// isClawbackEvent reports whether an event returns a settled payment's money to the
// payer, or reports a dispute of it: a refund, or a dispute's creation or change of
// state (Square's dispute.state.updated, once named dispute.state.changed).
func isClawbackEvent(eventType string) bool {
	switch eventType {
	case "refund.created", "refund.updated", "dispute.created", "dispute.state.updated", "dispute.state.changed", "dispute.updated":
		return true
	default:
		return false
	}
}

// applyClawbackEvent takes a refunded or disputed payment's money back out of the
// wallet it credited, and gives a dispute's back when the merchant wins it. A payment
// that paid an invoice credited no wallet: the invoice records the refund, or every
// state the dispute reports, instead, and the period it paid for reads as its
// payment now stands.
//
// The org and the wallet are the ones the payment's own receipt names — found through
// the payment index (models/paymentorg), since the callback names only the payment —
// never the request's org. A refund acts once it has COMPLETED. A dispute moves money
// only while the processor withholds the funds (dispute.Withholds — a chargeback, or
// one lost or accepted; an inquiry holds none) and gives it back when it is WON. Every
// dispute report is ordered by the dispute's version, else its updated_at, and one
// older than the report already recorded changes nothing. The ledger posts each once
// per refund or dispute id, and never takes back more than the payment brought in.
func applyClawbackEvent(ctx context.Context, booked *datastore.Datastore, org *organization.Organization, event *processor.WebhookEvent) error {
	if event.Data == nil {
		return nil
	}
	if excess, _ := event.Data[excessRefund].(bool); excess {
		return nil // the invoice is paid in full: this only returned an overpayment
	}
	obj := unwrapObject(event.Data, "refund")
	paymentID := stringField(obj, "payment_id")
	isDispute := strings.HasPrefix(event.Type, "dispute.")
	state, version, at := "", int64(0), time.Time{}
	if isDispute {
		obj = unwrapObject(event.Data, "dispute")
		paymentID = stringField(obj, "payment_id")
		if paymentID == "" {
			if dp, ok := obj["disputed_payment"].(map[string]interface{}); ok {
				paymentID = stringField(dp, "payment_id")
			}
		}
		state = strings.ToUpper(stringField(obj, "state"))
		version, _ = numberField(obj, "version")
		at, _ = time.Parse(time.RFC3339, stringField(obj, "updated_at"))
	} else if st := stringField(obj, "status"); !strings.EqualFold(st, "COMPLETED") {
		return nil
	}
	id := stringField(obj, "id")
	amount, cur := settlementAmount(obj)
	// What moves wallet money: a refund, funds a dispute withholds, a dispute won.
	won := state == dispute.StateWon
	moves := won || (amount > 0 && (!isDispute || dispute.Withholds(state)))
	// What is recorded: a refund, and any state a dispute reports.
	records := (!isDispute && amount > 0) || state != ""
	if paymentID == "" || id == "" || !records {
		return nil
	}
	where, found, err := paymentorg.Get(paymentID)
	if err == nil && !found {
		// The index is the way back to the payment's books. Without it, the books
		// of the org whose account delivered this are searched for what the payment
		// wrote, and the index is written again from them (traced).
		where, found, err = traced(booked, org, paymentID)
	}
	if err != nil {
		return fmt.Errorf("%s %s: the payment index could not be read: %w", event.Type, id, err)
	}
	if !found {
		if moves {
			log.Error("RECONCILE: %s %s concerns payment %s, which no receipt recorded — settle it by hand", event.Type, id, paymentID)
		}
		return nil
	}
	if event.Org != "" && event.Org != where.Org {
		// An account that belongs to one org reports on its own payments only.
		log.Error("RECONCILE: %s %s from %s's account names payment %s, whose receipt is %s's — refused", event.Type, id, event.Org, paymentID, where.Org)
		return nil
	}
	db := datastore.New(nscontext.WithNamespace(ctx, where.Org))
	kind := "refund"
	if isDispute {
		kind = "dispute"
	}
	ref := kind + ":" + id

	// ONE CHANGE TO A PAYMENT AT A TIME. What a refund takes is decided from what
	// earlier ones took, and the credit of an order's starting balance from what
	// they all took, so each is read and written under the payment's lease: two
	// refunds delivered together are applied one after the other, and one that
	// finds it held past paymentWait answers an error, which the processor
	// redelivers.
	lease, held, err := holdPayment(db, paymentID)
	switch {
	case err != nil:
		return fmt.Errorf("%s %s on payment %s: the payment could not be held: %w", event.Type, id, paymentID, err)
	case !held:
		return fmt.Errorf("%s %s on payment %s: another change to the payment is being recorded", event.Type, id, paymentID)
	}
	defer lease.Release()
	if where, found, err = paymentorg.Get(paymentID); err != nil || !found {
		return fmt.Errorf("%s %s: payment %s could not be read again: %v", event.Type, id, paymentID, err)
	}
	if where.Sale && where.Invoice == "" {
		// A sale's payment paid an invoice, never a wallet: the record names it once
		// the sale wrote it, and until then it is read from the sale's books.
		if where.Invoice, err = paidInvoice(db, paymentID); err != nil {
			return fmt.Errorf("%s %s on payment %s: %w", event.Type, id, paymentID, err)
		}
	}
	if where.Balance > 0 {
		return takeOrder(ctx, db, where, event.Type, ref, id, paymentID, amount, cur, state, version, at)
	}
	if where.Sale && where.Invoice == "" {
		log.Error("RECONCILE: %s %s concerns payment %s, whose sale has not recorded its invoice yet; the delivery stays open until it does", event.Type, id, paymentID)
		return fmt.Errorf("%s %s on payment %s: the sale has not recorded its invoice yet", event.Type, id, paymentID)
	}
	if where.Invoice != "" {
		// A payment that paid an invoice credited no wallet: the invoice records
		// the refund, or every state a dispute reports.
		if isDispute {
			err = engine.RecordDispute(db, where.Invoice, state, version, at)
		} else {
			err = engine.RecordRefund(db, where.Invoice, id, int64(amount))
		}
		if err := invoiced(err, event.Type, id, paymentID, where); err != nil {
			return err
		}
		// A sale's payment that is refunded, or that a dispute withholds, stops the
		// automatic reload the sale switched on, as a reload's own payment does.
		if moves && !won {
			stopReload(ctx, where.Org, where.Subject, event.Type+" "+id)
		}
		return nil
	}
	if isDispute {
		latest, err := engine.RecordPaymentDispute(paymentID, state, version, at)
		if err != nil {
			return fmt.Errorf("%s %s on payment %s: the dispute's state was not recorded: %w", event.Type, id, paymentID, err)
		}
		if !latest {
			return nil // an earlier report than the one recorded moves nothing
		}
	}
	// A payment to a wallet that is refunded, or that a dispute withholds, stops
	// that wallet's automatic reload: its card is not charged off-session again
	// until the payer switches the rule back on.
	if moves && !won {
		stopReload(ctx, where.Org, where.Subject, event.Type+" "+id)
	}
	if !moves {
		return nil
	}
	// A payment paid in the buyer's currency against a quote was credited in dollars:
	// what is refunded or withheld in the buyer's currency is taken back as its
	// proportional share of that credit, never the foreign figure read as dollars, and
	// never more than the credit less what earlier ones took.
	take := int64(amount)
	if where.PaidCurrency != "" && where.PaidCents > 0 && strings.EqualFold(string(cur), where.PaidCurrency) {
		total, own, _, cerr := claimed(db, where.Subject, paymentID, ref)
		if cerr != nil {
			return fmt.Errorf("%s %s on payment %s: what earlier ones took could not be read: %w", event.Type, id, paymentID, cerr)
		}
		take = quotedShare(where.CreditCents, int64(amount), where.PaidCents)
		if own > 0 {
			take = own // this one was applied before: the redelivery posts what was recorded
		} else {
			take = min(take, where.CreditCents-total)
		}
		cur = currency.USD
		if take <= 0 && !won {
			return nil
		}
	}
	return clawback(ctx, db, creditledger.ClawbackInput{
		Org: where.Org, Subject: where.Subject, Payment: paymentID,
		Ref: ref, AmountCents: take, Reason: event.Type + " " + id, Test: where.Test,
	}, cur, won)
}

// quotedShare is the part of a credit that a refund of `refunded` takes back, when the
// payment was `paid` in the buyer's currency and credited `credit` in the wallet's:
// credit * refunded / paid, to the nearest cent, never more than the credit. A full
// refund is the whole credit exactly.
func quotedShare(credit, refunded, paid int64) int64 {
	if credit <= 0 || refunded <= 0 || paid <= 0 {
		return 0
	}
	if refunded >= paid {
		return credit
	}
	return min((credit*refunded+paid/2)/paid, credit)
}

// takeOrder applies a refund or a dispute to an organization's order: one payment
// that paid its seats' invoice and bought its starting balance. It is taken back
// from the starting balance FIRST, because that part is spendable, up to what the
// balance still holds (paymentorg.PaymentOrg.Left); what a refund returns beyond it
// is the invoice's, and a dispute is the whole payment's, so the invoice records
// every state it reports.
//
// What a refund or a dispute takes is recorded on the payment's record once, by its
// ref, whether or not the balance is credited yet, and in the same swap that reads
// whether the credit is decided (endow). Taken before, the credit nets against it
// and the wallet is not touched; taken after, it is taken out of the wallet, after
// landing the credit it takes from if that had not landed yet, so a take is never
// posted against money the ledger does not hold. A dispute won gives back what its
// loss took, the same way. The caller holds the payment's lease.
func takeOrder(ctx context.Context, db *datastore.Datastore, where *paymentorg.PaymentOrg, what, ref, id, paymentID string, amount currency.Cents, cur currency.Type, state string, version int64, at time.Time) error {
	isDispute := state != ""
	won := state == dispute.StateWon
	withholds := amount > 0 && (!isDispute || dispute.Withholds(state))
	if isDispute {
		if where.Invoice != "" {
			if err := invoiced(engine.RecordDispute(db, where.Invoice, state, version, at), what, id, paymentID, where); err != nil {
				return err
			}
		}
		latest, err := engine.RecordPaymentDispute(paymentID, state, version, at)
		if err != nil {
			return fmt.Errorf("%s %s on payment %s: the dispute's state was not recorded: %w", what, id, paymentID, err)
		}
		if !latest {
			return nil // an earlier report than the one recorded moves nothing
		}
	}
	var t paymentorg.Take
	po, _, err := paymentorg.Change(paymentID, func(r *paymentorg.PaymentOrg) bool {
		got := r.Took(ref)
		switch {
		case got != nil:
			t = *got
			if !won || got.Restored {
				return false
			}
			got.Restored = true
			return true
		case won || !withholds:
			t = paymentorg.Take{}
			return false
		}
		t = paymentorg.Take{Ref: ref, Cents: min(int64(amount), r.Left()), Moved: r.Credited}
		r.Takes = append(r.Takes, t)
		return true
	})
	if err != nil {
		return fmt.Errorf("%s %s on payment %s: what it takes of the starting balance was not recorded: %w", what, id, paymentID, err)
	}
	if !isDispute && int64(amount) > t.Cents {
		rest := int64(amount) - t.Cents
		if where.Invoice == "" {
			// The take is recorded; the rest waits for the sale to write its invoice,
			// and the processor delivers this again.
			return fmt.Errorf("%s %s returns %d of payment %s beyond its starting balance, and the sale has not recorded its invoice yet", what, id, rest, paymentID)
		}
		if err := invoiced(engine.RecordRefund(db, where.Invoice, id, rest), what, id, paymentID, where); err != nil {
			return err
		}
	}
	// A sale's payment that is refunded, or that a dispute withholds, stops the
	// automatic reload the sale switched on, as a reload's own payment does.
	if withholds && !won {
		stopReload(ctx, where.Org, where.Subject, what+" "+id)
	}
	if t.Cents <= 0 || !t.Moved {
		// Nothing taken, or taken while the credit was undecided: a refund is netted
		// from the credit and a dispute's take is moved when the credit is decided
		// (Decide), so the wallet holds none of it yet.
		return nil
	}
	if won {
		// What the loss took from the wallet is given back, once.
		return clawback(ctx, db, creditledger.ClawbackInput{
			Org: where.Org, Subject: where.Subject, Payment: paymentID,
			Ref: ref, AmountCents: t.Cents, Reason: what + " " + id, Test: where.Test,
		}, cur, true)
	}
	// Taken after the credit was decided: the credit lands first if it had not,
	// so the take has the money it takes back in both books, then every take
	// moved to the wallet is taken from it, this one included, once each.
	var payer *organization.Organization
	if po.Credit > 0 && po.Deposit == "" {
		if payer, err = orgNamed(ctx, where.Org); err != nil {
			return fmt.Errorf("%s %s on payment %s: %w", what, id, paymentID, err)
		}
	}
	if _, err := land(ctx, nil, payer, db, cur, po, paymentID); err != nil {
		return fmt.Errorf("%s %s on payment %s: what it takes was not taken from the wallet: %w", what, id, paymentID, err)
	}
	return nil
}

// paidInvoice is the invoice a sale's payment paid, read from the sale's books and
// written onto the payment's record; "" while the sale has not recorded it.
func paidInvoice(db *datastore.Datastore, paymentID string) (string, error) {
	inv := billinginvoice.New(db)
	found, err := inv.Query().Filter("PaymentRef=", paymentID).Get()
	if err != nil || !found {
		return "", err
	}
	if _, _, err := paymentorg.Change(paymentID, func(r *paymentorg.PaymentOrg) bool {
		if r.Invoice != "" {
			return false
		}
		r.Invoice = inv.Id()
		return true
	}); err != nil {
		return "", err
	}
	return inv.Id(), nil
}

// invoiced is what recording a refund or a dispute on the invoice a payment paid
// answered: nothing to do on success; a RECONCILE for an invoice these books do not
// hold, which redelivering cannot make appear; an error for anything else.
func invoiced(err error, what, id, paymentID string, where *paymentorg.PaymentOrg) error {
	switch {
	case errors.Is(err, datastore.ErrNoSuchEntity):
		log.Error("RECONCILE: %s %s on payment %s names invoice %s in %s, which does not exist — record it by hand", what, id, paymentID, where.Invoice, where.Org)
	case err != nil:
		return fmt.Errorf("%s %s on payment %s did not reach invoice %s in %s: %w", what, id, paymentID, where.Invoice, where.Org, err)
	}
	return nil
}

// clawback takes back from the wallet a payment credited, or, for a dispute won, gives
// back what its loss took: commerce's own books first (clawLocal) — without a host
// ledger they are the balance, and with one they are commerce's record of the same
// money, as the settlement's local receipt is — then the host's.
//
// THE THREE THINGS A REFUND IS KEPT APART. The processor's refund moves money at the
// processor and is only read here. The credit reversal is this function: it posts to
// the ledger the units the payment credited, and never more than that credit less what
// earlier refunds and disputes already reversed, however many arrive and whatever
// each states (a dispute lost after a refund takes only what is left). A won dispute
// gives back exactly what its loss reversed. Processor fees are never netted into
// either. And units the wallet had already spent are neither netted nor dropped: the
// reversal posts in full (the ledger may go below zero, the money being gone either
// way) and the part the wallet could not cover is recorded on its own, once, as a
// refund.unrecovered event and a RECONCILE line.
func clawback(ctx context.Context, db *datastore.Datastore, in creditledger.ClawbackInput, cur currency.Type, won bool) error {
	posted, known, err := clawLocal(db, in, cur, won)
	if err != nil {
		return fmt.Errorf("%s on payment %s for %s/%s was not recorded: %w", in.Reason, in.Payment, in.Org, in.Subject, err)
	}
	if known {
		// Commerce's books hold the payment's credit and what has been taken from it:
		// the host ledger is asked for that, not for the figure the event stated.
		if posted <= 0 {
			return nil // nothing left to reverse, or nothing of this loss to give back
		}
		in.AmountCents = posted
	}
	if led := creditledger.Get(); led != nil {
		if won {
			if _, err := led.Restore(ctx, in); err != nil {
				return fmt.Errorf("%s on payment %s for %s/%s did not post: %w", in.Reason, in.Payment, in.Org, in.Subject, err)
			}
			return nil
		}
		unrecovered(ctx, db, led, in, cur)
		if _, err := led.Clawback(ctx, in); err != nil {
			return fmt.Errorf("%s on payment %s for %s/%s did not post: %w", in.Reason, in.Payment, in.Org, in.Subject, err)
		}
	}
	return nil
}

// unrecovered records, before a reversal posts and once per ref, how much of it the
// wallet could not cover because the units were spent. It reads the wallet as it
// stands before THIS reversal, so a redelivery (which finds the record) never judges
// the wallet again after the reversal has already drawn on it. Nothing is recorded for
// a reversal the wallet covers.
func unrecovered(ctx context.Context, db *datastore.Datastore, led creditledger.CreditLedger, in creditledger.ClawbackInput, cur currency.Type) {
	for _, typ := range []string{"refund.unrecovered", "refund.covered"} {
		if held, err := billingevent.Query(db).Filter("Type=", typ).Filter("ObjectId=", in.Ref).Count(); err == nil && held > 0 {
			return
		}
	}
	bal, err := led.Balance(ctx, in.Org, in.Subject, string(cur), in.Test)
	if err != nil {
		log.Warn("refund %s: the wallet could not be read, so whether it covers the reversal is not recorded: %v", in.Ref, err)
		return
	}
	short := max(in.AmountCents-max(bal, 0), 0)
	typ := "refund.covered"
	if short > 0 {
		typ = "refund.unrecovered"
		log.Error("RECONCILE: %s took back %d from payment %s for %s/%s, whose wallet held %d: %d units were already spent and are unrecovered — a receivable to settle", in.Ref, in.AmountCents, in.Payment, in.Org, in.Subject, max(bal, 0), short)
	}
	evt := billingevent.New(db)
	evt.Type, evt.ObjectType, evt.ObjectId, evt.CustomerId = typ, "clawback", in.Ref, in.Subject
	evt.Livemode = !in.Test
	evt.Data = map[string]interface{}{
		"payment": in.Payment, "subject": in.Subject, "org": in.Org, "reason": in.Reason,
		"reversedCents": in.AmountCents, "walletCents": max(bal, 0), "shortfallCents": short,
	}
	if err := evt.Create(); err != nil {
		log.Warn("refund %s: its accounting record was not written: %v", in.Ref, err)
	}
}

// claimed is what refunds and disputes of payment have taken back from subject in
// commerce's own books: in all, and by ref alone, and whether ref's take was given
// back (a dispute won).
func claimed(db *datastore.Datastore, subject, payment, ref string) (total, own int64, restored bool, err error) {
	rows := make([]*transaction.Transaction, 0)
	if _, err := transaction.Query(db).Filter("Tags=", "clawback:"+payment).GetAll(&rows); err != nil {
		return 0, 0, false, err
	}
	for _, r := range rows {
		switch {
		case r.Type == transaction.Withdraw && r.SourceId == subject:
			total += int64(r.Amount)
			if r.Notes == ref {
				own = int64(r.Amount)
			}
		case r.Type == transaction.Deposit && r.DestinationId == subject:
			total -= int64(r.Amount)
			restored = restored || r.Notes == "restore "+ref
		}
	}
	return total, own, restored, nil
}

// clawLocal records in commerce's own books what a refund or a dispute (in.Ref)
// takes back from the wallet a payment credited: a withdrawal of in.AmountCents,
// never more than the payment's deposits there less what earlier ones took, once
// per ref; or, for a dispute won, the deposit of what its loss took, once. Without
// a host ledger these books are the balance, so a refunded payment no longer stays
// spendable in them.
func clawLocal(db *datastore.Datastore, in creditledger.ClawbackInput, cur currency.Type, won bool) (posted int64, known bool, err error) {
	total, own, restored, err := claimed(db, in.Subject, in.Payment, in.Ref)
	if err != nil {
		return 0, false, err
	}
	t := transaction.New(db)
	t.Currency, t.Tags, t.Test = cur, "clawback:"+in.Payment, in.Test
	if won {
		if own == 0 {
			return 0, true, nil // this loss took nothing: there is nothing to give back
		}
		if restored {
			return own, true, nil
		}
		t.Type, t.DestinationId, t.DestinationKind = transaction.Deposit, in.Subject, transaction.IAMUserKind
		t.Amount, t.Notes = currency.Cents(own), "restore "+in.Ref
		// Giving back what these books took is not new money.
		t.SetContext(mintauth.WithAuthorized(t.Context()))
		return own, true, t.Create()
	}
	if own > 0 {
		return own, true, nil // this refund or dispute already took its part
	}
	deps := make([]*transaction.Transaction, 0)
	if _, err := transaction.Query(db).Filter("SourceId=", in.Payment).Filter("DestinationId=", in.Subject).GetAll(&deps); err != nil {
		return 0, false, err
	}
	paid := int64(0)
	for _, d := range deps {
		if d.Type == transaction.Deposit {
			paid += int64(d.Amount)
		}
	}
	if paid <= 0 {
		return 0, false, nil // these books hold no deposit of this payment: the event's figure stands
	}
	amount := min(in.AmountCents, paid-total)
	if amount <= 0 {
		return 0, true, nil
	}
	t.Type, t.SourceId, t.SourceKind = transaction.Withdraw, in.Subject, transaction.IAMUserKind
	t.Amount, t.Notes = currency.Cents(amount), in.Ref
	return amount, true, t.Create()
}

// traced finds a payment the index does not name in the books of the org whose
// account delivered its event — the invoice it paid, the deposit it made — and
// indexes it again from what they say: an order's payment did both, and the
// deposit is its credited starting balance. Nothing found answers found=false.
func traced(db *datastore.Datastore, org *organization.Organization, paymentID string) (*paymentorg.PaymentOrg, bool, error) {
	if db == nil || org == nil {
		return nil, false, nil
	}
	inv := billinginvoice.New(db)
	paid, err := inv.Query().Filter("PaymentRef=", paymentID).Get()
	if err != nil {
		return nil, false, err
	}
	dep := transaction.New(db)
	held, err := dep.Query().Filter("SourceId=", paymentID).Filter("Type=", transaction.Deposit).Get()
	if err != nil {
		return nil, false, err
	}
	switch {
	case paid && held && dep.DestinationId == inv.UserId:
		if err := paymentorg.Open(paymentID, org.Name, inv.UserId, "", strings.TrimSuffix(dep.SourceKind, "-payment"), int64(dep.Amount), org.TestMode()); err != nil {
			return nil, false, err
		}
		if _, _, err := paymentorg.Change(paymentID, func(r *paymentorg.PaymentOrg) bool {
			r.Invoice, r.Credited, r.Credit, r.Deposit = inv.Id(), true, int64(dep.Amount), dep.Id()
			return true
		}); err != nil {
			return nil, false, err
		}
	case paid:
		err = paymentorg.Put(paymentID, org.Name, inv.UserId, inv.Id(), 0, org.TestMode())
	case held:
		err = paymentorg.Put(paymentID, org.Name, dep.DestinationId, "", 0, org.TestMode())
	default:
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	log.Warn("payment %s: the index was missing and was written again from %s's books", paymentID, org.Name)
	return paymentorg.Get(paymentID)
}

func isFailureEvent(event *processor.WebhookEvent) bool {
	if event == nil {
		return false
	}
	if event.Type == "payment.failed" {
		return true
	}
	if event.Type == "payment.updated" && event.Data != nil {
		st := strings.ToUpper(strings.TrimSpace(stringField(unwrapObject(event.Data, "payment"), "status")))
		switch st {
		case "FAILED", "DENIED", "DECLINED", "CANCELED", "CANCELLED":
			return true
		}
	}
	return false
}

func failedPaymentID(event *processor.WebhookEvent) string {
	if event == nil || event.Data == nil {
		return ""
	}
	if lc := stringField(event.Data, "latest_charge"); lc != "" {
		return lc
	}
	if pay, ok := event.Data["payment"].(map[string]interface{}); ok && pay != nil {
		if id := firstNonEmpty(stringField(pay, "id"), stringField(pay, "payment_id")); id != "" {
			return id
		}
	}
	return firstNonEmpty(stringField(event.Data, "payment_id"), stringField(event.Data, "id"))
}

// revokeFailedInvoice marks an invoice whose capture/payment later failed as
// uncollectible/unpaid and transitions its subscription out of active unless
// another paid invoice covers the current period.
func revokeFailedInvoice(ctx context.Context, invDB *datastore.Datastore, where *paymentorg.PaymentOrg, invID, charge string, event *processor.WebhookEvent) error {
	inv := billinginvoice.New(invDB)
	if err := inv.GetById(invID); err != nil {
		return invoiced(err, event.Type, event.ID, charge, where)
	}
	if inv.PaymentRef != "" && inv.PaymentRef != charge {
		return nil
	}
	if inv.Status == billinginvoice.Paid || inv.AmountPaid > 0 {
		inv.Status = billinginvoice.Uncollectible
		inv.AmountPaid = 0
		inv.PaidAt = time.Time{}
		if inv.Metadata == nil {
			inv.Metadata = map[string]interface{}{}
		}
		inv.Metadata["failedPaymentRef"] = charge
		if reason := firstNonEmpty(stringField(event.Data, "paypal_event_type"), event.Type); reason != "" {
			inv.Metadata["failureReason"] = reason
		}
		if err := inv.Update(); err != nil {
			return fmt.Errorf("payment failure %s on invoice %s: %w", charge, inv.Id(), err)
		}
	}
	if inv.SubscriptionId != "" {
		sub := subscription.New(invDB)
		if err := sub.GetById(inv.SubscriptionId); err != nil {
			if !errors.Is(err, datastore.ErrNoSuchEntity) {
				return fmt.Errorf("payment failure %s on subscription %s: %w", charge, inv.SubscriptionId, err)
			}
		} else if (sub.Status == subscription.Active || sub.Status == subscription.Trialing) &&
			(sub.CurrentInvoiceId == inv.Id() || paysPeriod(inv, sub)) {
			// Unread invoices are not an unpaid period: the delivery is retried.
			pay, err := periodPaid(invDB, sub)
			if err != nil {
				return fmt.Errorf("payment failure %s on subscription %s: %w", charge, sub.Id(), err)
			}
			if pay.settled == "" {
				sub.Status = subscription.PastDue
				if !inv.PeriodStart.IsZero() && (sub.PeriodEnd.IsZero() || sub.PeriodEnd.After(inv.PeriodStart)) {
					sub.PeriodEnd = inv.PeriodStart
				}
				if err := sub.Update(); err != nil {
					return fmt.Errorf("payment failure %s update subscription %s: %w", charge, sub.Id(), err)
				}
			}
		}
		subject := sub.UserId
		if where != nil && where.Subject != "" {
			subject = where.Subject
		}
		if subject != "" && where != nil && where.Org != "" {
			stopReload(ctx, where.Org, subject, event.Type+" "+charge)
		}
	}
	return nil
}

// reverseFailedPayment takes back the credit of a payment the processor now reports failed,
// when one was posted, and revokes any paid invoice / active subscription backed by that
// failed payment ref. With no matching payment or invoice it does nothing.
func reverseFailedPayment(ctx context.Context, db *datastore.Datastore, org *organization.Organization, event *processor.WebhookEvent) error {
	charge := failedPaymentID(event)
	if charge == "" {
		return nil
	}
	where, found, err := paymentorg.Get(charge)
	if err == nil && !found {
		where, found, err = traced(db, org, charge)
	}
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	if event.Org != "" && where.Org != "" && event.Org != where.Org {
		log.Error("RECONCILE: %s %s from %s's account names failed payment %s, whose receipt is %s's — refused", event.Type, event.ID, event.Org, charge, where.Org)
		return nil
	}
	invDB := db
	if where.Org != "" {
		invDB = datastore.New(nscontext.WithNamespace(ctx, where.Org))
	}
	invID := where.Invoice
	if invID == "" {
		if invID, err = paidInvoice(invDB, charge); err != nil {
			return fmt.Errorf("payment failure %s invoice lookup: %w", charge, err)
		}
	}
	if invID != "" {
		if err := revokeFailedInvoice(ctx, invDB, where, invID, charge, event); err != nil {
			return err
		}
		if where.Balance <= 0 {
			return nil
		}
	} else if where.Sale && where.Balance <= 0 {
		return nil
	}
	amount, _ := numberField(event.Data, "amount")
	cur := stringField(event.Data, "currency")
	if amount <= 0 {
		if pay := unwrapObject(event.Data, "payment"); pay != nil {
			amt, c := settlementAmount(pay)
			amount = int64(amt)
			cur = string(c)
		}
	}
	failKey := "failed:" + firstNonEmpty(stringField(event.Data, "payment_intent"), charge)
	return applyClawbackEvent(ctx, db, org, &processor.WebhookEvent{
		ID: failKey, Type: "refund.created", Processor: event.Processor, Org: event.Org,
		Data: map[string]interface{}{
			"id": failKey, "payment_id": charge, "status": "COMPLETED",
			"amount": float64(amount), "currency": cur,
		},
	})
}
