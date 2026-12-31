package billing

import (
	"errors"
	"fmt"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/billing/engine"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/plan"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/models/types/currency"
	types "hanzo.ai/commerce/types"
	"hanzo.ai/commerce/util/json/http"
)

type createSubscriptionRequest struct {
	UserId               string `json:"userId"`
	PlanId               string `json:"planId"`
	StoreId              string `json:"storeId,omitempty"`
	DefaultPaymentMethod string `json:"defaultPaymentMethod"`
	// Quantity is the billable seat count for per-seat plans (catalog
	// price_ref.recurring.per_seat); defaults to 1 and must meet the catalog's
	// limits.minSeats. Ignored as a multiplier on flat plans.
	Quantity int `json:"quantity"`
	// Level picks which of the plan's published prices to open at — an INDEX into
	// the catalog's `prices`, never an amount. 0 (the default) is the plan's base
	// price. See plan.LevelPrice for why the wire carries a choice and not a sum.
	Level int `json:"level,omitempty"`
	// Interval picks which of the plan's published billing periods to open at.
	// Empty (the default) and "month" both open at the recurring price; "year"
	// opens at the catalog's annual one. See planAtInterval.
	Interval types.Interval `json:"interval,omitempty"`
	// Lines are the team's other seat types (see LineIn): a team of one standard
	// and one premium seat is planId "team", quantity 1, and one line of
	// "team-premium". The team's floor and ceiling count every seat.
	Lines []LineIn `json:"lines,omitempty"`
	// Members are the seat holders of a per-seat subscription. Each gets a
	// zero-price bundle-child subscription row so the monthly allotment run
	// grants their own per-user included credit. Never more than Quantity.
	Members  []string               `json:"members"`
	Metadata map[string]interface{} `json:"metadata"`
	// Test is the org's mode at the sale, stamped on the row and its children. It
	// is set by the endpoint from the org, never read off the wire.
	Test bool `json:"-"`
	// Collected opens the row as a plan paid OUTSIDE checkout, on the period that
	// payment covers. Only RecordSubscription sets it, never a request body.
	Collected *collected `json:"-"`
	// priced is Lines priced at the period bought (linesAt), set by the caller
	// that resolved them; it is what the row is opened with.
	priced []subscription.Line
	// starts opens the row, and its bundle rows, SCHEDULED at that time: a card
	// plan that follows the plan the subject holds (scheduleSale). Zero opens it now.
	starts time.Time
	// provider is the rail the row is billed on; empty is "internal".
	provider string
	// promoPercent and promoName are the promotion the row was bought under, which
	// every invoice it raises prices with.
	promoPercent int
	promoName    string
	// customerCents is the price staff agreed the subject pays for one seat of the
	// plan each period (customerprice); 0 for none.
	customerCents int64
}

type updateSubscriptionRequest struct {
	PlanId   string `json:"planId"`
	Prorate  bool   `json:"prorate"`
	Quantity int    `json:"quantity"`
	// Lines change the seats of a team's other seat types, as quantity does the
	// plan's: each names a seat type the row holds and the seats the next period
	// opens at.
	Lines   []LineIn `json:"lines"`
	Members []string `json:"members"` // see createSubscriptionRequest.Members
}

type cancelSubscriptionRequest struct {
	AtPeriodEnd bool `json:"atPeriodEnd"`
}

