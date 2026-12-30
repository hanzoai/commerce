package billing

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/billing/engine"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/billinginvoice"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/paymentorg"
	"hanzo.ai/commerce/models/plan"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/models/types/currency"
	types "hanzo.ai/commerce/types"
	"hanzo.ai/commerce/util/json/http"
)

// childSnapshotPlan builds a ZERO-COST snapshot plan for a bundle child from the
// embed. It NEVER reads or writes the plan authority: a bundle child must not
// create a partial ($0, envelope-less) row there (Red: that under-charged a
// DIRECT sub to the child plan). Price is ALWAYS 0 — the parent's invoice carries
// the charge — so a child snapshot can never be invoiced. Returns nil if the slug
// is unknown to the embed.
func childSnapshotPlan(db *datastore.Datastore, childSlug string) *plan.Plan {
	var sc *staticPlan
	for i := range catalog {
		if catalog[i].Slug == childSlug {
			sc = &catalog[i]
			break
		}
	}
	if sc == nil {
		return nil
	}
	// Bound to db (so StartSubscription's .Id() is safe) but NEVER Create()d — the
	// child is an in-memory snapshot, exactly like provisionMembers' *base copy;
	// the authority is never written from the subscription flow.
	p := plan.New(db)
	p.Slug = sc.Slug
	p.Name = sc.Name
	p.Description = sc.Description
	p.Category = sc.Category
	p.Currency = currency.Type(sc.Currency)
	p.Interval = types.Interval(sc.Interval)
	p.IntervalCount = sc.IntervalCount
	p.Price = 0 // ALWAYS zero — a bundle child never charges
	return p
}

// provisionMembers mints one zero-price bundle-child subscription row per
// member of a per-seat subscription — the SAME machinery as plan bundles, so
// the monthly allotment run (grantOrgAllotments) grants each member their own
// per-user included credit off their own row. Idempotent per (parent, member):
// a live child row is never duplicated. The child plan is an in-memory
// zero-price copy of the parent's plan — the customer pays once, on the
// parent's per-seat invoice.
func provisionMembers(db *datastore.Datastore, parent *subscription.Subscription, planSlug string, base *plan.Plan, members []string) {
	seen := map[string]bool{parent.UserId: true}
	for _, m := range members {
		m = strings.ToLower(strings.TrimSpace(m))
		if m == "" || seen[m] {
			continue
		}
		seen[m] = true
		if hasMemberSub(db, planSlug, m) {
			continue
		}
		childPlan := *base
		childPlan.Price = 0 // the member rides the parent's per-seat charge
		childSub := subscription.New(db)
		childSub.UserId = m
		childSub.DefaultPaymentMethod = parent.DefaultPaymentMethod
		childSub.ProviderType = "bundle"
		childSub.Type = parent.Type
		childSub.Quantity = 1
		childSub.Test = parent.Test
		childSub.Metadata = map[string]interface{}{
			"bundleParent":     parent.Id(),
			"bundleParentPlan": planSlug,
		}
		engine.StartSubscription(childSub, &childPlan)
		if err := childSub.Create(); err != nil {
			log.Error("Failed to create member subscription for %q (parent %q): %v", m, parent.Id(), err)
		}
	}
}

// hasMemberSub reports whether member already holds a live bundle-child row
// for the plan — the persisted match key (subscription Metadata does not
// survive the datastore round-trip). One per-user grant anchor per plan per
// org is exactly the allotment semantics.
func hasMemberSub(db *datastore.Datastore, planSlug, member string) bool {
	subs := make([]*subscription.Subscription, 0)
	if _, err := subscription.Query(db).Filter("UserId=", member).GetAll(&subs); err != nil {
		return false
	}
	for _, s := range subs {
		if s.ProviderType != "bundle" || s.Plan.Slug != planSlug {
			continue
		}
		switch s.Status {
		case subscription.Active, subscription.Trialing:
			return true
		}
	}
	return false
}

