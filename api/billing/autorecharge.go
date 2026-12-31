package billing

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/autorecharge"
	"hanzo.ai/commerce/models/mixin"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/paymentmethod"
	"hanzo.ai/commerce/models/plan"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/models/types/currency"
)

// loadAutoRecharge returns the payer's auto-recharge rule (keyed by the payer's
// subject) or nil if none exists.
func loadAutoRecharge(db *datastore.Datastore, userId string) *autorecharge.AutoRecharge {
	rootKey := db.NewKey("synckey", "", 1, nil)
	cfgs := make([]*autorecharge.AutoRecharge, 0, 1)
	keys, err := autorecharge.Query(db).Ancestor(rootKey).Filter("UserId=", userId).GetAll(&cfgs)
	if err != nil || len(cfgs) == 0 || len(keys) == 0 {
		return nil
	}
	// A query-loaded entity carries neither its datastore nor its key. Every
	// caller saves what this returns, so the binding belongs here, once. Rebind,
	// not Init: Init would re-apply Defaults() over the values just loaded. And
	// the KEY, with its parent: without it a save wrote a second, parentless row
	// this ancestor query never reads, so it answered success and the rule on
	// file did not change.
	cfg := cfgs[0]
	cfg.Rebind(db)
	if err := cfg.SetKey(db.NewKey(keys[0].Kind(), keys[0].StringID(), keys[0].IntID(), rootKey)); err != nil {
		return nil
	}
	reconcile(db, cfg, keys[0])
	return cfg
}

// reconcile folds a parentless row back into the rule on file and removes it.
//
// Such a row is what every save of an existing rule wrote before the key was
// bound: an edit, and the sweep's stamp after a reload. Every read showed the
// rule on file, so that is what the customer last saw and what is kept — with
// one exception, in the direction that can charge nobody: a stray that switched
// the rule off was the customer's word, and an armed rule on file is switched
// off. A stray never arms a rule or raises what it charges; that would be an
// off-session charge on consent nobody saw recorded. The strays are deleted
// either way, so this runs once per org.
func reconcile(db *datastore.Datastore, cfg *autorecharge.AutoRecharge, own datastore.Key) {
	rows := make([]*autorecharge.AutoRecharge, 0, 2)
	keys, err := autorecharge.Query(db).Filter("UserId=", cfg.UserId).GetAll(&rows)
	if err != nil || len(rows) < 2 || len(keys) != len(rows) {
		return
	}
	var latest *autorecharge.AutoRecharge
	strays := make([]datastore.Key, 0, 1)
	for i, row := range rows {
		if keys[i].IntID() == own.IntID() && keys[i].StringID() == own.StringID() {
			continue
		}
		strays = append(strays, keys[i])
		if latest == nil || row.UpdatedAt.After(latest.UpdatedAt) {
			latest = row
		}
	}
	if latest == nil {
		return
	}
	if cfg.Enabled && !latest.Enabled {
		log.Info("auto-recharge: %q was switched off by an edit that never reached its rule; switching it off", cfg.UserId)
		cfg.Enabled = false
		// Kept until the switch-off is on file, so a write that lost is tried
		// again on the next read rather than dropped.
		if ok, err := cfg.Swap(); err != nil || !ok {
			log.Error("auto-recharge: could not switch off %q (wrote=%v): %v", cfg.UserId, ok, err)
			return
		}
	}
	for _, k := range strays {
		if err := db.Delete(k); err != nil {
			log.Error("auto-recharge: could not remove a stray rule row for %q: %v", cfg.UserId, err)
		}
	}
}

// changeRule applies change to the payer's rule under compare-and-swap. It reads
// the rule again on every attempt, so the sweep and an admin's save never write
// over one another: whichever writes second reads what the first wrote. change
// answers false to write nothing. A nil rule is a payer with none.
func changeRule(db *datastore.Datastore, payer string, change func(*autorecharge.AutoRecharge) bool) (*autorecharge.AutoRecharge, bool, error) {
	for range mixin.Rounds() {
		cfg := loadAutoRecharge(db, payer)
		if cfg == nil {
			return nil, false, nil
		}
		if !change(cfg) {
			return cfg, false, nil
		}
		ok, err := cfg.Swap()
		if err != nil {
			return nil, false, err
		}
		if ok {
			return cfg, true, nil
		}
	}
	return nil, false, fmt.Errorf("auto-recharge rule for %s changed under %d reads in a row", payer, mixin.Swaps)
}

