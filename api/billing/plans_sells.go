package billing

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/api/promo"
	"hanzo.ai/commerce/billing/engine"
	"hanzo.ai/commerce/checkout"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/plan"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/util/json/http"
)

// Sells reports whether the brand a host resolves to sells this catalog. The
// host is reduced by the org endpoint's own table (checkout.BrandSlugForHost),
// so the brand a checkout page wears and the catalog it lists cannot disagree;
// an empty or unknown host is the deployment's default brand, as it is there.
func Sells(host string) bool {
	return checkout.BrandSlugForHost(host) == Seller
}

// sold is the purchase side of Sells: a plan bought on a host whose brand does
// not sell the catalog is a plan that is not there — the same 404 as a slug that
// never existed, before anything is charged or recorded.
func sold(c *zip.Ctx) bool {
	return Sells(checkout.RequestHost(c))
}

// ReadPlans is what this service sells on a host, optionally narrowed to one
// category and annotated with a live promo — the QUESTION, with no HTTP in it.
//
// It takes values rather than a request so a caller that is not a request can
// ask: the same catalog is read over the internal plane by a peer that holds no
// plan authority, and a copy of it there would be a second answer to "what do we
// sell and for how much" — the answer a customer is charged against.
//
// The host is the customer-facing one (see Sells): a brand that is not Seller
// gets an empty list. An empty category means "everything", which is what an
// absent query parameter has always meant here.
//
// The list is freshly allocated, never the shared catalog, so a caller may
// annotate its own copy without editing what the next reader sees. The error is
// the shape every core on this plane answers in; this read has no failure of its
// own, because an unreadable or empty plan authority falls back to the embedded
// catalog — loudly (planAuthorityRows logs) — rather than serving a blank list.
func ReadPlans(ctx context.Context, host, category string, pr *promo.Promo) ([]PlanView, error) {
	if !Sells(host) {
		return []PlanView{}, nil
	}
	// The DB plan authority (admin-editable) is the source of truth; the embed is a
	// LOUD-failing fallback (planAuthorityRows logs when it fires) so a failed seed
	// or query serves the known catalog, never a silently blank list.
	plans, ok := planAuthorityRows(ctx)
	if !ok {
		plans = listedCatalog()
	}
	if category == "" {
		return views(withPromo(pr, plans)), nil
	}

	filtered := make([]staticPlan, 0)
	for _, p := range plans {
		if p.Category == category {
			filtered = append(filtered, p)
		}
	}
	return views(withPromo(pr, filtered)), nil
}

// QuoteCoupon is the plan catalog as one coupon code would price it — a pure
// read: nothing is reserved and nothing is counted. Each paid plan the coupon
// covers is annotated with the code, its percent, how many months it discounts,
// the first month's charge under it and when it ends; every other row names why
// not in couponError. An
// empty code returns plans untouched, so a catalog read without one is the
// catalog exactly as it was.
//
// The first month is priced by engine.Discounted over the row's own promo and
// the coupon, the arithmetic the sale charges with. A plan the coupon would make
// free is not applicable, because the sale refuses a charge of nothing.
//
// It annotates a COPY. ReadPlans hands back a fresh list, and this keeps the
// rows it was given as they were.
func QuoteCoupon(ctx context.Context, plans []PlanView, code string) []PlanView {
	return QuoteCouponForCaller(ctx, plans, code)
}

