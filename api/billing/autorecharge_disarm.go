package billing

import (
	"cmp"
	"context"
	stdjson "encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/billing/creditledger"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/events"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/autorecharge"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/paymentmethod"
	"hanzo.ai/commerce/models/paymentorg"
	"hanzo.ai/commerce/models/types/currency"
	jsonhttp "hanzo.ai/commerce/util/json/http"
	"hanzo.ai/commerce/util/nscontext"
)

// disarm switches off the rule the plan slug switched on for payer — or left
// waiting for a card — once payer no longer holds that plan: it was cancelled, now
// or at its period's end, or left for a plan with no reload. The rule stays on
// file switched off, at the figures the plan set; a rule the payer set themselves
// names no plan and is never touched. It never fails the act that called it.
func disarm(ctx context.Context, org *organization.Organization, payer, slug string) {
	if slug == "" {
		return
	}
	db := datastore.New(org.Namespaced(ctx))
	_, off, err := changeRule(db, payer, func(c *autorecharge.AutoRecharge) bool {
		if c.Plan != slug {
			return false
		}
		c.Enabled, c.Plan, c.Waiting = false, "", false
		return true
	})
	switch {
	case err != nil:
		log.Error("auto-recharge: the rule plan %q switched on for %q was not switched off: %v", slug, payer, err)
	case off:
		log.Info("auto-recharge: %q no longer holds plan %q; the rule it switched on is off", payer, slug)
	}
}

// follow renames, for payer, the rule plan from switched on to the plan to that
// the payer moved onto, so the rule is switched off when the payer no longer holds
// to (disarm). Its figures and whether it is on stay as they are: a move shows no
// terms, so it switches nothing on. A rule naming another plan, or none, is never
// touched. It never fails the act that called it.
func follow(ctx context.Context, org *organization.Organization, payer, from, to string) {
	if from == "" || to == "" || from == to {
		return
	}
	db := datastore.New(org.Namespaced(ctx))
	if _, _, err := changeRule(db, payer, func(c *autorecharge.AutoRecharge) bool {
		if c.Plan != from {
			return false
		}
		c.Plan = to
		return true
	}); err != nil {
		log.Error("auto-recharge: the rule plan %q switched on for %q was not moved to %q: %v", from, payer, to, err)
	}
}

// GetAutoRecharge returns the caller's payer's auto-recharge rule (or the disabled
// default): the account the caller's credential pays from (userBillingKey).
//
//	GET /v1/billing/recharge
func GetAutoRecharge(c *zip.Ctx) error {
	org, ok := middleware.GetOrganizationOK(c)
	payer := userBillingKey(c)
	if !ok || org == nil || payer == "" {
		return jsonhttp.Fail(c, 401, "sign in to read auto-reload", nil)
	}
	v, err := ReadAutoRecharge(c.Context(), org, payer)
	if err != nil {
		log.Error("Failed to read auto-recharge config for %q: %v", payer, err, c)
		return jsonhttp.Fail(c, 500, "failed to read auto-recharge config", err)
	}
	b, _ := stdjson.Marshal(autoRechargeResponse(v))
	c.SetHeader("Content-Type", "application/json")
	return c.Bytes(200, b)
}

// SetAutoRecharge upserts the caller's payer's auto-recharge rule.
//
//	PUT /v1/billing/recharge
//
// Enabling requires a default payment method on file for the payer (the card
// that will be charged off-session when the balance runs low).
//
// The rule charges the payer's card, so it is set by whoever may change what that
// wallet pays with (mayChangeWallet): the org's admins, a platform SuperAdmin or a
// service for the org's own account, and a person for a wallet of their own. A
// member billed from the org's account is told to ask an admin.
func SetAutoRecharge(c *zip.Ctx) error {
	org, ok := middleware.GetOrganizationOK(c)
	payer := userBillingKey(c)
	if !ok || org == nil || payer == "" {
		return jsonhttp.Fail(c, 401, "sign in to change auto-reload", nil)
	}
	if !mayChangeWallet(c) {
		return jsonhttp.Fail(c, 403, askAnAdmin(c, "change its auto-reload"), nil)
	}

	var in AutoRechargeEdit
	if err := c.Bind(&in); err != nil {
		return jsonhttp.Fail(c, 400, "invalid request body", err)
	}

	v, err := WriteAutoRecharge(c.Context(), org, payer, in)
	if err != nil {
		if IsAutoRechargeRefused(err) {
			return jsonhttp.Fail(c, 400, err.Error(), nil)
		}
		log.Error("Failed to save auto-recharge config for %q: %v", payer, err, c)
		return jsonhttp.Fail(c, 500, "failed to save auto-recharge config", err)
	}

	return c.JSON(200, autoRechargeResponse(v))
}

