package billing

import (
	"embed"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"hanzo.ai/commerce/api/promo"
	"hanzo.ai/commerce/models/plan"
	"hanzo.ai/commerce/models/types/currency"
	types "hanzo.ai/commerce/types"
)

//go:embed plans/subscription.json
var subscriptionJSON embed.FS

//go:embed plans/dns.json
var dnsJSON embed.FS

// planLimits is the catalog `limits` block. It is an ALIAS of plan.Limits, not a
// second declaration: the block is plan data, so it lives with the plan, and the
// catalog JSON, the stored row and this wire type are then one shape by
// construction rather than by three structs agreeing.
type planLimits = plan.Limits

// canonicalPlan is the JSON shape from @hanzo/plans/*.json.
//
// Bundles: a plan can grant entitlement to other plans without
// charging separately for them. Example: subscribing to "pro"
// auto-grants "world-pro" because `"bundles": ["world-pro"]` is set on
// the pro tier. The reverse view `includedIn` lets product surfaces
// (world.hanzo.ai, chat, etc.) tell users "this plan is included in
// these higher tiers" so the upsell story is symmetric.
type canonicalPlan struct {
	ID string `json:"id"`
	// Replaces lists retired ids this plan answers for (see successor).
	Replaces     []string `json:"replaces,omitempty"`
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	PriceMonthly *float64 `json:"priceMonthly"` // dollars per month (null for custom)
	PriceAnnual  *float64 `json:"priceAnnual"`  // dollars per month billed annually (null for custom)
	// Prices is every price the plan is sold at, in dollars per month, ascending,
	// with Prices[0] == PriceMonthly. Absent for a plan sold at one price.
	Prices   []float64 `json:"prices,omitempty"`
	Category string    `json:"category"`
	// Group is the team this per-seat plan is a seat type of ("team"): plans of
	// one group are sold together on one subscription, and the group's minSeats
	// and maxMembers count all their seats.
	Group        string `json:"group,omitempty"`
	Popular      bool   `json:"popular,omitempty"`
	ContactSales bool   `json:"contactSales,omitempty"`
	// Status is the catalog's word on whether the plan is sold: absent or "active"
	// is on sale; "draft" (published for review), "private" (staff assign it, and a
	// card buys it only at a price agreed with that customer) and "archived"
	// (retired) are listed nowhere and refused by every purchase entrypoint (see
	// plan.Listed). A deploy that carries such a row creates it unlisted, so no
	// checkout charges its list price until the catalog makes it active.
	Status       string            `json:"status,omitempty"`
	Features     []string          `json:"features"`
	Capabilities map[string]string `json:"capabilities,omitempty"`
	// Usage is the catalog's display block for a rung of the personal ladder.
	// Commerce reads only its multiple, which says the plan is a rung a retired
	// holder may be moved onto (migrateRetired); the figures are cloud's usage
	// policy, not commerce's. A rung with no caps states no multiple.
	Usage *struct {
		Multiple  *int   `json:"multiple"`
		Policy    string `json:"policy,omitempty"`
		Unlimited bool   `json:"unlimited,omitempty"`
	} `json:"usage,omitempty"`
	Bundles    []string    `json:"bundles,omitempty"`    // slugs of plans whose entitlement this plan also grants
	IncludedIn []string    `json:"includedIn,omitempty"` // slugs of plans that include this plan as a bundle
	Limits     *planLimits `json:"limits,omitempty"`
	// PriceRef carries the catalog's billing reference; recurring.per_seat marks
	// the plan as billed per seat (price × quantity, floored at limits.minSeats).
	PriceRef *struct {
		Recurring *struct {
			PerSeat bool `json:"per_seat"`
			// AnnualTotalUSD is the money a year charges, in dollars. The catalog
			// states it per plan because no one discount rate produces its annual
			// prices, and priceAnnual beside it is only that total over twelve.
			AnnualTotalUSD *float64 `json:"annual_total_usd,omitempty"`
		} `json:"recurring,omitempty"`
		// OneTime marks a plan sold as a single non-recurring charge (e.g. a lifetime
		// license). The price is the one-time amount in cents. A one-time plan
		// contributes no MRR.
		OneTime *bool `json:"one_time,omitempty"`
	} `json:"price_ref,omitempty"`
	Payouts *struct {
		IdleResalePercent int    `json:"idleResalePercent"`
		Description       string `json:"description"`
	} `json:"payouts,omitempty"`
	// Entitlements is the catalog's typed entitlement block. Only the licensing.*
	// keys are read here — they decide what a subscriber may RUN, so they must be
	// persisted onto the plan row rather than re-read from the catalog at question
	// time (see plan.Licensing). The other namespaces (ai.*, cloud.*, commerce.*)
	// are served from the catalog by the plans vocabulary and are not row data.
	Entitlements struct {
		Products []string `json:"licensing.product_ids,omitempty"`
		Apps     []string `json:"licensing.app_ids,omitempty"`
		Features []string `json:"licensing.engine_features,omitempty"`
		Seats    *int     `json:"licensing.seats,omitempty"`
		// EarlyAccess is licensing.early_access: the tier's subscribers open every
		// product in beta without applying.
		EarlyAccess bool `json:"licensing.early_access,omitempty"`
	} `json:"entitlements,omitempty"`
}