// billingSubscription returns the subject's live, payment-backed PAID
// subscription — the one a second paid sale would bill twice — or nil.
//
// ONE SUBSCRIPTION SPEAKS FOR A SUBJECT. That is not a rule invented here; it is
// what the platform already assumes. subscriptionPlanSlug reduces every live
// subscription a subject holds to a SINGLE governing plan by picking the newest
// PeriodStart, with no notion of a product line — so a second concurrent
// subscription does not merely charge twice, it SHADOWS the first: hold "max"
// ($100/mo included) and start "dns-pro" and the newer row answers "what plan is
// this?" with a tier whose IncludedMonthlyCents is 0. Selling a second one cannot
// be made correct without first giving that resolver a notion of which
// subscription governs what, so this refuses the sale instead of corrupting the
// entitlement.
//
// Two exclusions, each for its own reason, and neither is the other's:
//
//	FREE tiers do not count. Nothing bills, so nothing double-bills, and a free
//	row must never block the customer who is finally paying — free → paid is the
//	main funnel.
//	NOT-payment-backed paid rows do not count either. A zero-payment internal row
//	collects nothing, so it cannot double-charge, and counting it would trap the
//	holder of a forged Active row outside any endpoint that could fix it.
//
// It answers a different question from subscriptionPlanSlug ("what may this
// subject's allotment anchor on") and shares its filters by coincidence of
// meaning, not by being the same predicate; keeping them apart is what lets FREE
// anchor an allotment while not blocking a sale.
func billingSubscription(db *datastore.Datastore, subject string, test bool) *subscription.Subscription {
	subs, err := userSubscriptions(db, subject, test)
	if err != nil {
		// Fail OPEN on a read failure: refusing a legitimate first purchase because
		// the subscription store hiccuped costs a customer, while the worst case of
		// proceeding is the duplicate this exists to prevent — which the stable
		// Square idempotency key and the guard still bound.
		return nil
	}
	for _, s := range subs {
		if s.Plan.Interval == types.OneTime && !OneTimeInvoicePaid(db, s) {
			continue
		}
		if holdsPlan(s) {
			return s
		}
	}
	return nil
}

// trialMost is the longest trial commerce ever opened: 30 days.
const trialMost = 31 * 24 * time.Hour

// storeTrial is the provider a store trial's row carried; its plan was a copy in
// the store's own namespace.
const storeTrial = "trial"

// hanzoPlan reports whether id names a Hanzo plan: a row of the plan authority (by
// id or slug) or a slug the catalog resolves. A merchant's own plan, a row in its
// namespace, is named by that row's id, which is neither.
func hanzoPlan(ctx context.Context, id string) bool {
	if id == "" {
		return false
	}
	return lookupPlan(id) != nil || plan.New(plan.AuthorityDB(ctx)).GetById(id) == nil
}

// Owns reports whether s is a Hanzo subscription row — one commerce's billing
// writes for a Hanzo plan — and not a merchant's subscription for its customer,
// which shares the org's namespace. A row on a Hanzo plan (hanzoPlan) is; so is a
// staff gift or a store trial, whose plan is a copy in the org's namespace named
// for a Hanzo plan's slug. The merchant subscription API writes neither provider
// and never edits a row Owns answers for.
func Owns(ctx context.Context, s *subscription.Subscription) bool {
	switch s.ProviderType {
	case giftProvider, storeTrial:
		return hanzoPlan(ctx, s.Plan.Slug)
	}
	return hanzoPlan(ctx, s.PlanId)
}

// Reserved reports whether provider is one only commerce's billing writes.
func Reserved(provider string) bool {
	return provider == giftProvider || provider == storeTrial
}

// Unlocks reports whether s opens the commerce admin and a store at at. It does
// when s is on a Hanzo plan — a row of the plan authority, never a merchant's own
// plan in its namespace, which its customers' subscriptions name — that charges
// (paidRow), not a bundle row, and:
//
//   - active on a period that covers at, paid for (payment-backed) or given by
//     staff (a grant), whether the plan is on sale or retired; or
//   - a trial opened before commerce stopped selling trials (a store trial's plan
//     was a copy in the store's namespace), no longer than any trial commerce
//     sold, until its end. Nothing opens a trial now.
func Unlocks(ctx context.Context, s *subscription.Subscription, at time.Time) bool {
	if s.ProviderType == "bundle" || !paidRow(s) || !Owns(ctx, s) {
		return false
	}
	switch s.Status {
	case subscription.Trialing:
		return s.TrialEnd.After(at) && !s.TrialStart.IsZero() && s.TrialEnd.Sub(s.TrialStart) <= trialMost
	case subscription.Active:
		return s.PeriodEnd.After(at) && !engine.Over(s, at) && subscriptionHasPaidBacking(datastore.New(ctx), s)
	}
	return false
}