// RechargeResult is one payer's outcome in a sweep — charged, skipped, or failed
// with the reason. UserId is the payer: the org's own account (the org slug) or a
// person's "<org>/<name>". The amount, balance and transaction are absent on
// anything but a charge, which is exactly what omitempty says here: a skipped
// payer has no amount, rather than an amount of zero.
type RechargeResult struct {
	OrgName       string `json:"orgName"`
	UserId        string `json:"userId"`
	Charged       bool   `json:"charged"`
	AmountCents   int64  `json:"amountCents,omitempty"`
	Currency      string `json:"currency,omitempty"`
	Test          bool   `json:"test,omitempty"` // charged the org's sandbox, so no sale
	BalanceCents  int64  `json:"balanceCents,omitempty"`
	TransactionId string `json:"transactionId,omitempty"`
	Error         string `json:"error,omitempty"`
}

// RechargeRun is one whole sweep: how many organizations were considered, how
// many payers were charged, and what happened to each one that was not simply
// skipped. Orgs is the population, not the row count — that difference is how a
// reader knows a quiet run swept anything at all.
type RechargeRun struct {
	Orgs    int              `json:"orgs"`
	Charged int              `json:"charged"`
	Results []RechargeResult `json:"results"`
}

// RunAutoRecharge sweeps every payer's rule in every organization and, for each
// rule switched on whose payer's available balance has fallen below its
// threshold, charges that payer's default card and credits that payer's balance.
//
// It takes values because the caller is a SCHEDULE, not a person: there is no
// request behind an off-session charge, and the one thing that must never be
// read from one is the retry key. A single run-all request's header would be
// shared by every payer this loop charges, which is why each reload derives its
// own key from its own trigger instead (reloadKey).
//
// A failure to charge one payer is that payer's result, not the sweep's: the loop
// continues, so one bad card cannot leave every later customer unfunded. Only
// the population read failing ends the run.
func RunAutoRecharge(ctx context.Context, ev *events.Client) (*RechargeRun, error) {
	rootDb := datastore.New(ctx)
	orgs := make([]*organization.Organization, 0)
	if _, err := organization.Query(rootDb).GetAll(&orgs); err != nil {
		return nil, err
	}

	run := &RechargeRun{Orgs: len(orgs), Results: make([]RechargeResult, 0)}
	for _, org := range orgs {
		db := datastore.New(org.Namespaced(ctx))
		for _, payer := range payers(db, org) {
			r, ok := reloadPayer(ctx, ev, org, db, payer)
			if !ok {
				continue
			}
			if r.Charged {
				run.Charged++
			}
			run.Results = append(run.Results, r)
		}
	}
	return run, nil
}

// payers are the payers in db with a rule on file, each once, in order: the org's
// own account and the accounts within it (payerOf). A rule keyed by any other
// subject is never swept, and how many there are is logged so they can be found.
func payers(db *datastore.Datastore, org *organization.Organization) []string {
	rootKey := db.NewKey("synckey", "", 1, nil)
	rows := make([]*autorecharge.AutoRecharge, 0)
	if _, err := autorecharge.Query(db).Ancestor(rootKey).GetAll(&rows); err != nil {
		log.Error("auto-recharge: could not list the rules of %s: %v", org.Name, err)
		return nil
	}
	out := make([]string, 0, len(rows))
	foreign := 0
	for _, r := range rows {
		payer, err := payerOf(org, r.UserId)
		if err != nil || r.UserId == "" || payer != r.UserId {
			foreign++
			continue
		}
		if !slices.Contains(out, payer) {
			out = append(out, payer)
		}
	}
	if foreign > 0 {
		log.Warn("auto-recharge: %d rule rows in %s are keyed outside its accounts and are not swept", foreign, org.Name)
	}
	slices.Sort(out)
	return out
}