// defaultPaymentMethod returns the customer's default payment method, or nil.
func defaultPaymentMethod(db *datastore.Datastore, customerId string) *paymentmethod.PaymentMethod {
	rootKey := db.NewKey("synckey", "", 1, nil)
	pms := make([]*paymentmethod.PaymentMethod, 0, 1)
	if _, err := paymentmethod.Query(db).Ancestor(rootKey).
		Filter("CustomerId=", customerId).
		Filter("IsDefault=", true).GetAll(&pms); err != nil {
		return nil
	}
	if len(pms) == 0 {
		return nil
	}
	return pms[0]
}

// AutoRecharge is one payer's auto-recharge rule as its readers see it: whether it
// fires, the balance it fires below, the amount it charges, and when it last fired.
//
// Stored is not on the wire — it records whether a ROW exists. A payer that never
// set the rule reads as the disabled one, which is exactly how the sweep already
// treats it, so the values alone cannot tell "never configured" from "configured
// and switched off". Anything that must tell those apart asks here rather than
// inferring it from a zero, which would make the two indistinguishable the day a
// customer legitimately sets an amount of nothing.
type AutoRecharge struct {
	Subject         string `json:"subject"`
	Enabled         bool   `json:"enabled"`
	ThresholdCents  int64  `json:"thresholdCents"`
	AmountCents     int64  `json:"amountCents"`
	Currency        string `json:"currency"`
	LastRechargedAt string `json:"lastRechargedAt"`
	// PerDay is the most reloads the sweep makes in one UTC day: the bound the
	// payer's plan states (reloadsFor), 0 when it is unbounded.
	PerDay int `json:"perDay"`

	Stored bool `json:"-"`
}

// AutoRechargeEdit is what a caller may change about the rule. Every field is a
// plain value, not a pointer: a write states the WHOLE rule, because there is one
// small row and no field whose absence could mean anything but its zero.
type AutoRechargeEdit struct {
	Enabled        bool   `json:"enabled"`
	ThresholdCents int64  `json:"thresholdCents"`
	AmountCents    int64  `json:"amountCents"`
	Currency       string `json:"currency,omitempty"`
}

// ReloadsPerDay is how many times the sweep asks the processor to charge one
// org's card in a UTC day, for an org whose plan states no bound of its own
// (plan.Limits.ReloadsPerDay; reloadsFor).
//
// The sweep runs every 15 minutes, so a balance that drains as fast as it is
// refilled — a leaked key, a runaway agent — would otherwise be reloaded 96 times
// a day, each one an off-session charge nobody is watching. Three bounds the worst
// day at three times the amount the org's admin chose; past it the balance runs
// down to the spend gate and a person adds funds by hand. A decline counts too, so
// a failing card is not tried again all day.
const ReloadsPerDay = 3

// reloadsFor is the most reloads a day the sweep makes for payer: the bound the
// plan row payer is served from states — 0 for unbounded — and ReloadsPerDay when
// it states none or the payer holds no plan. db is the org's namespace.
func reloadsFor(ctx context.Context, db *datastore.Datastore, org *organization.Organization, payer string) (int, error) {
	l, err := servedLimits(ctx, db, org, payer)
	if err != nil {
		return 0, err
	}
	if l != nil && l.ReloadsPerDay != nil && *l.ReloadsPerDay >= 0 {
		return *l.ReloadsPerDay, nil
	}
	return ReloadsPerDay, nil
}