// licensingOf projects the catalog's licensing.* entitlement keys onto the row's
// typed block, or nil when the tier licenses nothing. nil rather than an empty
// struct so "licenses nothing" and "we never recorded it" stay distinguishable on
// the row — Backfill only fills the second.
func licensingOf(cp *canonicalPlan) *plan.Licensing {
	e := cp.Entitlements
	if len(e.Products) == 0 && len(e.Apps) == 0 && len(e.Features) == 0 && e.Seats == nil && !e.EarlyAccess {
		return nil
	}
	return &plan.Licensing{Products: e.Products, Apps: e.Apps, Features: e.Features, Seats: e.Seats, EarlyAccess: e.EarlyAccess}
}

// staticPlan is a plan as this package reads it — from the embed or an authority
// row — with every limit the row holds. Gates read it; it never leaves the
// package whole: what is served is its PlanView.
type staticPlan struct {
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Category    string `json:"category"`
	// Group is canonicalPlan.Group: the team this plan is a seat type of, which a
	// checkout reads to sell its seat types together.
	Group string `json:"group,omitempty"`
	Price int64  `json:"price"` // monthly price in cents (0 = free)
	// PriceAnnual is the annual price in cents per month, for display, and null
	// where the catalog states none: a plan sold by the month only (advisory,
	// dedicated) or a sales call. Null is not $0 — a $0 annual price on a plan
	// that charges would advertise a free year of it.
	PriceAnnual *int64 `json:"priceAnnual"`
	// AnnualTotal is what a year of the plan charges, in cents (plan.AnnualTotal).
	// Absent for a plan not sold by the year.
	AnnualTotal int64 `json:"annualTotal,omitempty"`
	// Prices is every price this plan is sold at, in cents, ascending, with
	// Prices[0] == Price. A client renders one control over this list and sends
	// back the INDEX it landed on (subscribe/card's `level`) — never a price. It
	// is absent for a plan sold at a single price, so a client that ignores it
	// keeps working and a plan that gains a ladder needs no client release.
	Prices        []int64 `json:"prices,omitempty"`
	Currency      string  `json:"currency"`
	Interval      string  `json:"interval"`
	IntervalCount int     `json:"intervalCount"`
	ContactSales  bool    `json:"contactSales,omitempty"`
	Popular       bool    `json:"popular,omitempty"`
	// Status is plan.Plan.Status as the catalog states it: "" and "active" are on
	// sale; "draft", "private" and "archived" are not, and the public answer never
	// carries one of those.
	Status string `json:"status,omitempty"`
	// PromoPercent / PromoUntil surface the ACTIVE, admin-configured platform plan
	// promo for this plan (percent off + when it ends) — sourced from the promo
	// package (a Promotion), never hardcoded in the catalog. Zero/empty when no promo
	// covers this plan, so the client shows a discount only while one is live.
	PromoPercent int      `json:"promoPercent,omitempty"`
	PromoUntil   string   `json:"promoUntil,omitempty"`
	Features     []string `json:"features,omitempty"`
	Bundles      []string `json:"bundles,omitempty"`    // see canonicalPlan.Bundles
	IncludedIn   []string `json:"includedIn,omitempty"` // see canonicalPlan.IncludedIn
	// PerSeat marks a plan billed per seat (catalog price_ref.recurring.per_seat):
	// invoices charge Price × subscription quantity, floored at Limits.MinSeats.
	PerSeat bool        `json:"perSeat,omitempty"`
	Limits  *planLimits `json:"limits,omitempty"`
	// Licensing is what the tier licenses — carried so the seed can persist it onto
	// the row, where it survives the tier's retirement.
	Licensing *plan.Licensing `json:"licensing,omitempty"`
	// Multiplier is the plan's usage multiple relative to Pro (1, 5, 10, 25; nil for Free and Unlimited).
	// UsagePolicy distinguishes Free ("daily") from Unlimited ("unlimited") and metered tiers ("metered").
	Multiplier   *int              `json:"multiplier,omitempty"`
	UsagePolicy  string            `json:"usagePolicy,omitempty"`
	Capabilities map[string]string `json:"capabilities,omitempty"`
	// Multiple is the rung's usage multiple as the catalog states it, 0 for a
	// plan that is no rung of the ladder or has no caps. Internal to migrateRetired.
	Multiple int `json:"-"`
	// Entitlements and Replaces are the vendored catalog's entitlement block and
	// renamed slugs, carried so the one import writes them onto the row. Neither
	// is served here: what a plan grants is read off its row.
	Entitlements map[string]any `json:"-"`
	Replaces     []string       `json:"-"`
}