// reloadKey is the idempotency key of the reload answering cfg's open trigger: the
// payer, the rule, the trigger (Seq, the reloads the rule has completed) and the
// processor's refusals of it (Tries).
//
// It is the duplicate guard, and nothing else. Every sweep that asks one trigger —
// two that overlap, or one retried after its answer was lost — sends the same key
// with the same amount on the same card (Amount and Card, fixed when the trigger is
// reserved), so the charge guard and the processor replay the first charge instead
// of making a second, whatever the rule or the default card has become since. Once
// a reload is credited Seq moves on, and a balance drained below the threshold again
// is the next trigger, with a key of its own however soon after the last reload it
// falls. A charge the processor refused (processor.Answer) moves Tries on, so the
// card is asked again under a new key rather than answered from the refusal; a
// charge with no answer — a lost one, or a key the processor says an earlier request
// holds — keeps its key, amount and card, because it may have moved money.
func reloadKey(cfg *autorecharge.AutoRecharge, payer string) string {
	return "reload:" + payer + ":rule:" + cfg.Id() + ":n:" + strconv.FormatInt(cfg.Seq, 10) + ":try:" + strconv.Itoa(cfg.Tries)
}

// owed reports whether a rule's payer, holding available, is below its threshold
// on a trigger the rule has not yet reloaded: never reloaded (Seq 0), or below the
// balance its last reload left (After), so money was spent since. A balance still
// below the threshold right after a reload is that reload's trigger, not a new one.
func owed(c *autorecharge.AutoRecharge, available int64) bool {
	return c.Enabled && c.AmountCents > 0 && available < c.ThresholdCents && (c.Seq == 0 || available < c.After)
}

// reloadPayer runs one payer's rule, in the order that settles money first: a
// charge that settled and is not yet credited is credited (creditReload); an open
// trigger whose charge has no answer is asked again exactly (askReload); and only
// then is a new trigger looked for. ok is false when there is nothing to report.
//
// The balance is the payer's prepaid money in the ledger the spend gate reads
// (prepaid.balance): the host's when one is injected, commerce's own otherwise.
// A read that fails changes nothing, and the next sweep reads again.
func reloadPayer(ctx context.Context, ev *events.Client, org *organization.Organization, db *datastore.Datastore, payer string) (RechargeResult, bool) {
	cfg := loadAutoRecharge(db, payer)
	switch {
	case cfg == nil:
		return RechargeResult{}, false
	case cfg.Ref != "":
		return creditReload(ctx, org, db, payer, cfg)
	case cfg.Amount > 0 && !cfg.Enabled:
		// Switched off with a charge unanswered: it is never asked again, because a
		// charge that never reached the processor would be made now, after the payer
		// said stop. It is the operator's to reconcile under its key.
		log.Error("RECONCILE: auto-reload for %q was switched off with %d unanswered under %s", payer, cfg.Amount, reloadKey(cfg, payer))
		return RechargeResult{OrgName: org.Name, UserId: payer, Error: "switched off with a reload unanswered"}, true
	case cfg.Amount > 0:
		return askReload(ctx, ev, org, db, payer, cfg, false)
	case !cfg.Enabled || cfg.AmountCents <= 0:
		return RechargeResult{}, false
	}

	available, err := prepaidFor(ctx, org).balance(ctx, payer, ruleCurrency(cfg))
	if err != nil {
		return RechargeResult{OrgName: org.Name, UserId: payer, Error: "the balance could not be read: " + err.Error()}, true
	}
	seen := cfg.Seq
	if !owed(cfg, available) {
		return RechargeResult{}, false
	}
	pm := defaultPaymentMethod(db, payer)
	if pm == nil {
		return RechargeResult{OrgName: org.Name, UserId: payer, Error: "no default payment method"}, true
	}

	// The trigger is RESERVED before any card is touched, under compare-and-swap
	// against the rule as it stands now: a rule switched off or changed since it
	// was read is not charged; a trigger another sweep has opened (Amount) or
	// closed since this one read the balance (Seq moved) is not opened again; and
	// the day's count holds however many sweeps overlap. The reservation fixes the
	// trigger's charge — the rule's amount, the payer's default card, the balance it
	// was read at. A payer that has reloaded as many times today as its plan allows
	// (reloadsFor) waits for tomorrow, and says so in its row; a plan that bounds
	// nothing is reloaded whenever it is due, the day's count kept all the same. A
	// card the processor refuses is asked at most ReloadsPerDay times a day, on
	// every plan.
	today := time.Now().UTC().Format(time.DateOnly)
	bound, err := reloadsFor(ctx, db, org, payer)
	if err != nil {
		return RechargeResult{OrgName: org.Name, UserId: payer, Error: err.Error()}, true
	}
	full := ""
	cfg, reserved, rerr := changeRule(db, payer, func(c *autorecharge.AutoRecharge) bool {
		if c.Seq != seen || c.Amount > 0 || c.Ref != "" || !owed(c, available) {
			return false
		}
		if c.Day != today {
			c.Day, c.Reloads, c.Declines = today, 0, 0
		}
		switch {
		case c.Declines >= ReloadsPerDay:
			full = fmt.Sprintf("auto-reload's card declined %d times today", c.Declines)
			return false
		case bound > 0 && c.Reloads >= bound:
			full = fmt.Sprintf("auto-reload already charged %d times today", bound)
			return false
		}
		c.Reloads++
		c.Amount, c.Card, c.Base = c.AmountCents, pm.Id(), available
		return true
	})
	switch {
	case rerr != nil:
		return RechargeResult{OrgName: org.Name, UserId: payer, Error: rerr.Error()}, true
	case full != "":
		return RechargeResult{OrgName: org.Name, UserId: payer, Error: full}, true
	case !reserved:
		return RechargeResult{}, false
	}
	return askReload(ctx, ev, org, db, payer, cfg, true)
}