// CreateBillingSubscription creates a new subscription and starts the billing lifecycle.
//
//	POST /v1/billing/subscriptions
func CreateBillingSubscription(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))

	var req createSubscriptionRequest
	if err := c.Bind(&req); err != nil {
		return http.Fail(c, 400, "invalid request body", err)
	}
	req.Test = org.TestMode()

	if req.UserId == "" {
		return http.Fail(c, 400, "userId is required", nil)
	}

	if req.PlanId == "" {
		return http.Fail(c, 400, "planId is required", nil)
	}
	if !sold(c) {
		return http.Fail(c, 404, "plan not found", nil)
	}

	p, err := resolveSubscriptionPlan(db, req.PlanId)
	if err != nil {
		return http.Fail(c, 404, "plan not found", err)
	}
	if !p.Listed() {
		// Retired/draft tier: it still resolves (renewals need it) but is not on
		// sale — see plan.Listed. Same 404 as a slug that never existed, so the
		// refusal tells a prober nothing about which slugs are real.
		return http.Fail(c, 404, "plan not found", nil)
	}

	// The price this subscription opens at, chosen from what the catalog
	// publishes. A level or a period the plan does not publish is refused outright.
	p, err = planAt(p, req.Level, req.Interval)
	if err != nil {
		return http.Fail(c, 400, err.Error(), nil)
	}

	// C1-a: a PAID-tier subscription confers a spendable entitlement — its
	// included monthly allotment is MINTED onto the user's gateway balance — yet
	// this endpoint starts it Active instantly with ZERO payment
	// (ProviderType="internal", no CollectInvoice). An org-level admin must NOT be
	// able to self-mint a paid tier ("max" → $100/mo, recurring) by naming it
	// here; only a proven mint principal (internal service token / platform global
	// admin — e.g. cloud-api after a real payment) may create a paid-tier
	// subscription. A FREE ($0) tier stays self-serve even when it carries a small
	// included credit as a perk (developer's $5/mo) — price is the paid-tier gate,
	// not the allotment. Pairs with the payment-backed clamp in subscriptionPlanSlug.
	//
	// The card path (POST /v1/billing/subscribe/card) bypasses THIS gate legitimately:
	// it calls createSubscription directly AFTER a real card charge settles — the
	// settled payment IS the mint authority (mirrors topup_token's
	// mintauth.WithAuthorized rationale). So the gate lives HERE, in the
	// Gate on the IMMUTABLE embed paidTier of the RESOLVED slug (p.Slug), NOT the
	// editable DB p.Price and NOT the raw req.PlanId (Red F2 + R1). Plan pricing is
	// now admin-editable (increment 3a) and the minted allotment AMOUNT
	// (IncludedMonthlyCents) is embed-derived, so reading p.Price would let a
	// SuperAdmin lowering an embed-paid plan's DB Price to 0 skip C1-a. And because
	// resolveSubscriptionPlan→GetById also accepts a plan's DB HASHID, scoring the
	// raw req.PlanId (a hashid → paidTier false) would skip the gate while p is the
	// real paid plan — so score p.Slug, the canonical slug both id forms resolve to.
	// paidTier reads the same embed authority as the allotment, so they never desync.
	//
	// A plan the catalog does not publish has no embed entry to score, so it is scored
	// by its own row (paidPlan), which is what the tier reads from the snapshot. Left
	// ungated, the row opens internal and the first renewal marks it invoiced: a
	// contact-sales plan's invoice is $0, so that collection succeeds with no money
	// and the row confers its tier.
	if paidPlan(p.Slug, p) {
		if !middleware.MayMintMoney(c) {
			return http.Fail(c, 403,
				"creating a paid-tier subscription requires platform-administrator or internal-service credentials", nil)
		}
		// No payment opens this row, so it is a comp, and it names who granted it.
		if req.Metadata == nil {
			req.Metadata = map[string]interface{}{}
		}
		req.Metadata["compedBy"] = middleware.Actor(c)
	} else {
		delete(req.Metadata, "compedBy") // client input never forges the audit field
	}

	cur := p.Currency
	if cur == "" {
		cur = currency.USD
	}
	lines, err := linesAt(db, p, req.Lines, p.Interval, cur)
	switch {
	case errors.Is(err, errLinePlan):
		return http.Fail(c, 404, "plan not found", nil)
	case errors.Is(err, errPlanUnread):
		return http.Fail(c, 503, err.Error(), nil)
	case err != nil:
		return http.Fail(c, 400, err.Error(), nil)
	}
	req.priced = lines
	qty := req.Quantity
	if qty < 1 {
		qty = 1
	}
	if why := seatOf(p).refusal(p.Slug, qty, lines); why != "" {
		return http.Fail(c, 400, why, nil)
	}

	sub, err := createSubscription(db, p, &req)
	if err != nil {
		return subscriptionCreateError(c, err)
	}

	emitSubscriptionCreated(c, org.Name, sub)

	return c.JSON(201, subscriptionResponse(sub))
}