// PlanView is a plan as this service SELLS it — the wire type GET /billing/plans
// returns and the internal plane forwards, promo annotation and all. Fields match
// the Plan type in the billing frontend's commerce-client.ts.
//
// It is a staticPlan whose limits are narrowed to Capacity: the outer Limits
// shadows the embedded one on the wire, so a row's limits block is never served
// verbatim and a figure an older catalog or an admin edit left on a row cannot
// reach a customer.
type PlanView struct {
	staticPlan
	Limits *Capacity `json:"limits,omitempty"`
	// Reload is the automatic reload buying the plan switches on (planReload): the
	// row's own, or DefaultReload for a paid plan whose row states none, absent for
	// a plan that charges nothing or whose row switches it off. These are the terms
	// a checkout shows the buyer before they pay, and the buyer may decline them.
	Reload *Recharge `json:"reload,omitempty"`
	// The coupon quote, present only when the catalog was read with a coupon
	// code (QuoteCoupon). A paid plan the coupon covers carries its code, its
	// percent, how many monthly periods it takes that percent off (couponMonths,
	// from the first paid one: 1 for a first-month coupon), what each of those
	// months charges under it (couponFirstCents: monthly, per seat on a per-seat
	// plan like price, after any promo) and when it stops being redeemable; every
	// other row carries couponError instead — unknown, expired, exhausted or
	// not_applicable.
	CouponCode       string `json:"couponCode,omitempty"`
	CouponPercent    int    `json:"couponPercent,omitempty"`
	CouponMonths     int    `json:"couponMonths,omitempty"`
	CouponFirstCents int64  `json:"couponFirstCents,omitempty"`
	CouponEnds       string `json:"couponEnds,omitempty"`
	CouponError      string `json:"couponError,omitempty"`
	CouponTestMode   bool   `json:"couponTestMode,omitempty"`
}