// askReload asks the processor for cfg's open trigger: Amount on Card under the
// trigger's key. fresh says this sweep reserved the trigger, and alone may give the
// reservation back. A settled charge is indexed to the payer (models/paymentorg),
// so a refund or dispute of it finds the wallet it credited, recorded on the rule
// as awaiting its credit (Ref), and credited (creditReload).
func askReload(ctx context.Context, ev *events.Client, org *organization.Organization, db *datastore.Datastore, payer string, cfg *autorecharge.AutoRecharge, fresh bool) (RechargeResult, bool) {
	seq, tries := cfg.Seq, cfg.Tries
	today := time.Now().UTC().Format(time.DateOnly)
	cur := ruleCurrency(cfg)
	pm := cardOf(db, payer, cfg.Card)
	if pm == nil {
		if fresh {
			release(db, payer, today, seq, tries)
		}
		log.Error("RECONCILE: auto-reload for %q is open on card %s, which is no longer on file", payer, cfg.Card)
		return RechargeResult{OrgName: org.Name, UserId: payer, Error: "the card the reload was asked on is no longer on file"}, true
	}

	desc := fmt.Sprintf("Auto-recharge %d %s for %s", cfg.Amount, cur, payer)
	r, err := chargeAndCredit(ctx, ev, org, db, pm, cfg.Amount, cur, payer, reloadKey(cfg, payer), desc, false)
	if err != nil {
		// Refused before the processor was asked: the reservation is given back by
		// the sweep that made it. Refused by the processor (processor.Answer): it
		// moved nothing, and the trigger's try moves on. Anything else may have moved
		// money: the trigger stays open, and the next sweep asks it again exactly.
		switch {
		case unasked(err):
			if fresh {
				release(db, payer, today, seq, tries)
			}
		case answered(err):
			refused(db, payer, today, seq, tries)
		}
		log.Error("Auto-recharge charge failed for %q: %v", payer, err)
		return RechargeResult{OrgName: org.Name, UserId: payer, Error: err.Error()}, true
	}

	ref := cmp.Or(r.ProcessorRef, r.TransactionId)
	if err := paymentorg.Put(ref, org.Name, payer, "", 0, org.TestMode()); err != nil {
		log.Warn("auto-recharge: payment %s: the index to %q was not written, so its refund or dispute will not find the wallet it credited: %v", ref, payer, err)
	}
	cfg, _, err = changeRule(db, payer, func(c *autorecharge.AutoRecharge) bool {
		if c.Seq != seq || c.Tries != tries || c.Ref != "" {
			return false
		}
		c.Ref, c.Amount, c.Txn = ref, r.AmountCents, r.TransactionId
		return true
	})
	if err != nil || cfg == nil || cfg.Ref != ref {
		// Not recorded here: another sweep recorded or closed the same charge, or the
		// store failed and the next sweep asks the trigger again, replaying this one.
		if err != nil {
			log.Error("auto-recharge: the reload %s for %q was charged and not recorded: %v", ref, payer, err)
		}
		return RechargeResult{}, false
	}
	return creditReload(ctx, org, db, payer, cfg)
}