// subValidationError marks a client-side (HTTP 400) subscription failure — a
// seat-floor or members>seats violation on the way in, a lifecycle move the
// engine refuses once the row exists — as distinct from an internal (500)
// failure, so a core can refuse the caller's values without knowing what a
// status code is.
type subValidationError struct{ msg string }

func (e subValidationError) Error() string { return e.msg }

// errSubscriptionNotFound is the miss: no such subscription in the caller's org.
// The namespace IS the boundary, so a row belonging to another tenant is simply
// not found — there is no window in which the wrong row is in hand.
var errSubscriptionNotFound = errors.New("subscription: no such subscription for this org")

// IsSubscriptionNotFound reports whether err is that miss. A caller outside this
// package has to answer it the same way the endpoint does, and an unexported
// sentinel cannot be asked about.
func IsSubscriptionNotFound(err error) bool { return errors.Is(err, errSubscriptionNotFound) }

// IsSubscriptionRefused reports whether err is a refusal of what the CALLER
// asked for — seats below the plan's floor, members beyond the seats paid for,
// a lifecycle move the engine will not make — as distinct from the store
// failing. The asker can fix the first and can do nothing about the second,
// which is why they carry different statuses, and why a caller that could not
// tell them apart would report every typo as an outage.
func IsSubscriptionRefused(err error) bool {
	var ve subValidationError
	return errors.As(err, &ve)
}

// subscriptionCreateError maps a createSubscription error to the right HTTP status:
// a seat/members validation error is a 400, anything else (persist failure) a 500.
func subscriptionCreateError(c *zip.Ctx, err error) error {
	if IsSubscriptionRefused(err) {
		return http.Fail(c, 400, err.Error(), nil)
	}
	return http.Fail(c, 500, "failed to create subscription", err)
}

// errPlanUnread is a plan the authority could not be read for. Nothing is priced,
// opened or charged without its row.
var errPlanUnread = errors.New("the plan could not be read; nothing was charged")

// resolveSubscriptionPlan resolves a plan by slug — the DB row when present, else
// the static catalog (seeded into the DB best-effort). The returned plan carries
// the SERVER-AUTHORITATIVE price; a client-supplied amount is never consulted. It
// is the single plan-resolution path shared by CreateBillingSubscription and the
// card subscribe endpoint.
func resolveSubscriptionPlan(db *datastore.Datastore, planId string) (*plan.Plan, error) {
	// The plan authority is platform-global (models/plan, "system" ns) — the SAME
	// rows admin.hanzo.ai edits and GET /v1/billing/plans serves — so an admin
	// price edit flows straight into this charge. Read the authority, NOT the
	// caller's per-org db. The embed is the fallback (seed did not run / a
	// never-seeded slug), and the row is lazily materialized in the authority ns
	// so its Id stays stable. The returned Price is the SERVER-AUTHORITATIVE
	// amount; a client-supplied value is never consulted.
	pdb := plan.AuthorityDB(db.Context)
	p := plan.New(pdb)
	if err := p.GetById(planId); err != nil {
		// Only a row that is not there is the embed's to answer. A read that failed
		// is not an absence: the embed sells some plans by quote that their rows
		// sell per seat, so answering from it would price a different plan.
		if !errors.Is(err, datastore.ErrNoSuchEntity) {
			log.Error("billing plans: authority read of %q FAILED: %v", planId, err, nil)
			return nil, errPlanUnread
		}
		var staticP *staticPlan
		for i := range catalog {
			if catalog[i].Slug == planId {
				staticP = &catalog[i]
				break
			}
		}
		if staticP == nil {
			return nil, err
		}
		p.Slug = staticP.Slug
		p.Name = staticP.Name
		p.Description = staticP.Description
		p.Category = staticP.Category
		p.Price = currency.Cents(staticP.Price)
		p.PriceAnnual = currency.Cents(staticP.annual())
		p.AnnualTotal = currency.Cents(staticP.AnnualTotal)
		p.Prices = centsOf(staticP.Prices)
		p.ContactSales = staticP.ContactSales
		p.Popular = staticP.Popular
		p.PerSeat = staticP.PerSeat
		// The seat floor and ceiling live in the limits, and seatTerms reads them off
		// this row once it exists.
		p.Limits = staticP.Limits
		p.Currency = currency.Type(staticP.Currency)
		p.Interval = types.Interval(staticP.Interval)
		p.IntervalCount = staticP.IntervalCount
		p.Status = staticP.Status // a draft stays unlisted when the embed materializes it
		_ = p.Create()            // best-effort; ignore dup-key errors
	}
	return p, nil
}