// Capacity is what a plan's limits say in public: how many of a thing the plan
// may hold — agents, bots, workspace guests, org members, billable seats, and the
// DNS product's zones, records and daily queries. It carries no AI usage figure:
// what a plan allows of AI is cloud's usage policy (apps/ai/limits), read at
// /v1/ai/limits, and a figure here would be a second statement of it that
// customers read and nothing enforces. Credit grants stay off it too.
//
// It does carry how an organization orders a seat plan (plan.Limits Ordered), in
// whole dollars: the per-member monthly spend limits the order offers and the one
// it starts on, the starting balance in months of the seats' price, and the most a
// starting balance may be, which a card sale enforces.
type Capacity struct {
	Agents         *int  `json:"agents,omitempty"`
	Bots           *int  `json:"bots,omitempty"`
	TeamGuests     *int  `json:"teamGuests,omitempty"`
	MaxMembers     *int  `json:"maxMembers,omitempty"`
	MinSeats       *int  `json:"minSeats,omitempty"`
	Zones          *int  `json:"zones,omitempty"`
	RecordsPerZone *int  `json:"recordsPerZone,omitempty"`
	QueriesPerDay  *int  `json:"queriesPerDay,omitempty"`
	SpendLimits    []int `json:"spendLimits,omitempty"`
	SpendLimit     *int  `json:"spendLimit,omitempty"`
	BalanceMonths  *int  `json:"balanceMonths,omitempty"`
	BalanceCeiling *int  `json:"balanceCeiling,omitempty"`
	InvoiceDays    *int  `json:"invoiceDays,omitempty"`
	GraceDays      *int  `json:"graceDays,omitempty"`
}

// Recharge is a plan's automatic reload as the catalog serves it: buying the plan
// switches on a rule that charges the buyer's card AmountCents whenever its
// available balance falls below ThresholdCents, at most PerDay times a UTC day
// (0 = no daily limit).
type Recharge struct {
	ThresholdCents int64 `json:"thresholdCents"`
	AmountCents    int64 `json:"amountCents"`
	PerDay         int   `json:"perDay"`
}

// rechargeOf is the reload terms buying a plan priced at price switches on
// (planReload), nil when it switches none. PerDay is the row's ReloadsPerDay, and
// the package's ReloadsPerDay when the row states no bound.
func rechargeOf(price int64, l *planLimits) *Recharge {
	reload := planReload(currency.Cents(price), l)
	if reload == nil {
		return nil
	}
	r := Recharge{ThresholdCents: reload.ThresholdCents, AmountCents: reload.AmountCents, PerDay: ReloadsPerDay}
	if l != nil && l.ReloadsPerDay != nil && *l.ReloadsPerDay >= 0 {
		r.PerDay = *l.ReloadsPerDay
	}
	return &r
}

// capacityOf reads a plan's capacities off its limits, nil when it states none.
// It only reads: the row is never written.
func capacityOf(l *planLimits) *Capacity {
	if l == nil {
		return nil
	}
	c := Capacity{
		Agents:         l.Agents,
		Bots:           l.Bots,
		TeamGuests:     l.TeamGuests,
		MaxMembers:     l.MaxMembers,
		MinSeats:       l.MinSeats,
		Zones:          l.Zones,
		RecordsPerZone: l.RecordsPerZone,
		QueriesPerDay:  l.QueriesPerDay,
		SpendLimits:    l.SpendLimits,
		SpendLimit:     l.SpendLimit,
		BalanceMonths:  l.BalanceMonths,
		BalanceCeiling: l.BalanceCeiling,
		InvoiceDays:    l.InvoiceDays,
		GraceDays:      l.GraceDays,
	}
	if c.Agents == nil && c.Bots == nil && c.TeamGuests == nil && c.MaxMembers == nil && c.MinSeats == nil &&
		c.Zones == nil && c.RecordsPerZone == nil && c.QueriesPerDay == nil && !l.Ordered() &&
		c.InvoiceDays == nil && c.GraceDays == nil {
		return nil
	}
	return &c
}

// view is the plan as it is served. A personal plan is sold by the month only
// (monthlyOnly), so it advertises no annual price whatever its row carries.
func (p staticPlan) view() PlanView {
	if p.Category == categoryPersonal || types.Interval(p.Interval) == types.OneTime {
		p.PriceAnnual, p.AnnualTotal = nil, 0
	}
	v := PlanView{staticPlan: p, Limits: capacityOf(p.Limits), Reload: rechargeOf(p.Price, p.Limits)}
	if types.Interval(p.Interval) == types.OneTime {
		v.Reload = nil
	}
	return v
}

// views serves a list of plans, in order.
func views(plans []staticPlan) []PlanView {
	out := make([]PlanView, len(plans))
	for i, p := range plans {
		out[i] = p.view()
	}
	return out
}