// servedLimits is the limits block of the plan authority row payer is served
// from, nil when it holds no plan or the row states none. db is the org's
// namespace.
func servedLimits(ctx context.Context, db *datastore.Datastore, org *organization.Organization, payer string) (*plan.Limits, error) {
	s, err := servedSubscription(db, payer, org.TestMode())
	if err != nil || s == nil {
		return nil, err
	}
	return authorityLimits(ctx, servedAs(subscriptionSlug(s))), nil
}

// authorityLimits is the limits block of the plan authority row for slug, nil when
// there is no such row or it states none.
func authorityLimits(ctx context.Context, slug string) *plan.Limits {
	if row := rowOf(ctx, slug); row != nil {
		return row.Limits
	}
	return nil
}

// rowOf is the plan authority row for slug, nil when there is none.
func rowOf(ctx context.Context, slug string) *plan.Plan {
	if slug == "" {
		return nil
	}
	row := plan.New(plan.AuthorityDB(ctx))
	if ok, err := row.Query().Filter("Slug=", slug).Get(); err != nil || !ok {
		return nil
	}
	return row
}

// DefaultReload is the automatic reload every paid plan switches on when its row
// states none of its own: the buyer's card is charged $5 whenever the prepaid
// balance falls below $5 (matching the $5 minimum top-up and reload). It is the
// one place the default lives: no catalog rung and no row restates it.
var DefaultReload = plan.Reload{ThresholdCents: 500, AmountCents: 500}

// planReload is the reload buying a plan priced at price, whose row's limits are
// l, switches on: the row's own when it states one, none when it states an amount
// of 0 (the row switches the default off) or when the plan charges nothing, and
// DefaultReload for every other paid plan. A checkout shows it (PlanView.Reload),
// a paid sale arms it (armForPlan), and the buyer may decline it
// (SubscribeIn.DeclineReload).
func planReload(price currency.Cents, l *plan.Limits) *plan.Reload {
	if l != nil && l.Reload != nil {
		if l.Reload.AmountCents == 0 {
			return nil
		}
		r := *l.Reload
		return &r
	}
	if price <= 0 {
		return nil
	}
	r := DefaultReload
	return &r
}

// payerOf is the payer a rule of org belongs to, named by subject: the org's own
// account for "" or the org slug, or an "<org>/<name>" account within the org — a
// person who pays from a wallet of their own (hanzoai/account). A subject outside
// the org is refused: one org's rules never address another's accounts.
func payerOf(org *organization.Organization, subject string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(subject))
	own := strings.ToLower(strings.TrimSpace(org.Name))
	switch {
	case s == "" || s == own:
		return org.Name, nil
	case strings.HasPrefix(s, own+"/") && len(s) > len(own)+1:
		return s, nil
	}
	return "", fmt.Errorf("auto-recharge: %q is not an account of %s", subject, org.Name)
}

// ErrNoDefaultPaymentMethod is the refusal of a rule armed with no card to charge.
// Its text is the customer's sentence, and a client matches on it.
var ErrNoDefaultPaymentMethod = errors.New("a default payment method is required to enable auto-recharge")

// ruleRefusal is a rule value its caller can fix, in the customer's words.
type ruleRefusal struct{ text string }

func (r ruleRefusal) Error() string { return r.text }

// IsAutoRechargeRefused reports a rule WriteAutoRecharge refused for a value its
// caller can fix — an amount or threshold out of range, or no card on file — as
// distinct from a store that failed us. The message is the customer's sentence.
//
// The refusals bite only when the rule is ARMED: a disabled rule charges nobody,
// so a zero amount or a card not yet on file is a customer part-way through
// setting up, and an old rule out of range can always be switched off.
func IsAutoRechargeRefused(err error) bool {
	var r ruleRefusal
	return errors.As(err, &r) || errors.Is(err, ErrNoDefaultPaymentMethod)
}

// checkRule refuses an armed rule whose amount the charge would refuse, or whose
// threshold is outside the same range (CheckReload).
func checkRule(in AutoRechargeEdit) error {
	return reloadBounds(in.ThresholdCents, in.AmountCents)
}