// paidCurrentInvoice reports whether s has a Paid, undisputed, not-fully-refunded
// BillingInvoice covering its held billing period.
func paidCurrentInvoice(db *datastore.Datastore, s *subscription.Subscription) bool {
	if db == nil || s == nil || s.Id() == "" {
		return false
	}
	invs := make([]*billinginvoice.BillingInvoice, 0)
	if _, err := billinginvoice.Query(db).Filter("SubscriptionId=", s.Id()).GetAll(&invs); err != nil {
		return false
	}
	for _, inv := range invs {
		if inv == nil || inv.Status != billinginvoice.Paid || !paysPeriod(inv, s) || inv.Disputed() {
			continue
		}
		if inv.AmountPaid <= 0 && (inv.AmountDue > 0 || inv.CreditApplied <= 0) {
			continue
		}
		if inv.AmountPaid > 0 {
			gone := inv.Refunded()
			if _, ok := orderOf(inv); ok {
				po, found, err := paymentorg.Get(inv.PaymentRef)
				if err != nil || !found {
					continue
				}
				gone = refunded(inv, po)
			}
			if gone >= inv.AmountPaid {
				continue
			}
		}
		return true
	}
	return false
}

// subscriptionHasPaidBacking reports whether an active subscription has real paid
// settlement for its current period, rather than trusting ProviderType or a bare
// invoice id string alone. Preserves free ($0) plans, staff manual_gift grants,
// SuperAdmin external records (collection=="external"), and active approved NetTerms
// order-invoice subscriptions (source=="subscribe/invoice") while open/paid.
func subscriptionHasPaidBacking(db *datastore.Datastore, s *subscription.Subscription) bool {
	if db == nil || s == nil {
		return false
	}
	if !paidRow(s) && !paidTier(subscriptionSlug(s)) {
		return subscriptionPaymentBacked(s)
	}
	if strings.EqualFold(strings.TrimSpace(s.ProviderType), giftProvider) {
		return true
	}
	if s.Type == subscription.External {
		if col, _ := s.Metadata["collection"].(string); col == collectionExternal {
			return periodPaid(db, s).settled != ""
		}
		if src, _ := s.Metadata["source"].(string); src == "subscribe/invoice" && strings.TrimSpace(s.CurrentInvoiceId) != "" {
			inv := billinginvoice.New(db)
			if err := inv.GetById(s.CurrentInvoiceId); err != nil {
				return false
			}
			if inv.Status == billinginvoice.Void || inv.Status == billinginvoice.Uncollectible || inv.Disputed() {
				return false
			}
			if inv.Status == billinginvoice.Open {
				return true
			}
			return paidCurrentInvoice(db, s)
		}
		return false
	}
	if s.Plan.Interval == types.OneTime {
		return OneTimeInvoicePaid(db, s)
	}
	return paidCurrentInvoice(db, s)
}

// holdsPlan reports whether s is a subject's one paid plan, the row a second
// paid sale is refused over (billingSubscription): active or trialing, not a
// bundle child, a paid tier, and payment-backed. Every subscription view states
// it (Subscription.Held), so a reader asks commerce rather than restating it.
func holdsPlan(s *subscription.Subscription) bool {
	switch s.Status {
	case subscription.Active, subscription.Trialing:
	default:
		return false
	}
	// Canceled at the end of a period that is over, it holds nothing, swept or not.
	if engine.Over(s, time.Now()) {
		return false
	}
	// A bundle child is an entitlement row the parent minted, not a purchase.
	if strings.EqualFold(strings.TrimSpace(s.ProviderType), "bundle") {
		return false
	}
	return paidRow(s) && subscriptionPaymentBacked(s)
}