// QuoteCouponForCaller prices the plan catalog for code and caller identities.
// The internal QA test-mode code (ILOVEHANZO) is quoted at $1.00 strictly for
// allowlisted Hanzo QA identities and answers unknown to everyone else.
func QuoteCouponForCaller(ctx context.Context, plans []PlanView, code string, identities ...string) []PlanView {
	if strings.TrimSpace(code) == "" {
		return plans
	}
	out := make([]PlanView, len(plans))
	copy(out, plans)
	if promo.IsTestModeCoupon(code) {
		allowed := promo.TestModeAllowed(identities...)
		for i := range out {
			r := &out[i]
			if !allowed {
				r.CouponError = promo.CouponUnknown
				continue
			}
			if r.Price <= 0 || r.ContactSales {
				r.CouponError = promo.CouponNotApplicable
				continue
			}
			r.CouponCode = promo.TestModeCoupon
			r.CouponPercent = 99
			r.CouponMonths = 1
			r.CouponFirstCents = promo.TestModePriceCents
			r.CouponTestMode = true
		}
		return out
	}
	offer, reason := promo.FindCoupon(ctx, code, time.Now())
	ends := ""
	if offer != nil && offer.End != nil {
		ends = offer.End.UTC().Format(time.RFC3339)
	}
	for i := range out {
		r := &out[i]
		if reason != "" {
			r.CouponError = reason
			continue
		}
		first := engine.Discounted(r.Price, r.PromoPercent, offer.Percent)
		if r.Price <= 0 || r.ContactSales || !offer.AppliesTo(r.Slug) || first <= 0 {
			r.CouponError = promo.CouponNotApplicable
			continue
		}
		r.CouponCode = offer.Code
		r.CouponPercent = offer.Percent
		r.CouponMonths = offer.Months
		r.CouponFirstCents = first
		r.CouponEnds = ends
	}
	return out
}

// ListPlans is the endpoint over ReadPlans. Catalog data is admin-editable and
// embedded as a fallback; the promo is admin-configured and resolved per request,
// and a coupon code, when one is asked about, is quoted by QuoteCoupon.
//
//	GET /v1/billing/plans
//	GET /v1/billing/plans?category=dns
//	GET /v1/billing/plans?coupon=50OFF
func ListPlans(c *zip.Ctx) error {
	plans, err := ReadPlans(c.Context(), checkout.RequestHost(c), c.Query("category"), promo.Active(c))
	if err != nil {
		return http.Fail(c, 500, "failed to list plans", err)
	}
	code := c.Query("coupon")
	if strings.TrimSpace(code) != "" {
		noStore(c)
	}
	return c.JSON(200, QuoteCouponForCaller(c.Context(), plans, code, userBillingKey(c), c.Header("X-User-Id"), c.Header("X-User-Email")))
}

// noStore marks an answer no cache may keep. A coupon quote is the code's
// standing NOW — its uses left, its window — so the catalog's public caching
// (an hour at the edge) must never answer it: a cached quote would advertise a
// coupon that is already used up, or hide one that just opened.
func noStore(c *zip.Ctx) {
	c.SetHeader("Cache-Control", "no-store")
	c.SetHeader("CDN-Cache-Control", "no-store")
}

// GetPlan returns a single plan by slug, annotated with the active platform promo.
//
//	GET /v1/billing/plans/:id
func GetPlan(c *zip.Ctx) error {
	id := c.Param("id")
	// A plan is found only where the catalog is on sale (see Seller).
	if !Sells(checkout.RequestHost(c)) {
		return http.Fail(c, 404, "plan not found", nil)
	}
	// DB authority first; embed is the loud-failing fallback (see ListPlans).
	plans, ok := planAuthorityRows(c.Context())
	if !ok {
		plans = listedCatalog()
	}
	for _, p := range plans {
		if p.Slug == id {
			return c.JSON(200, withPromo(promo.Active(c), []staticPlan{p})[0].view())
		}
	}
	return http.Fail(c, 404, "plan not found", nil)
}

// successor names the rung that answers for a slug the catalog stopped selling
// while subscriptions that recorded it are still live. It is read from the
// catalog — a plan's "replaces" list — so commerce and every other reader of
// @hanzo/plans answer a retired id identically.
//
// Every gate reads the catalog BY SLUG — paid-ness, tier, roster and
// the monthly allotment — and a retired slug is absent from it. Without this a
// holder of the old rung reads as unpaid and falls to Free while their renewal
// still bills. With it they are served the rung that replaced theirs; the price
// they pay is untouched, because renewal bills the plan snapshot stored on the
// subscription, never this catalog.
//
// It never makes a retired slug purchasable: purchase resolves through the plan
// authority, whose archived row is refused before a card is touched.
var successor map[string]string

// listCents is a plan's list price as the embed publishes it, by resolved slug:
// the monthly price in US cents, per seat on a per-seat plan. A contact-sales
// plan is priced by negotiation and reads as the most there is; a slug the
// catalog does not publish reads 0. It is the value a plan move is scored on — a
// move that raises it is a move toward something not yet paid for. The embed is
// immutable, so neither an admin price edit nor a hashid can move the score.
func listCents(slug string) int64 {
	p := lookupPlan(slug)
	if p == nil {
		return 0
	}
	if p.ContactSales {
		return math.MaxInt64
	}
	return p.Price
}