// planAtLevel returns p priced at the level the purchase chose — a COPY, always,
// priced at exactly one of the prices the catalog publishes for that plan. An
// unpublished level is refused here, before any card is touched.
//
// It copies rather than repricing p because p is the AUTHORITY row: the same row
// admin.hanzo.ai edits, GET /v1/billing/plans serves, and every other
// subscription on this plan resolves through. A level is one customer's choice,
// so it belongs to one subscription, and a level written onto the shared row
// would be one persist away from repricing the tier for everyone.
//
// Where the choice then lives is what makes it survive: StartSubscription
// snapshots the plan it is handed onto sub.Plan, the snapshot persists with the
// subscription, and buildPeriodInvoice invoices sub.Plan.Price — so a
// subscription opened at a level renews at that level for its whole life,
// without the renewal path knowing levels exist.
func planAtLevel(p *plan.Plan, level int) (*plan.Plan, error) {
	price, err := p.LevelPrice(level)
	if err != nil {
		return nil, fmt.Errorf("plan %q is not sold at level %d: %w", p.Slug, level, err)
	}
	at := *p
	at.Price = price
	return &at, nil
}

// planAtInterval returns p billed over the period the purchase chose — a COPY,
// always, at a price the catalog publishes for that period. A period the plan is
// not sold over is refused here, before any card is touched.
//
// Price is collected in FULL once per period, and Advance makes a yearly
// plan's period a year, so a yearly subscription's Price is the whole year's
// money: AnnualTotal, the year the catalog states — Dev's $199. PriceAnnual is
// that year shown per month ($16.58) and is never multiplied back up: twelve of
// it is $198.96, four cents short on every renewal.
//
// The identity holding the two halves together is that MonthlyNormalizedCents
// reads AnnualTotal straight back to PriceAnnual: the price the revenue board
// reports is the price the catalog advertises, and neither side knows the other
// exists.
//
// A plan carrying no annual total is not sold annually. The free tier's is $0 and
// a contact-sales tier has no price at all, so a year of it is a $0 charge —
// which a card rail answers as a decline, blaming the buyer's card for a plan that
// was never on sale. Naming the real reason is the whole difference.
func planAtInterval(p *plan.Plan, interval types.Interval) (*plan.Plan, error) {
	at := *p
	switch interval {
	case "":
		// The plan exactly as published. Every client that predates this field
		// sends nothing and keeps buying what it bought before.
		return &at, nil
	case types.Monthly:
		if p.Interval == types.OneTime {
			return nil, fmt.Errorf("plan %q is sold as a one-time purchase", p.Slug)
		}
		return &at, nil
	case types.OneTime:
		if p.Interval != types.OneTime {
			return nil, fmt.Errorf("plan %q is not sold as a one-time purchase", p.Slug)
		}
		at.Interval, at.IntervalCount = types.OneTime, 1
		return &at, nil
	case types.Yearly:
		if p.Interval == types.OneTime {
			return nil, fmt.Errorf("plan %q is sold as a one-time purchase", p.Slug)
		}
		ann := p.AnnualTotal
		if ann <= 0 {
			ann = p.YearlyTotal()
		}
		if ann <= 0 {
			return nil, fmt.Errorf("plan %q is not sold annually", p.Slug)
		}
		at.Price = ann
		at.Interval = types.Yearly
		at.IntervalCount = 1
		return &at, nil
	}
	return nil, fmt.Errorf("plan %q is not sold by the %q; choose %q, %q or %q",
		p.Slug, interval, types.Monthly, types.Yearly, types.OneTime)
}