// ListSubscriptions is the org's subscriptions, filtered — the QUERY, with no
// HTTP in it.
//
// It takes values rather than a request so a caller that is not a request can
// ask: the same list is read over the internal plane by a peer process that
// holds no ledger of its own, and re-deriving this query there would be a second
// implementation of one question. Two copies of a subscription filter is how a
// billing page and a plan gate come to disagree about who is subscribed.
//
// Empty userID or status means "do not filter on it", which is what an absent
// query parameter has always meant here.
//
// It returns the ROWS, not a rendered view: the HTTP handler builds its own
// envelope from these, and a peer builds its own. Returning the envelope would
// put a renderer next to the datastore and make every future caller inherit it.
//
// The org's namespace is the whole scope. Subscriptions are stored without a
// parent key (see subscriptionPlanSlug), so a synckey ancestor filter matched no
// row at all and every account's list read empty, its MRR zero.
func ListSubscriptions(ctx context.Context, org *organization.Organization, userID, status string) ([]*subscription.Subscription, error) {
	if org == nil {
		return nil, errors.New("subscriptions: no organization")
	}
	db := datastore.New(org.Namespaced(ctx))
	q := subscription.Query(db)
	if userID != "" {
		q = q.Filter("UserId=", userID)
	}
	if status != "" {
		q = q.Filter("Status=", status)
	}
	subs := make([]*subscription.Subscription, 0)
	if _, err := q.GetAll(&subs); err != nil {
		return nil, err
	}
	return subs, nil
}

// Subscriptions is the org's subscriptions as the customer's own billing page
// reads them — the rows of ListSubscriptions, each projected through the one
// view.
//
// It exists beside ListSubscriptions because a caller without a datastore cannot
// apply that projection itself: viewSubscription is where a row becomes an
// answer, and a peer re-deriving it would be a second description of one
// subscription. Two cores, one query, one projection.
//
// Empty userID or status means "do not filter on it", the same as an absent
// query parameter.
func Subscriptions(ctx context.Context, org *organization.Organization, userID, status string) ([]Subscription, error) {
	rows, err := ListSubscriptions(ctx, org, userID, status)
	if err != nil {
		return nil, err
	}
	db := datastore.New(org.Namespaced(ctx))
	out := make([]Subscription, 0, len(rows))
	for _, s := range rows {
		if s == nil {
			continue
		}
		v := viewSubscription(s)
		pay := periodPaid(db, s)
		v.Settled, v.Seats, v.ChargedCents = pay.settled, pay.seats, pay.charged
		for i := range v.Lines {
			v.Lines[i].Seats = pay.by[v.Lines[i].Plan]
		}
		out = append(out, *v)
	}
	return out, nil
}

// periodPayment is how a subscription's period in hand was paid, and for what.
type periodPayment struct {
	settled string         // Subscription.Settled
	seats   int            // Subscription.Seats
	charged int64          // Subscription.ChargedCents
	by      map[string]int // the seats each seat type's plan line charged, by plan
}

// periodPaid is how the subscription's period in hand was paid: from that period's
// paid invoice — its settlement method, the seats its plan line charged, and its plan
// fee after discount less what was refunded — or, for a plan recorded as collected
// outside commerce with no invoice, "external:<processor>" with the seats and the
// price recorded with the period. A period unpaid, unknown, refunded in full or
// disputed answers the zero value. An order paid by wire holds its starting
// balance on its invoice, so what refunds took of that balance counts toward
// refunded in full (refunded).
func periodPaid(db *datastore.Datastore, s *subscription.Subscription) periodPayment {
	invs := make([]*billinginvoice.BillingInvoice, 0)
	if _, err := billinginvoice.Query(db).Filter("SubscriptionId=", s.Id()).GetAll(&invs); err == nil {
		for _, inv := range invs {
			if inv.Status != billinginvoice.Paid || !paysPeriod(inv, s) {
				continue
			}
			gone := inv.Refunded()
			if _, ok := orderOf(inv); ok {
				po, found, err := paymentorg.Get(inv.PaymentRef)
				if err != nil || !found {
					return periodPayment{}
				}
				gone = refunded(inv, po)
			}
			if inv.Disputed() || (inv.AmountPaid > 0 && gone >= inv.AmountPaid) {
				return periodPayment{}
			}
			fee, seats, by := int64(0), int64(0), map[string]int{}
			for _, li := range inv.LineItems {
				if li.Type != billinginvoice.LineSubscription {
					continue
				}
				// A plan line states its seats; one that does not is read from its
				// amount at its unit price, and is one seat when it states neither.
				n := li.Quantity
				if n < 1 && li.UnitPrice > 0 {
					n = li.Amount / li.UnitPrice
				}
				fee, seats = fee+li.Amount, seats+max(n, 1)
				by[li.PlanId] += int(max(n, 1))
			}
			charged := min(fee-inv.Discount, inv.AmountPaid) - inv.Refunded()
			return periodPayment{
				settled: strings.ToLower(strings.TrimSpace(inv.PaymentMethod)),
				seats:   int(seats),
				charged: max(charged, 0),
				by:      by,
			}
		}
	}
	if c, _ := s.Metadata["collection"].(string); c != collectionExternal {
		return periodPayment{}
	}
	periods, _ := s.Metadata["periods"].([]interface{})
	for _, p := range periods {
		m, _ := p.(map[string]interface{})
		if start, _ := m["start"].(string); start != s.PeriodStart.UTC().Format(time.RFC3339) {
			continue
		}
		// A period recorded without its seats and price reads what the record
		// checked: the row's seats at the plan's price.
		seats, ok := numberField(m, "quantity")
		if !ok {
			seats = recordedSeats(s)
		}
		charged, ok := numberField(m, "priceCents")
		if !ok {
			charged = int64(s.Plan.Price) * seats
		}
		// A team's other seat types, each with the seats the period paid for.
		by := map[string]int{}
		lines, _ := m["lines"].(map[string]interface{})
		for plan := range lines {
			if n, ok := numberField(lines, plan); ok && n > 0 {
				by[plan] = int(n)
			}
		}
		return periodPayment{
			settled: "external:" + strings.ToLower(strings.TrimSpace(s.ProviderType)),
			seats:   int(seats),
			charged: charged,
			by:      by,
		}
	}
	return periodPayment{}
}