// creditReload credits the settled charge cfg awaits (Ref, Amount) to the ledger
// the spend gate reads (bank) and closes its trigger: Seq moves on, Tries starts
// again, and After is the balance the trigger was read at plus the amount reloaded.
// A credit that fails leaves the charge awaiting it, and every sweep credits it
// again under the processor's reference — which the ledger takes once — whatever
// the balance has done meanwhile.
func creditReload(ctx context.Context, org *organization.Organization, db *datastore.Datastore, payer string, cfg *autorecharge.AutoRecharge) (RechargeResult, bool) {
	cur := ruleCurrency(cfg)
	ref, amount, base, txn := cfg.Ref, cfg.Amount, cfg.Base, cfg.Txn
	if err := bank(ctx, org, payer, cur, receipt{ProcessorRef: ref, AmountCents: amount}, "auto-reload"); err != nil {
		log.Error("RECONCILE: auto-reload %s for %q (%d %s) charged and the spendable balance was NOT credited: %v — credited again on the next sweep",
			ref, payer, amount, cur, err)
		return RechargeResult{OrgName: org.Name, UserId: payer, Error: "the reload was charged and not yet credited: " + err.Error()}, true
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, closed, err := changeRule(db, payer, func(c *autorecharge.AutoRecharge) bool {
		if c.Ref != ref {
			return false
		}
		c.Seq, c.Tries, c.After = c.Seq+1, 0, base+amount
		c.Amount, c.Card, c.Base, c.Ref = 0, "", 0, ""
		c.LastRechargedAt = now
		return true
	})
	if err != nil {
		log.Error("auto-recharge: the reload %s for %q was credited and its trigger not closed: %v", ref, payer, err)
		return RechargeResult{OrgName: org.Name, UserId: payer, Error: err.Error()}, true
	}
	if !closed {
		return RechargeResult{}, false
	}
	// The balance the result reports is read now; the rule keeps none of it, so a
	// read that fails reports the balance the reload left and changes nothing.
	balance, err := prepaidFor(ctx, org).balance(ctx, payer, cur)
	if err != nil {
		balance = base + amount
	}
	return RechargeResult{
		OrgName:       org.Name,
		UserId:        payer,
		Charged:       true,
		AmountCents:   amount,
		Currency:      string(cur),
		Test:          org.TestMode(),
		BalanceCents:  balance,
		TransactionId: txn,
	}, true
}

// cardOf is the payment method id names when it is payer's own, nil otherwise.
func cardOf(db *datastore.Datastore, payer, id string) *paymentmethod.PaymentMethod {
	if id == "" {
		return nil
	}
	pm := paymentmethod.New(db)
	if err := pm.GetById(id); err != nil || pm.CustomerId != payer {
		return nil
	}
	return pm
}

// ruleCurrency is the currency a rule reloads in, usd when it names none.
func ruleCurrency(c *autorecharge.AutoRecharge) currency.Type {
	return currency.Type(ruleCurrencyOf(c.Currency))
}

// bank credits a card charge that bought balance — a reload, or an order's
// starting balance — to the ledger the spend gate reads, when the host injected
// one, at the payer's own address and under the processor's reference for the
// charge: the key every path that can credit one payment uses, so the payment is
// credited once. why says what the money is, on the ledger's line. Without a host
// ledger the charge's deposit is already in commerce's own ledger, which is the
// one read, and there is nothing to do.
func bank(ctx context.Context, org *organization.Organization, payer string, cur currency.Type, r receipt, why string) error {
	return bankAt(ctx, org, "", payer, cur, r, why)
}

// bankAt is bank at a ledger the host named: the org whose books the payer's wallet
// is in, which is not always the org the charge was taken in (a platform SuperAdmin
// acting inside a customer's org funds their own books, not the customer's). Empty is
// the org itself. The host resolves it from the caller's identity, which commerce
// cannot do, and passes it as a value.
//
// THIS IS THE ONE WRITER of spendable credit for a card payment. The key is the
// processor's reference for the charge, so a retry, a replayed request, the provider's
// webhook and the reconciler each post the same entry and the ledger holds one.
func bankAt(ctx context.Context, org *organization.Organization, ledger, payer string, cur currency.Type, r receipt, why string) error {
	led := creditledger.Get()
	if led == nil {
		return nil
	}
	if r.ProcessorRef == "" || r.AmountCents <= 0 {
		return fmt.Errorf("the charge's receipt names no processor reference and amount to credit under")
	}
	if ledger = strings.ToLower(strings.TrimSpace(ledger)); ledger == "" {
		ledger = ledgerOrg(org)
	}
	_, _, err := led.Credit(ctx, creditledger.CreditInput{
		Org:            ledger,
		Subject:        payer,
		Currency:       string(cur),
		Reason:         why + " " + r.ProcessorRef,
		Tag:            "topup",
		IdempotencyKey: r.ProcessorRef,
		AmountCents:    r.AmountCents,
		Test:           org.TestMode(),
		Cash:           true,
	})
	return err
}

// release gives back a reservation that asked no processor: today's count and the
// open trigger, when the trigger is still the one reserved (seq, tries).
func release(db *datastore.Datastore, payer, today string, seq int64, tries int) {
	if _, _, err := changeRule(db, payer, func(c *autorecharge.AutoRecharge) bool {
		if c.Seq != seq || c.Tries != tries || c.Amount == 0 || c.Ref != "" {
			return false
		}
		if c.Day == today && c.Reloads > 0 {
			c.Reloads--
		}
		c.Amount, c.Card, c.Base = 0, "", 0
		return true
	}); err != nil {
		log.Error("auto-recharge: could not release a reload for %q: %v", payer, err)
	}
}

// refused records the processor's refusal of the open trigger (seq, tries): the
// trigger closes its charge, its next try is a key of its own, and today's
// refusals move toward ReloadsPerDay.
func refused(db *datastore.Datastore, payer, today string, seq int64, tries int) {
	if _, _, err := changeRule(db, payer, func(c *autorecharge.AutoRecharge) bool {
		if c.Seq != seq || c.Tries != tries || c.Amount == 0 || c.Ref != "" {
			return false
		}
		c.Tries++
		if c.Day == today {
			c.Declines++
		}
		c.Amount, c.Card, c.Base = 0, "", 0
		return true
	}); err != nil {
		log.Error("auto-recharge: could not count a refusal for %q: %v", payer, err)
	}
}

// stopReload switches payer's rule in org off when a payment it was credited from
// is refunded or disputed: the card is not charged off-session again until the
// payer switches the rule back on. It never fails the act that called it.
func stopReload(ctx context.Context, org, payer, why string) {
	db := datastore.New(nscontext.WithNamespace(ctx, org))
	_, off, err := changeRule(db, payer, func(c *autorecharge.AutoRecharge) bool {
		if !c.Enabled {
			return false
		}
		c.Enabled, c.Plan, c.Waiting = false, "", false
		return true
	})
	switch {
	case err != nil:
		log.Error("auto-recharge: the rule for %s/%q was not switched off after %s: %v", org, payer, why, err)
	case off:
		log.Info("auto-recharge: %s switched off the rule for %s/%q", why, org, payer)
	}
}

// RunAutoRechargeAllOrgs iterates every organization and, for those with
// auto-recharge enabled whose available balance is below the threshold, charges
// the default payment method and credits the balance. Intended to be invoked on
// a recurring schedule (CronJob) by the platform.
//
//	POST /v1/billing/recharge/run-all
func RunAutoRechargeAllOrgs(c *zip.Ctx) error {
	run, err := RunAutoRecharge(c.Context(), eventsOf(c))
	if err != nil {
		log.Error("Failed to list organizations for auto-recharge: %v", err, c)
		return jsonhttp.Fail(c, 500, "failed to list organizations", err)
	}
	return c.JSON(200, run)
}