// catalog contains every plan this service sells, loaded at init from the
// operator's directory when one is named and from the embed otherwise. It was
// `catalog` — a brand in an identifier, in a package a second brand is meant
// to be able to run.
// Subscription plans have category "personal", "team", or "enterprise".
// DNS plans have category "dns".
var catalog []staticPlan

// dnsPlans is a filtered view containing only DNS plans for the /dns/plans endpoint.
var dnsPlans []staticPlan

// catalogBySlug maps each catalog plan slug to its index in catalog for O(1)
// lookup and canonical embed-order sorting on hot billing paths.
var catalogBySlug map[string]int

func init() {
	catalog = loadPlansFromEmbed(subscriptionJSON, "plans/subscription.json")
	successor = successorsFromEmbed(subscriptionJSON, "plans/subscription.json")

	dns := loadPlansFromEmbed(dnsJSON, "plans/dns.json")
	dnsPlans = dns
	catalog = append(catalog, dns...)

	catalogBySlug = make(map[string]int, len(catalog))
	for i := range catalog {
		catalogBySlug[catalog[i].Slug] = i
	}
}

// loadPlansFromEmbed reads an embedded JSON file and converts canonical plans
// to the staticPlan wire format. Panics on failure because plan data is required
// for the service to operate.
func loadPlansFromEmbed(fs embed.FS, path string) []staticPlan {
	data, err := fs.ReadFile(path)
	if err != nil {
		panic(fmt.Sprintf("billing: failed to read embedded %s: %v", path, err))
	}

	plans, err := parsePlans(data)
	if err != nil {
		panic(fmt.Sprintf("billing: failed to parse %s: %v", path, err))
	}
	return plans
}

// successorsFromEmbed reads the one per-rung fact the plan view does not carry:
// each plan's "replaces" list (retired id → replacing plan id). A retired id
// named twice panics: the catalog would be answering one subscription two ways.
func successorsFromEmbed(fs embed.FS, path string) map[string]string {
	data, err := fs.ReadFile(path)
	if err != nil {
		panic(fmt.Sprintf("billing: failed to read embedded %s: %v", path, err))
	}
	var canonical []canonicalPlan
	if err := json.Unmarshal(data, &canonical); err != nil {
		panic(fmt.Sprintf("billing: failed to parse %s: %v", path, err))
	}
	out := map[string]string{}
	for _, cp := range canonical {
		for _, old := range cp.Replaces {
			if prev, dup := out[old]; dup {
				panic(fmt.Sprintf("billing: %s: %q is replaced by both %q and %q", path, old, prev, cp.ID))
			}
			out[old] = cp.ID
		}
	}
	return out
}