// planAt returns the plan this purchase opens at: one of the levels the catalog
// publishes, over one of the periods it publishes. It is the single answer to
// "what was bought", so the card path and the self-serve path price a purchase
// identically rather than by two call sites agreeing.
//
// A level and an annual period cannot be combined, because the catalog prices no
// such thing: `prices` is a ladder of the plan's RECURRING prices and priceAnnual
// is one figure standing against the base one. Max publishes ten rungs and a
// single $999 year, so Max at level 3 has a published monthly price ($299) and no
// published annual price whatsoever. The alternative is deriving one from the
// discount the other rungs happen to carry, which invents a price and charges a
// year of it up front. Refusing is the rule levels already follow — sell only what
// is published — and it is answered before any card is touched.
func planAt(p *plan.Plan, level int, interval types.Interval) (*plan.Plan, error) {
	if err := monthlyOnly(p, interval); err != nil {
		return nil, err
	}
	at, err := planAtLevel(p, level)
	if err != nil {
		return nil, err
	}
	if interval == types.Yearly && level != 0 {
		return nil, fmt.Errorf("plan %q is sold annually at its base price only, not at level %d", p.Slug, level)
	}
	return planAtInterval(at, interval)
}

// categoryPersonal is the category of the plans a person buys for themself.
const categoryPersonal = "personal"

// errPersonalMonthly refuses a personal plan sold by the year.
var errPersonalMonthly = errors.New("personal plans are sold monthly")

// monthlyOnly refuses a personal plan bought over a year: the personal ladder is
// sold by the month, whatever annual price its row carries, and a business plan
// (team, agency, enterprise) keeps its year. The period is the one asked for, or
// the row's own where none is asked, so a personal row stated by the year is
// refused as a yearly purchase is. It is asked before any other rule about the
// period, so the buyer reads this reason rather than a missing annual price. Only a
// purchase or a move onto a plan asks it; a renewal bills the subscription's own
// period and never does.
func monthlyOnly(p *plan.Plan, interval types.Interval) error {
	if p.Category == categoryPersonal && (interval == types.Yearly || p.Interval == types.Yearly) {
		return errPersonalMonthly
	}
	return nil
}