// servedAs is the catalog rung a subscription's slug is served as: itself, or its
// successor when the catalog retired it. An unknown slug answers as itself.
func servedAs(slug string) string {
	if p := lookupPlan(slug); p != nil {
		return p.Slug
	}
	return slug
}

// lookupPlan finds a plan by slug across all loaded plans, answering a retired
// slug with its successor. Returns nil if not found.
func lookupPlan(slug string) *staticPlan {
	if next, ok := successor[slug]; ok {
		slug = next
	}
	for i := range catalog {
		if catalog[i].Slug == slug {
			return &catalog[i]
		}
	}
	return nil
}

// IncludedMonthlyCents returns the recurring monthly included-usage allotment
// for a plan slug, in cents. Returns 0 when the plan is unknown or declares no
// included allotment. This is the single catalog-derived input to the monthly
// allotment grant — the dollar value is the plan's declared cloud credit
// (@hanzo/plans limits.includedCloudCredits / includedCloudCreditsPerUser,
// i.e. the cloud.included_credits_usd entitlement).
func IncludedMonthlyCents(slug string) int64 {
	p := lookupPlan(slug)
	if p == nil || p.Limits == nil {
		return 0
	}
	// The monthly allotment grants the plan's declared cloud-credit allowance:
	// @hanzo/plans publishes it as limits.includedCloudCredits (flat) or
	// includedCloudCreditsPerUser (per seat) — the canonical
	// cloud.included_credits_usd entitlement. includedCreditUsd is a legacy alias
	// no published plan sets. Prefer the real fields, in that order.
	usd := p.Limits.IncludedCloudCredits
	if usd == nil {
		usd = p.Limits.IncludedCloudCreditsPerUser
	}
	if usd == nil {
		usd = p.Limits.IncludedCreditUsd
	}
	if usd == nil || *usd <= 0 {
		return 0
	}
	return int64(*usd) * 100
}

// paidTier reports whether the plan identified by slug charges money — a monthly
// price above zero. This, NOT the included allotment, is what makes a subscription
// a paid tier: a free ($0) plan may still carry a small included credit as a perk
// (e.g. developer's $5/mo) yet stays self-serve. The price is read from the catalog
// by slug so a stored subscription's spoofable plan copy can never inflate it.
// Unknown slugs are not paid. The self-subscribe gate and the entitlement-anchor
// clamp gate on this; the allotment AMOUNT stays IncludedMonthlyCents.
//
// A CONTACT-SALES plan counts as paid even though it stores Price=0. Its price is
// null, not free — the row records "talk to us", and a plan you must negotiate for
// is by definition not self-serve. Reading Price alone made a null-priced plan
// indistinguishable from a $0 one, so a catalog holding a contact-sales tier with
// a real included allotment would let an org admin self-subscribe and mint it with
// no payment. That was previously true only by luck: the tier with the large
// allotment happened to also carry a large price, and the null-priced tier happened
// to carry no allotment. Luck is not the gate.
func paidTier(slug string) bool {
	p := lookupPlan(slug)
	return p != nil && (p.Price > 0 || p.ContactSales)
}

// paidRow reports whether the plan a subscription was sold on charges money. A
// slug the catalog publishes answers from the catalog (paidTier); a plan only the
// plan authority holds — a private plan made for one customer — answers from the
// snapshot the subscription carries, the price and contactSales it was sold at.
//
// A comp is a paid plan given away. Its snapshot is held at price 0 so it adds
// nothing to MRR, and read from that snapshot a comp of a plan only the authority
// holds was no paid plan at all: not the subject's plan (holdsPlan), so a record
// naming it in replaces was told the account held nothing to replace, and it
// conferred no tier.
//
// So a comp is judged by the price its plan listed at when it was given
// (metadata "listCents"), and its contactSales: a comp of a paid plan is a paid
// plan. A comp recorded before the price was kept beside it was always of a paid
// plan, and reads as one.
func paidRow(s *subscription.Subscription) bool {
	if s.Type == subscription.External && strings.EqualFold(strings.TrimSpace(s.ProviderType), processorComp) {
		if _, kept := s.Metadata["listCents"]; kept {
			return metaInt64(s.Metadata, "listCents", 0) > 0 || s.Plan.ContactSales
		}
		return true
	}
	return paidPlan(subscriptionSlug(s), &s.Plan)
}