// parsePlans is the ONE decoder. It was inline in the embed reader, so a second
// source would have meant a second copy of the projection — and the projection
// is what decides which JSON field becomes which charged column.
func parsePlans(data []byte) ([]staticPlan, error) {
	var canonical []canonicalPlan
	if err := json.Unmarshal(data, &canonical); err != nil {
		return nil, err
	}

	plans := make([]staticPlan, len(canonical))
	for i, cp := range canonical {
		sp := staticPlan{
			Slug:          cp.ID,
			Name:          cp.Name,
			Description:   cp.Description,
			Category:      cp.Category,
			Group:         cp.Group,
			Currency:      "usd",
			Interval:      string(types.Monthly),
			IntervalCount: 1,
			ContactSales:  cp.ContactSales,
			Popular:       cp.Popular,
			Status:        cp.Status,
			Features:      cp.Features,
			Capabilities:  cp.Capabilities,
			Bundles:       cp.Bundles,
			IncludedIn:    cp.IncludedIn,
		}

		if cp.PriceMonthly != nil {
			sp.Price = int64(math.Round(*cp.PriceMonthly * 100))
		}
		if cp.PriceAnnual != nil {
			annual := int64(math.Round(*cp.PriceAnnual * 100))
			sp.PriceAnnual = &annual
		}
		for _, d := range cp.Prices {
			sp.Prices = append(sp.Prices, int64(math.Round(d*100)))
		}
		if cp.PriceRef != nil && cp.PriceRef.Recurring != nil {
			sp.PerSeat = cp.PriceRef.Recurring.PerSeat
			if t := cp.PriceRef.Recurring.AnnualTotalUSD; t != nil {
				sp.AnnualTotal = int64(math.Round(*t * 100))
			}
		}
		if cp.PriceRef != nil && cp.PriceRef.OneTime != nil && *cp.PriceRef.OneTime {
			sp.Interval = string(types.OneTime)
		}
		// A row that states no total is sold by the year at twelve of its annual
		// price — the dns rows, whose per-month figures are whole dollars. The
		// catalog states the total wherever twelve months would not add up to it.
		if sp.AnnualTotal == 0 {
			sp.AnnualTotal = sp.annual() * 12
		}
		sp.Limits = cp.Limits
		sp.Licensing = licensingOf(&canonical[i])
		if cp.Usage != nil {
			if cp.Usage.Multiple != nil {
				m := *cp.Usage.Multiple
				sp.Multiple = m
				sp.Multiplier = &m
			}
			switch {
			case cp.Usage.Policy != "":
				sp.UsagePolicy = cp.Usage.Policy
			case cp.Usage.Unlimited:
				sp.UsagePolicy = "unlimited"
			case cp.Usage.Multiple != nil && *cp.Usage.Multiple > 0:
				sp.UsagePolicy = "metered"
			}
		} else if cp.Category == categoryPersonal && sp.Price == 0 && !cp.ContactSales {
			sp.UsagePolicy = "daily"
		}
		sp.Replaces = cp.Replaces

		plans[i] = sp
	}

	// The whole entitlement block, as the catalog wrote it. canonicalPlan reads
	// only its licensing.* keys, typed; the row carries all of it.
	var blocks []struct {
		Entitlements map[string]any `json:"entitlements"`
	}
	if err := json.Unmarshal(data, &blocks); err != nil {
		return nil, err
	}
	for i := range plans {
		plans[i].Entitlements = blocks[i].Entitlements
		if plans[i].Entitlements == nil {
			plans[i].Entitlements = map[string]any{}
		}
	}

	return plans, nil
}

// annual is the plan's annual price as the row stores it: zero where the catalog
// states none. The row keeps money non-nullable, as it does Price beside
// ContactSales, and annualOf reads that zero back as null.
func (p *staticPlan) annual() int64 {
	if p.PriceAnnual == nil {
		return 0
	}
	return *p.PriceAnnual
}

// withPromo returns a COPY of the catalog (never the shared catalog var) with
// each paid plan annotated by the ACTIVE, admin-configured platform promo. Applying
// it here — at the read edge — is what makes the discount admin-controlled: the
// catalog JSON carries no promo, the promo package (a Promotion) is the single
// source, and a plan shows a discount only while a promo is live and covers it.
//
// The live promo is passed IN. Resolving it is a read of the reserved platform
// namespace off the request (promo.Active), and taking the resolved value keeps
// the annotation usable by a caller that has no request. A nil promo annotates
// nothing and the plans come back at list price.
func withPromo(pr *promo.Promo, plans []staticPlan) []staticPlan {
	out := make([]staticPlan, len(plans))
	copy(out, plans)
	if pr == nil {
		return out
	}
	until := ""
	if pr.End != nil {
		until = pr.End.UTC().Format(time.RFC3339)
	}
	for i := range out {
		// Only PAID plans carry a percent-off promo (a $0 plan has nothing to discount).
		if out[i].Price > 0 && types.Interval(out[i].Interval) != types.OneTime && pr.AppliesTo(out[i].Slug) {
			out[i].PromoPercent = pr.PercentOff
			out[i].PromoUntil = until
		}
	}
	return out
}

// Seller is the brand this catalog is sold under. @hanzo/plans is the Hanzo
// product's ladder — its rungs are rooms in the hanzo.ai app and Hanzo's models —
// so it is on sale where the request's host resolves to Hanzo and nowhere else.
//
// Every brand's pay host reads the one endpoint below, and each of them listed
// this ladder under its own name: pay.lux.cloud and pay.zoo.cloud offered Pro
// and Max as if Lux and Zoo sold them. A brand that publishes no catalog of its
// own sells nothing, which is an empty list and never somebody else's.
const Seller = "hanzo"