// createSubscription is the reusable CORE of subscription creation: seat gate →
// create the row → expand bundles → provision member seats. It does NOT enforce
// the C1-a paid-tier mint gate — that is the caller's job (the HTTP
// CreateBillingSubscription gates it; the card path is authorized by its settled
// charge). p carries the server-authoritative price; req.DefaultPaymentMethod is
// set on the row (the card path passes the vaulted payment-method id).
//
// It takes the datastore and the priced plan and nothing else, so it is reachable
// from a core as well as from an endpoint. The analytics emit belongs to the endpoint that
// rendered the result — it reads the collector off the request — so each
// entrypoint fires its own once this hands back the row.
//
// p is ALREADY priced at the chosen level and period (planAt), because the card
// path has to know the amount before it charges. So req.Level and req.Interval are
// the wire fields, and p.Price and p.Interval are the answer — this core reads
// them and never re-derives either.
func createSubscription(db *datastore.Datastore, p *plan.Plan, req *createSubscriptionRequest) (*subscription.Subscription, error) {
	// Seat gate: p, the plan's row, is the sole authority for per-seat-ness and
	// the seat floor (seatOf). A per-seat plan bills Price × quantity, never below
	// limits.minSeats, and member rows (each minting a per-user allotment) can
	// never exceed the seats paid for.
	quantity, err := seats(p, req.Quantity, req.priced, len(req.Members))
	if err != nil {
		return nil, err
	}

	// Create subscription
	sub := subscription.New(db)
	sub.UserId = req.UserId
	sub.StoreId = req.StoreId
	sub.DefaultPaymentMethod = req.DefaultPaymentMethod
	sub.ProviderType = "internal"
	if req.provider != "" {
		sub.ProviderType = req.provider
	}
	sub.DiscountPercent, sub.DiscountName = req.promoPercent, req.promoName
	sub.CustomerCents = req.customerCents
	sub.Quantity = quantity
	sub.Lines = req.priced
	sub.Test = req.Test

	if req.Metadata != nil {
		sub.Metadata = req.Metadata
	}

	// Initialize subscription lifecycle
	engine.StartSubscription(sub, p)
	if c := req.Collected; c != nil {
		c.open(sub)
	}
	if !req.starts.IsZero() {
		schedule(sub, req.starts)
	}

	if err := sub.Create(); err != nil {
		log.Error("Failed to create subscription: %v", err)
		return nil, err
	}

	// Bundle expansion. Plans declare their bundle list in the
	// canonical catalog (subscription.json:bundles) — e.g. "pro"
	// includes "world-pro", "team" includes "world-team", etc. Mint a
	// child zero-cost subscription for each bundled slug so the
	// downstream feature gate (world.hanzo.ai, chat, etc.) sees the
	// entitlement without the customer having to pay twice. The child
	// subscriptions reference the parent via Metadata.bundleParent so
	// cancellation can cascade them.
	bundled := bundledPlansForSlug(req.PlanId)
	for _, childSlug := range bundled {
		// A bundle child is ALWAYS zero-cost (the parent's invoice carries the
		// charge) and must NEVER touch the plan authority: persisting a Price=0,
		// envelope-less partial row there under-charged a DIRECT sub to the child
		// plan (prod: world-pro/world-team served $0), and on a HIT it would have
		// snapshotted the child's FULL price and double-charged. Build a LOCAL
		// zero-price snapshot from the embed — the authority is owned only by the
		// seed + CRUD. Mirrors provisionMembers' in-memory child copy.
		childPlan := childSnapshotPlan(db, childSlug)
		if childPlan == nil {
			log.Error("bundled plan %q not found for parent %q (skipping)", childSlug, req.PlanId, nil)
			continue
		}

		childSub := subscription.New(db)
		childSub.UserId = sub.UserId
		childSub.DefaultPaymentMethod = sub.DefaultPaymentMethod
		childSub.ProviderType = "bundle"
		childSub.Type = sub.Type
		childSub.Quantity = 1
		childSub.Test = sub.Test
		childMeta := map[string]interface{}{
			"bundleParent":     sub.Id(),
			"bundleParentPlan": req.PlanId,
		}
		for k, v := range req.Metadata {
			childMeta[k] = v
		}
		childSub.Metadata = childMeta
		engine.StartSubscription(childSub, childPlan)
		if !req.starts.IsZero() {
			schedule(childSub, req.starts)
		}
		childSub.PlanId = childSlug // stable label; the child plan is a local snapshot, not an authority row
		if err := childSub.Create(); err != nil {
			log.Error("Failed to create bundled subscription %q for parent %q: %v", childSlug, req.PlanId, err)
			continue
		}
	}

	// Seat → credits: one zero-price bundle-child row per member, so the
	// monthly allotment run grants each member their own per-user included
	// credit (never a multiplied org wallet).
	if p.PerSeat {
		if err := provisionMembers(db, sub, req.PlanId, p, req.Members); err != nil {
			log.Error("RECONCILE: subscription %s opened without all its member seats: %v", sub.Id(), err)
		}
	}

	return sub, nil
}

// bundledPlansForSlug returns the slugs of plans that ride along with
// a parent plan. Reads from the static catalog so we never need to hit
// the DB for plan metadata that is already baked into the binary.
func bundledPlansForSlug(slug string) []string {
	for i := range catalog {
		if catalog[i].Slug == slug {
			out := make([]string, len(catalog[i].Bundles))
			copy(out, catalog[i].Bundles)
			return out
		}
	}
	return nil
}