// paidPlan is paidRow asked of a plan before it is on a subscription: the catalog
// answers for a slug it publishes, and p, the row the plan authority holds, for one
// it does not. The gates that open a row or move one onto p ask this, so they read
// the same authority the tier reads once p is the row's snapshot.
func paidPlan(slug string, p *plan.Plan) bool {
	if lookupPlan(slug) != nil {
		return paidTier(slug)
	}
	return p.Price > 0 || p.ContactSales
}

// subscriptionSlug is the plan slug a subscription is on: its snapshot's, else the
// id it stored.
func subscriptionSlug(s *subscription.Subscription) string {
	if s.Plan.Slug != "" {
		return s.Plan.Slug
	}
	return s.PlanId
}

// group is the team a plan is a seat type of, read from the catalog by slug: ""
// for a plan sold alone.
func group(slug string) string {
	if p := lookupPlan(slug); p != nil {
		return p.Group
	}
	return ""
}

// seat is what a plan row says of its seats: whether each one is billed (per
// seat), and the fewest and the most a subscription to it holds, counted over
// every seat type a team holds. The row is the authority — the row a sale is
// priced from, GET /v1/billing/plans serves and a SuperAdmin restates — so a seat
// plan's terms move with its price and never need a release.
type seat struct {
	each        bool
	least, most int
}

// seatCeiling is the most seats any subscription holds. Every path that charges
// a per-seat plan multiplies its price by the seats in int64 cents, and this
// keeps that product far inside int64 for any price the catalog can state.
const seatCeiling = 10000

// seatOf is the seat terms of a plan row in hand: limits.minSeats (the ONE
// canonical home for seat minimums) and limits.maxMembers, since a seat past it
// could seat no one, bound a per-seat plan; a flat plan is one seat.
func seatOf(p *plan.Plan) seat { return termsOf(p.PerSeat, p.Limits) }

func termsOf(each bool, l *planLimits) seat {
	s := seat{each: each, least: 1, most: seatCeiling}
	if !each || l == nil {
		return s
	}
	if l.MinSeats != nil && *l.MinSeats > 1 {
		s.least = *l.MinSeats
	}
	if l.MaxMembers != nil && *l.MaxMembers > 0 && *l.MaxMembers < seatCeiling {
		s.most = *l.MaxMembers
	}
	return s
}

// errSeatsUnread is a plan whose seat terms could not be read. Nothing that moves
// seats or money goes on without them: the embed is not the row, and a row sold
// per seat that the embed sells by quote would read as one seat.
var errSeatsUnread = errors.New("the plan's seat terms could not be read; nothing was changed")

// seatFor reads the seat terms of the plan slug names off the plan authority's
// row, for a path that holds the slug and not the row. The embed answers only for
// a slug no row holds; a read that fails is errSeatsUnread, never the embed's
// answer. A retired slug answers as its successor, as lookupPlan does.
func seatFor(slug string) (seat, error) {
	if next, ok := successor[slug]; ok {
		slug = next
	}
	row := plan.New(plan.AuthorityDB(context.Background()))
	ok, err := row.Query().Filter("Slug=", slug).Get()
	switch {
	case err != nil:
		log.Error("billing plans: authority read of %q FAILED: %v", slug, err, nil)
		return seat{}, errSeatsUnread
	case ok:
		return seatOf(row), nil
	}
	if p := lookupPlan(slug); p != nil {
		return termsOf(p.PerSeat, p.Limits), nil
	}
	return termsOf(false, nil), nil
}

// refusal is why quantity seats of slug and the lines' seats cannot be held, or
// "" when they can: a per-seat plan holds at least its floor and at most its
// ceiling, counted over every seat type.
func (s seat) refusal(slug string, quantity int, lines []subscription.Line) string {
	team := quantity + lineSeats(lines)
	if team > s.most {
		return fmt.Sprintf("plan %q holds at most %d seats (got %d)", slug, s.most, team)
	}
	if s.each && team < s.least {
		return fmt.Sprintf("plan %q requires at least %d seats (got %d)", slug, s.least, team)
	}
	return ""
}