// paysPeriod reports whether inv paid the period s holds: the invoice is for that
// period, or the period began when a late payment of it settled.
func paysPeriod(inv *billinginvoice.BillingInvoice, s *subscription.Subscription) bool {
	if s.Plan.Interval == types.OneTime {
		return inv.SubscriptionId == s.Id() && inv.PeriodStart.IsZero() && inv.PeriodEnd.IsZero()
	}
	return inv.PeriodStart.Unix() == s.PeriodStart.Unix() ||
		(!inv.PaidAt.IsZero() && inv.PaidAt.Unix() == s.PeriodStart.Unix())
}

// recordedSeats is the seat count an external record charges a row for: its
// quantity on a per-seat plan, one on a flat plan.
func recordedSeats(s *subscription.Subscription) int64 {
	if s.Plan.PerSeat && s.Quantity > 1 {
		return int64(s.Quantity)
	}
	return 1
}

// ListBillingSubscriptions lists subscriptions for a user.
//
//	GET /v1/billing/subscriptions?userId=...
func ListBillingSubscriptions(c *zip.Ctx) error {
	// #146 class: never panic on a missing org (co-resident embed path — see ListInvoices).
	// No org ⇒ honest empty.
	org, ok := middleware.GetOrganizationOK(c)
	if !ok || org == nil {
		return c.JSON(200, map[string]any{"subscriptions": []map[string]any{}, "count": 0})
	}
	// A caller that holds only its own wallet lists only that wallet's rows, whatever
	// userId it names.
	userID := strings.TrimSpace(c.Query("userId"))
	if holder := callerHolder(c); holder != AnyHolder {
		userID = holder
		if userID == "" {
			return c.JSON(200, map[string]any{"subscriptions": []map[string]any{}, "count": 0})
		}
	}
	subs, err := ListSubscriptions(c.Context(), org, userID, strings.TrimSpace(c.Query("status")))
	if err != nil {
		log.Error("Failed to list subscriptions: %v", err, c)
		return http.Fail(c, 500, "failed to list subscriptions", err)
	}

	items := make([]map[string]any, 0, len(subs))
	for _, s := range subs {
		items = append(items, subscriptionResponse(s))
	}

	return c.JSON(200, map[string]any{
		"subscriptions": items,
		"count":         len(items),
	})
}

// GetBillingSubscription returns a single subscription.
//
//	GET /v1/billing/subscriptions/:id
func GetBillingSubscription(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))

	id := c.Param("id")
	sub := subscription.New(db)
	if err := sub.GetById(id); err != nil || !Holds(callerHolder(c), sub.UserId) {
		return http.Fail(c, 404, "subscription not found", err)
	}

	resp := subscriptionResponse(sub)
	if room := subscriptionRoom(c.Context(), org, sub.Id()); room != nil {
		resp["token"] = room
	}
	return c.JSON(200, resp)
}