// CheckReload is the one validator of a plan row's reload figures
// (plan.Limits.Reload), for any write of a plan: an amount of 0 states no reload
// and is valid; any other amount is the top-up's own range,  to ,000, and the
// threshold /usr/bin/zsh to ,000 (topupBounds) — the bound chargeAndCredit enforces on
// every reload, so a plan cannot state a reload its own sweep would refuse to
// charge. A refusal is the customer's sentence and answers IsAutoRechargeRefused.
func CheckReload(thresholdCents, amountCents int64) error {
	if amountCents == 0 {
		return nil
	}
	return reloadBounds(thresholdCents, amountCents)
}

// reloadBounds refuses an amount outside topupBounds, or a threshold outside /usr/bin/zsh
// to its top.
func reloadBounds(thresholdCents, amountCents int64) error {
	lo, hi := topupBounds()
	if amountCents < lo || amountCents > hi {
		return ruleRefusal{fmt.Sprintf("The reload amount must be between %s and %s.", usd(lo), usd(hi))}
	}
	if thresholdCents < 0 || thresholdCents > hi {
		return ruleRefusal{fmt.Sprintf("The balance to reload below must be between %s and %s.", usd(0), usd(hi))}
	}
	return nil
}

// usd renders whole cents as dollars with thousands separators: 500000 → "$5,000".
func usd(cents int64) string {
	d := strconv.FormatInt(cents/100, 10)
	for i := len(d) - 3; i > 0; i -= 3 {
		d = d[:i] + "," + d[i:]
	}
	if c := cents % 100; c != 0 {
		return fmt.Sprintf("$%s.%02d", d, c)
	}
	return "$" + d
}

// autoRechargeView renders a loaded row — or the absence of one — as the rule its
// readers see. An org with no row has the DISABLED rule in usd, which is the rule
// the sweep reads it as; that agreement is the point, since a reader shown one
// default and a sweep applying another is two rules again.
func autoRechargeView(cfg *autorecharge.AutoRecharge, subject string, perDay int) AutoRecharge {
	if cfg == nil {
		return AutoRecharge{Subject: subject, Currency: "usd", PerDay: perDay}
	}
	return AutoRecharge{
		Subject:         cfg.UserId,
		Enabled:         cfg.Enabled,
		ThresholdCents:  cfg.ThresholdCents,
		AmountCents:     cfg.AmountCents,
		Currency:        cfg.Currency,
		LastRechargedAt: cfg.LastRechargedAt,
		PerDay:          perDay,
		Stored:          true,
	}
}

// autoRechargeResponse is this endpoint's wire, and stays a map on purpose: map
// keys are emitted in sorted order, so serialising the view struct instead would
// reorder every field of a response clients have parsed since it shipped.
//
// The subject rides as "userId" — the name the rule was keyed under before the
// key became the org — and lastRechargedAt is present for a stored row even when
// it is empty, absent entirely when there is no row. That is what Stored buys:
// the quirk is a question about the ROW, and a view that only carried values
// could not answer it.
func autoRechargeResponse(v AutoRecharge) map[string]any {
	out := map[string]any{
		"userId":         v.Subject,
		"enabled":        v.Enabled,
		"thresholdCents": v.ThresholdCents,
		"amountCents":    v.AmountCents,
		"currency":       v.Currency,
		"perDay":         v.PerDay,
	}
	if v.Stored {
		out["lastRechargedAt"] = v.LastRechargedAt
	}
	return out
}

// ReadAutoRecharge is a payer's auto-recharge rule — the QUERY, with no HTTP in it.
//
// subject names the payer (payerOf): "" or the org slug for the org's own account,
// "<org>/<name>" for a person in the org who pays from a wallet of their own.
//
// It takes values rather than a request so a caller that is not a request can ask.
// The console's auto-reload switch, the sweep that fires the rule and a peer that
// holds no datastore all need the same answer, and a peer re-deriving the lookup
// would be a second statement of one money rule — which is two rules, drifting
// from the day the second one is written.
func ReadAutoRecharge(ctx context.Context, org *organization.Organization, subject string) (AutoRecharge, error) {
	if org == nil {
		return AutoRecharge{}, errors.New("auto-recharge: no organization")
	}
	payer, err := payerOf(org, subject)
	if err != nil {
		return AutoRecharge{}, err
	}
	db := datastore.New(org.Namespaced(ctx))
	bound, err := reloadsFor(ctx, db, org, payer)
	if err != nil {
		return AutoRecharge{}, err
	}
	return autoRechargeView(loadAutoRecharge(db, payer), payer, bound), nil
}