// AgentsIncluded and BotsIncluded report how many of each the plan may RUN,
// read from the catalog by slug — the same embed every other gate reads, so
// what is enforced cannot disagree with what was published.
//
// These bound CONCURRENCY and nothing else. What an agent costs is its runtime,
// metered by the hour, so these numbers never appear in an invoice line; a
// caller that treats "includes 1 bot" as a month of free compute is reading a
// capacity as an allowance, and a resident bot's month is ~720 hours of it.
//
// The bool is the point. Every sibling accessor above returns a bare number
// because a missing value has a safe reading there: no allotment is no grant,
// no minimum is one seat. A missing CAPACITY has no safe number. Zero would
// refuse a customer their first agent, and a large default would give an
// unbounded roster away, so the catalog's silence is returned AS silence and
// the caller decides — enforce a known bound, or serve without one.
//
// -1 is unlimited, the convention the catalog already uses for MaxMembers and
// licensing.seats. Callers compare against it before comparing against a count.
func AgentsIncluded(slug string) (int, bool) { return roster(slug, agentSeat) }

// BotsIncluded is AgentsIncluded for the persistent-bot kind.
func BotsIncluded(slug string) (int, bool) { return roster(slug, botSeat) }

// seatKind selects which roster count to read. Two kinds today, and the reason
// they share one reader is that "how many does this plan include" is one
// question — a second copy of the lookup is a second place for the unknown-vs-
// zero rule to be got wrong.
type seatKind int

const (
	agentSeat seatKind = iota
	botSeat
)

func roster(slug string, kind seatKind) (int, bool) {
	p := lookupPlan(slug)
	if p == nil || p.Limits == nil {
		return 0, false
	}
	n := p.Limits.Agents
	if kind == botSeat {
		n = p.Limits.Bots
	}
	if n == nil {
		return 0, false
	}
	return *n, true
}

// Plan is the exported snapshot used by external seeders (e.g. the
// Stripe parity seed in commerce.go). It mirrors the subset of fields
// the seed populates onto seed.Plan, with field names that match the
// caller's expectations (PriceMonth / PriceYear are cent-denominated
// monthly + annual prices). Internal callers stick with staticPlan;
// this type exists so the public surface doesn't leak the unexported
// shape and so we can evolve them independently.
type Plan struct {
	Slug        string
	Name        string
	Description string
	Category    string
	PriceMonth  int64
	PriceYear   int64
	Currency    string
}

// StaticPlans returns a snapshot of the embedded plan catalog as the
// exported Plan shape. The slice is freshly allocated so callers may
// mutate freely without bleeding into the canonical catalog var.
func StaticPlans() []Plan {
	out := make([]Plan, 0, len(catalog))
	for _, p := range listedCatalog() {
		out = append(out, toPlan(&p))
	}
	return out
}

// listedCatalog is the embedded catalog less every entry that is not on sale —
// draft, private and archived, by the predicate the authority rows answer
// (plan.ListedStatus): what the embed may SELL when the plan authority cannot
// answer. Such an entry still resolves (lookupPlan); it is never listed here, so
// the fallback cannot offer a price the seed holds unlisted.
func listedCatalog() []staticPlan {
	out := make([]staticPlan, 0, len(catalog))
	for _, p := range catalog {
		if plan.ListedStatus(p.Status) {
			out = append(out, p)
		}
	}
	return out
}

// LookupStaticPlan resolves a single plan by slug from the embedded
// catalog and returns it in the exported Plan shape. Returns nil when
// the slug is unknown. It is the single-plan analogue of StaticPlans
// and shares the same staticPlan -> Plan projection, so external
// seeders (e.g. cmd/grant) never touch the unexported wire type.
func LookupStaticPlan(slug string) *Plan {
	sp := lookupPlan(slug)
	if sp == nil {
		return nil
	}
	p := toPlan(sp)
	return &p
}

// toPlan projects the internal staticPlan wire type onto the exported
// Plan shape. Single source of truth for the field mapping used by both
// StaticPlans and LookupStaticPlan.
func toPlan(p *staticPlan) Plan {
	return Plan{
		Slug:        p.Slug,
		Name:        p.Name,
		Description: p.Description,
		Category:    p.Category,
		PriceMonth:  p.Price,
		PriceYear:   p.annual(),
		Currency:    p.Currency,
	}
}