// UpdateBillingSubscription updates a subscription (plan change, quantity).
//
//	PATCH /v1/billing/subscriptions/:id
func UpdateBillingSubscription(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))

	id := c.Param("id")
	sub := subscription.New(db)
	if err := sub.GetById(id); err != nil || !Holds(callerHolder(c), sub.UserId) {
		return http.Fail(c, 404, "subscription not found", err)
	}
	// A member billed from the org's pool holds its subscriptions as that wallet
	// does and changes none of them; a person changes one their own wallet holds.
	if !mayChangeWallet(c) {
		return http.Fail(c, 403, askAnAdmin(c, "change its subscription"), nil)
	}

	var req updateSubscriptionRequest
	if err := c.Bind(&req); err != nil {
		return http.Fail(c, 400, "invalid request body", err)
	}
	for _, m := range req.Members {
		if member(org.Name, m) == "" {
			return http.Fail(c, 400, fmt.Sprintf("member %q is not a person of %s: name them %s/<name>", strings.TrimSpace(m), org.Name, org.Name), nil)
		}
	}
	// A comp's seats are the ones its approval gave, and a record names them.
	if sub.ProviderType == processorComp && (req.Quantity > 0 || len(req.Lines) > 0) {
		return http.Fail(c, 400, compSeats, nil)
	}

	planChanged := req.PlanId != "" && req.PlanId != sub.PlanId

	// Seat gate: the EFFECTIVE plan + quantity after this update must satisfy
	// the catalog's per-seat floor, and member rows never exceed seats paid for.
	// A change of seats waits for the next period, whose invoice charges it, so
	// the seats paid for are the fewer of the period in hand's and the next one's.
	slug := req.PlanId
	if !planChanged {
		if slug = sub.Plan.Slug; slug == "" {
			slug = sub.PlanId
		}
	}
	quantity := sub.Quantity
	if sub.PendingQuantity > 0 {
		quantity = sub.PendingQuantity
	}
	if req.Quantity > 0 {
		quantity = req.Quantity
	}
	if quantity < 1 {
		quantity = 1
	}
	// A team's other seat types: the seats each opens the next period at, after
	// this update, and the fewer of those and the period in hand's, which is what
	// is paid for now.
	// A seat type of the team's group the row does not hold yet is added, and
	// waits for the renewal that charges it as every change of seats does.
	next, paid, err := nextLines(db, sub, slug, req.Lines)
	switch {
	case errors.Is(err, errLinePlan):
		return http.Fail(c, 404, "plan not found", nil)
	case errors.Is(err, errPlanUnread):
		return http.Fail(c, 503, err.Error(), nil)
	case err != nil:
		return http.Fail(c, 400, err.Error(), nil)
	}
	terms, err := seatFor(slug)
	if err != nil {
		return http.Fail(c, 503, err.Error(), nil)
	}
	if why := terms.refusal(slug, quantity, next); why != "" {
		return http.Fail(c, 400, why, nil)
	}
	if terms.each {
		if paidSeats := min(quantity, max(sub.Quantity, 1)) + paid; len(req.Members) > paidSeats {
			return http.Fail(c, 400,
				fmt.Sprintf("members (%d) exceed seats paid for (%d)", len(req.Members), paidSeats), nil)
		}
	}

	left := ""          // the plan a move leaves, when it leaves its reload behind
	var moved [2]string // the plan a move leaves and the one it moves onto, when the reload follows
	if planChanged {
		// Resolve the target plan FIRST so the gate scores its canonical SLUG. A
		// client may pass a plan's DB HASHID (resolveSubscriptionPlan→GetById accepts
		// the ByKey path), which the slug-only IncludedMonthlyCents/paidTier would
		// score as 0/false — bypassing the gate while ChangePlan applies the real
		// high-allotment plan (Red R1). Resolving first collapses both id forms to the
		// slug. This reads/lazily-materializes only the PLAN authority row; it does
		// NOT touch the subscription or mint anything, so nothing anchors before the
		// 403 below. It also reads the admin-edited price + inherits the embed
		// fallback — never a bare per-org-ns miss.
		if !sold(c) {
			return http.Fail(c, 404, "new plan not found", nil)
		}
		newPlan, err := resolveSubscriptionPlan(db, req.PlanId)
		if err != nil {
			return http.Fail(c, 404, "new plan not found", err)
		}
		if !newPlan.Listed() {
			// You may keep a retired tier you are already on; you may not MOVE onto
			// one. Without this, archiving a plan leaves it purchasable by PATCH.
			return http.Fail(c, 404, "new plan not found", nil)
		}
		// A move takes the plan as its row states it, period included, so a move onto
		// a personal plan stated by the year is a yearly purchase of it.
		if err := monthlyOnly(newPlan, ""); err != nil {
			return http.Fail(c, 400, err.Error(), nil)
		}

		// C1-a mint gate, PATCH parity (Red F1): CreateBillingSubscription gates a
		// paid-tier START, but a plan CHANGE had NO gate — and engine.ChangePlan
		// swaps sub.Plan for free (its proration line item is discarded, never
		// charged). So a cheap payment-backed sub could be laundered into a higher
		// tier's spendable allotment (subscribe dns-pro via card → PATCH to "max" →
		// allotment/grant mints ~$100). Gate a move that RAISES the plan's list price
		// (listCents) on MayMintMoney. Score the IMMUTABLE embed by the RESOLVED slug
		// (never the raw id, never the editable DB Price), so neither a hashid nor an
		// admin price edit can move the gate; a lateral/downgrade stays self-serve.
		//
		// A paid plan the catalog does not publish covers nothing the catalog can
		// score, yet the tier reads it from the snapshot this move writes, on a row
		// whose payment was for the plan it leaves. So a move onto one is scored by
		// its own row (paidPlan) and is a staff move, as opening one is.
		curSlug := sub.Plan.Slug
		if curSlug == "" {
			curSlug = sub.PlanId
		}
		uncatalogued := lookupPlan(newPlan.Slug) == nil && paidPlan(newPlan.Slug, newPlan)
		if (listCents(newPlan.Slug) > listCents(curSlug) || uncatalogued) && !middleware.MayMintMoney(c) {
			return http.Fail(c, 403,
				"moving a subscription to a pricier plan requires platform-administrator or internal-service credentials", nil)
		}

		// A price staff agreed with a customer is for one plan (customerprice is
		// keyed by subject, slug and period), so the plan moved onto bills the price
		// agreed for it, or its list price. Read before the move, so a read that
		// fails changes nothing, and under the subject's sale lease, which
		// SetCustomerPrice holds while it sets a price and sweeps that plan's rows:
		// a price set or removed beside the move reaches the row either way.
		lease, err := holdSale(db, sub.UserId)
		if err != nil {
			if IsSaleConflict(err) {
				return http.Fail(c, 409, err.Error(), nil)
			}
			return http.Fail(c, 503, err.Error(), nil)
		}
		defer lease.Release()
		customer, err := agreedPrice(db, sub.UserId, newPlan.Slug, newPlan)
		if err != nil {
			return http.Fail(c, 503, "the price agreed for this account could not be read; the plan was not changed", nil)
		}
		if _, err := engine.ChangePlan(sub, newPlan, req.Prorate); err != nil {
			return http.Fail(c, 400, err.Error(), nil)
		}
		sub.CustomerCents = customer
		// A move onto a plan that switches no reload on stops the reload the plan
		// it leaves switched on, once the move is saved (disarm). A move onto one
		// that does keeps that rule as it stands, now named for the plan moved onto
		// (follow): a move shows no terms, so it switches nothing on.
		if planReload(newPlan.Price, newPlan.Limits) == nil {
			left = curSlug
		} else {
			moved = [2]string{curSlug, newPlan.Slug}
		}
	}

	// The period in hand keeps the seats it was paid for; the next period opens
	// at the seats asked for, and the renewal that opens it charges them.
	pendQuantity(sub, req.Quantity)
	pendLines(sub, next)

	if err := sub.Update(); err != nil {
		log.Error("Failed to update subscription: %v", err, c)
		return http.Fail(c, 500, "failed to update subscription", err)
	}

	// Seat → credits on seat changes: same per-member machinery as create.
	if terms.each && len(req.Members) > 0 {
		provisionMembers(db, sub, slug, &sub.Plan, req.Members)
	}

	if planChanged {
		emitSubscriptionPlanChanged(c, org.Name, sub)
	}
	disarm(c.Context(), org, sub.UserId, left)
	follow(c.Context(), org, sub.UserId, moved[0], moved[1])

	return c.JSON(200, subscriptionResponse(sub))
}