// WriteAutoRecharge sets a payer's auto-recharge rule — the WRITE, with no HTTP in
// it. It upserts: there is one rule per payer, so a second write edits the first.
// subject names the payer as ReadAutoRecharge's does.
//
// It takes values rather than a request for the reason ReadAutoRecharge does, and
// more sharply: this is the write that decides when an off-session card charge
// fires, so the endpoint and any peer must arm it under the SAME conditions. A
// peer with its own copy of "you need a card on file first" is a peer that can
// arm a rule this one would refuse.
//
// A refusal of the caller's own values answers IsAutoRechargeRefused; anything
// else is the store failing us. Which status each becomes is the endpoint's
// business, not this one's.
func WriteAutoRecharge(ctx context.Context, org *organization.Organization, subject string, in AutoRechargeEdit) (AutoRecharge, error) {
	if org == nil {
		return AutoRecharge{}, errors.New("auto-recharge: no organization")
	}
	payer, err := payerOf(org, subject)
	if err != nil {
		return AutoRecharge{}, err
	}
	if in.Enabled {
		if err := checkRule(in); err != nil {
			return AutoRecharge{}, err
		}
		if defaultPaymentMethod(datastore.New(org.Namespaced(ctx)), payer) == nil {
			return AutoRecharge{}, ErrNoDefaultPaymentMethod
		}
	}
	// The payer's own word: the rule is theirs from here on, whatever plan set it.
	v, _, err := writeRule(ctx, org, payer, func(c *autorecharge.AutoRecharge) bool {
		c.Enabled, c.ThresholdCents, c.AmountCents, c.Currency = in.Enabled, in.ThresholdCents, in.AmountCents, ruleCurrencyOf(in.Currency)
		c.Plan, c.Waiting = "", false
		return true
	})
	return v, err
}

// writeRule applies set to payer's rule under compare-and-swap, creating the rule
// when payer has none, and answers it and whether set wrote. set changes the rule's
// own fields and nothing the sweep keeps beside them (the day's count, the open
// trigger): a save that wrote a stale count back would reopen the limit.
func writeRule(ctx context.Context, org *organization.Organization, payer string, set func(*autorecharge.AutoRecharge) bool) (AutoRecharge, bool, error) {
	db := datastore.New(org.Namespaced(ctx))
	// Read before the write, so a read that fails changes nothing.
	bound, err := reloadsFor(ctx, db, org, payer)
	if err != nil {
		return AutoRecharge{}, false, err
	}
	cfg, wrote, err := changeRule(db, payer, set)
	if err != nil {
		return AutoRecharge{}, false, err
	}
	if cfg == nil {
		cfg = autorecharge.New(db)
		cfg.UserId = payer
		if wrote = set(cfg); !wrote {
			return autoRechargeView(nil, payer, bound), false, nil
		}
		if err := cfg.Create(); err != nil {
			return AutoRecharge{}, false, err
		}
	}
	return autoRechargeView(cfg, payer, bound), wrote, nil
}

// ruleCurrencyOf is a rule's currency as stored: lower case, usd when unnamed.
func ruleCurrencyOf(cur string) string {
	if c := strings.ToLower(strings.TrimSpace(cur)); c != "" {
		return c
	}
	return "usd"
}

// Arming is what a purchase did to the buying payer's auto-recharge, answered for a
// plan that switches a reload on (planReload). State is one of:
//
//	"armed"      the rule is on at the plan's figures
//	"kept"       the payer had switched its own rule on, and it is left as it stands
//	"needs_card" the payer has no card on file to charge: nothing was switched on,
//	             and saving a card switches it on (armOnCard)
//	"declined"   the buyer turned the reload off at checkout: nothing was touched
type Arming struct {
	State string `json:"state"`
}

// The states an Arming answers.
const (
	armed     = "armed"
	kept      = "kept"
	needsCard = "needs_card"
	declined  = "declined"
)

// armForPlan switches payer's auto-recharge on at the figures the plan row for slug
// switches on (planReload) once a purchase of the plan is paid, and answers what
// it did. A rule the payer switched on themselves is left as it stands (kept). A
// missing or switched-off rule, or one another plan switched on, takes the plan's
// figures and names the plan (armed) — which needs a card on file; with none the
// rule is marked waiting for one (needs_card). nil when the plan switches no
// reload on, or when the rule could not be written for a reason the buyer cannot
// fix, which is logged. It never fails the purchase.
func armForPlan(ctx context.Context, org *organization.Organization, payer, slug string, cur currency.Type) *Arming {
	row := rowOf(ctx, slug)
	if row == nil {
		return nil
	}
	reload := planReload(row.Price, row.Limits)
	if reload == nil {
		return nil
	}
	in := AutoRechargeEdit{Enabled: true, ThresholdCents: reload.ThresholdCents, AmountCents: reload.AmountCents, Currency: string(cur)}
	if err := checkRule(in); err != nil {
		log.Error("auto-recharge: plan %q states a reload its sweep would refuse, so the rule for %q was not switched on: %v", slug, payer, err)
		return nil
	}
	card := defaultPaymentMethod(datastore.New(org.Namespaced(ctx)), payer) != nil
	state := armed
	v, _, err := writeRule(ctx, org, payer, func(c *autorecharge.AutoRecharge) bool {
		switch {
		case c.Enabled && c.Plan == "":
			state = kept
			return false
		case !card:
			state = needsCard
			c.Enabled, c.Plan, c.Waiting = false, slug, true
			return true
		}
		state = armed
		c.Enabled, c.ThresholdCents, c.AmountCents, c.Currency = true, in.ThresholdCents, in.AmountCents, ruleCurrencyOf(in.Currency)
		c.Plan, c.Waiting = slug, false
		return true
	})
	if err != nil {
		log.Error("auto-recharge: plan %q did not switch on the rule for %q: %v", slug, payer, err)
		return nil
	}
	switch state {
	case armed:
		log.Info("auto-recharge: plan %q switched on the rule for %q: reload %d %s below %d, at most %d a day (0 = unbounded)",
			slug, payer, v.AmountCents, v.Currency, v.ThresholdCents, v.PerDay)
	case needsCard:
		log.Info("auto-recharge: plan %q waits for a card on file to switch on the rule for %q", slug, payer)
	}
	return &Arming{State: state}
}

// armOnCard switches on, once a card is saved for the payer subject names
// (payerOf; a subject outside the org arms nothing), the reload a purchase left
// waiting for one: the payer's rule is waiting (its sale answered needs_card) for
// the plan the payer is served from now, on a period paid rather than a trial. No
// other rule is touched — not one the payer set, and not a plan the buyer bought
// before its row stated a reload. It never fails the save.
func armOnCard(ctx context.Context, org *organization.Organization, subject string) {
	payer, err := payerOf(org, subject)
	if err != nil {
		return
	}
	db := datastore.New(org.Namespaced(ctx))
	cfg := loadAutoRecharge(db, payer)
	if cfg == nil || !cfg.Waiting || cfg.Plan == "" {
		return
	}
	// Unread, the rule keeps waiting and the next arming asks again.
	s, err := servedSubscription(db, payer, org.TestMode())
	if err != nil {
		log.Warn("auto-recharge for %s stays waiting: %v", payer, err, ctx)
		return
	}
	if s == nil || s.Status != subscription.Active || servedAs(subscriptionSlug(s)) != cfg.Plan {
		return
	}
	armForPlan(ctx, org, payer, cfg.Plan, s.Plan.Currency)
}
