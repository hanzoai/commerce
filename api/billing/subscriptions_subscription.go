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
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/plan"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/util/json/http"
)

// Subscription is one subscription as this surface reports it — the same facts
// subscriptionResponse renders for the browser, carried with a schema so a
// caller holding types instead of a response writer gets the same answer. One
// row, two projections; never two sets of facts.
type Subscription struct {
	ID       string `json:"id"`
	UserID   string `json:"userId"`
	PlanID   string `json:"planId"`
	Status   string `json:"status"`
	Quantity int    `json:"quantity"`

	CurrentPeriodStart time.Time `json:"currentPeriodStart"`
	CurrentPeriodEnd   time.Time `json:"currentPeriodEnd"`
	CancelAtPeriodEnd  bool      `json:"cancelAtPeriodEnd"`

	// MRRCents is what this subscription contributes to monthly recurring
	// revenue, computed here so no reader re-derives it from price and interval.
	MRRCents             int64  `json:"mrrCents"`
	ProviderType         string `json:"providerType"`
	DefaultPaymentMethod string `json:"defaultPaymentMethod"`
	// Settled is how the period in hand was paid: "card" (a processor charged a card
	// for all of it), "external:<processor>" (a payment recorded as collected outside
	// commerce), "balance", "credit" or "mixed" (prepaid money, alone or beside a
	// card). Empty when the period is unpaid or nothing says how.
	Settled string `json:"settled,omitempty"`
	// Seats is the seat count the period in hand was paid for: the quantity its
	// payment charged, never the row's Quantity. 0 when the period is unpaid.
	Seats int `json:"seats,omitempty"`
	// ChargedCents is what the period in hand was paid for its plan, after any
	// discount, less what was refunded against that payment. 0 when the period is
	// unpaid.
	ChargedCents int64 `json:"chargedCents,omitempty"`
	// PendingQuantity is the seat count the next period opens at, when a change of
	// seats waits for the renewal that charges it.
	PendingQuantity int `json:"pendingQuantity,omitempty"`
	// Held reports that this row is the subject's one paid plan: while it stands,
	// a second paid sale is refused (409).
	Held bool `json:"held"`
	// CustomerCents is the price staff agreed this subscriber pays for one seat
	// each period, below the plan's list price (SetCustomerPrice); absent when
	// none was.
	CustomerCents int64 `json:"customerCents,omitempty"`
	// NextCouponCode and NextCouponPercent are the percent off the next renewal
	// invoice staff put on the row (SetNextCoupon); absent when none waits.
	NextCouponCode    string `json:"nextCouponCode,omitempty"`
	NextCouponPercent int    `json:"nextCouponPercent,omitempty"`
	// CouponCode, CouponPercent and CouponMonths are the plan coupon the row was
	// bought with: CouponPercent off each of its first CouponMonths billing
	// cycles, counted from CouponFrom, the first paid period. Absent when it was
	// bought without one.
	CouponCode    string     `json:"couponCode,omitempty"`
	CouponPercent int        `json:"couponPercent,omitempty"`
	CouponMonths  int        `json:"couponMonths,omitempty"`
	CouponFrom    *time.Time `json:"couponFrom,omitempty"`

	Plan SubscriptionPlan `json:"plan"`

	// Lines are a team's other seat types beside Plan: each one's plan, price per
	// seat for the period, seats held and pending, and the seats of it the period
	// in hand was paid for. Seats above counts every seat type, these included.
	Lines []SubscriptionLine `json:"lines,omitempty"`
	// Assigned is which member holds which seat type (AssignSeats).
	Assigned []subscription.Seat `json:"assigned,omitempty"`

	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`

	// The four dates a subscription may not have. Each is a POINTER because the
	// key is absent on a CONDITION — a trial was opened, a cancel happened, the
	// row ended — and NOT because the value is zero: omitempty omits no
	// time.Time, so a plain field would report every subscription as trialing
	// since year one. Trial start and end appear together or not at all, which
	// is what "it had a trial" means.
	TrialStart *time.Time `json:"trialStart,omitempty"`
	TrialEnd   *time.Time `json:"trialEnd,omitempty"`
	CanceledAt *time.Time `json:"canceledAt,omitempty"`
	EndedAt    *time.Time `json:"endedAt,omitempty"`
}

// SubscriptionPlan is the plan AS THIS SUBSCRIPTION SNAPSHOTTED IT: the priced
// thing the customer bought, which is not necessarily what the catalog sells
// today. It is a different type from PlanView (the catalog's sales shape)
// because renewals invoice off this snapshot — the two are meant to be free to
// disagree, and one shared type would quietly make every price edit retroactive.
type SubscriptionPlan struct {
	ID string `json:"id"`
	// Slug is the catalog plan the row was opened on, e.g. "max-20x": what a
	// reader matches against GET /v1/billing/plans. Empty on a row whose snapshot
	// predates it.
	Slug     string `json:"slug,omitempty"`
	Name     string `json:"name"`
	Price    int64  `json:"price"`
	Currency string `json:"currency"`
	Interval string `json:"interval"`
}

// SubscriptionLine is one of a team's other seat types as the subscription holds
// it (subscription.Line), with the seats of it the period in hand was paid for.
type SubscriptionLine struct {
	// Plan is the seat type's catalog plan, e.g. "team-premium".
	Plan string `json:"plan"`
	Name string `json:"name"`
	// Price is one seat of it for the row's period, in cents.
	Price int64 `json:"price"`
	// Quantity is the seats of it the row holds; PendingQuantity the seats the next
	// period opens at, when a change waits for the renewal that charges it.
	Quantity        int `json:"quantity"`
	PendingQuantity int `json:"pendingQuantity,omitempty"`
	// Seats is the seats of it the period in hand was paid for; 0 when unpaid.
	Seats int `json:"seats,omitempty"`
}

// viewSubscription projects the row onto the typed answer. ONE projection, so
// two cores cannot describe the same subscription two ways.
func viewSubscription(sub *subscription.Subscription) *Subscription {
	v := &Subscription{
		ID:                   sub.Id(),
		UserID:               sub.UserId,
		PlanID:               sub.PlanId,
		Status:               string(sub.Status),
		Quantity:             sub.Quantity,
		PendingQuantity:      sub.PendingQuantity,
		CurrentPeriodStart:   sub.PeriodStart,
		CurrentPeriodEnd:     sub.PeriodEnd,
		CancelAtPeriodEnd:    sub.EndCancel,
		MRRCents:             SubscriptionMRRCents(sub),
		ProviderType:         sub.ProviderType,
		DefaultPaymentMethod: sub.DefaultPaymentMethod,
		Held:                 holdsPlan(sub),
		CustomerCents:        sub.CustomerCents,
		NextCouponCode:       sub.NextCouponCode,
		NextCouponPercent:    sub.NextCouponPercent,
		Plan: SubscriptionPlan{
			ID:       sub.Plan.Id(),
			Slug:     sub.Plan.Slug,
			Name:     sub.Plan.Name,
			Price:    int64(sub.Plan.Price),
			Currency: string(sub.Plan.Currency),
			Interval: string(sub.Plan.Interval),
		},
		CreatedAt: sub.CreatedAt,
		UpdatedAt: sub.UpdatedAt,
		Assigned:  sub.Assigned,
	}
	for _, l := range sub.Lines {
		v.Lines = append(v.Lines, SubscriptionLine{Plan: l.Plan, Name: l.Name, Price: int64(l.Price),
			Quantity: l.Quantity, PendingQuantity: l.PendingQuantity})
	}
	if sub.CouponCode != "" {
		from := sub.CouponFrom
		v.CouponCode, v.CouponPercent, v.CouponMonths, v.CouponFrom = sub.CouponCode, sub.CouponPercent, sub.CouponMonths, &from
	}
	if !sub.TrialStart.IsZero() {
		start, end := sub.TrialStart, sub.TrialEnd
		v.TrialStart, v.TrialEnd = &start, &end
	}
	if !sub.CanceledAt.IsZero() {
		at := sub.CanceledAt
		v.CanceledAt = &at
	}
	if !sub.Ended.IsZero() {
		at := sub.Ended
		v.EndedAt = &at
	}
	return v
}

// AnyHolder is the holder a caller with the org's own authority acts as — an
// administrator of the org, an operator's service token — and it reaches every
// subscription in the org. Every other caller names the wallet it pays from as its
// holder, and reaches only the subscriptions that wallet holds.
const AnyHolder = "*"

// Holds reports whether holder may act on a subscription owned by owner (its
// UserId): AnyHolder holds every one, a wallet holds its own, and an empty holder
// holds none.
func Holds(holder, owner string) bool {
	holder = strings.TrimSpace(holder)
	if holder == AnyHolder {
		return true
	}
	return holder != "" && strings.EqualFold(holder, strings.TrimSpace(owner))
}

// heldSubscription reads one subscription the holder may act on. A row another
// wallet holds is not found rather than refused, so an id cannot be probed for
// existence inside a shared org.
func heldSubscription(ctx context.Context, org *organization.Organization, holder, id string) (*subscription.Subscription, error) {
	sub, err := loadSubscription(ctx, org, id)
	if err != nil {
		return nil, err
	}
	if !Holds(holder, sub.UserId) {
		return nil, fmt.Errorf("%w: held by another wallet", errSubscriptionNotFound)
	}
	return sub, nil
}

// callerHolder is the holder an HTTP caller acts as: AnyHolder for a privileged
// billing caller ([isPrivilegedBillingCaller]), and the wallet it pays from
// otherwise.
func callerHolder(c *zip.Ctx) string {
	if isPrivilegedBillingCaller(c) {
		return AnyHolder
	}
	return userBillingKey(c)
}

// loadSubscription reads one subscription inside the org's own namespace, and
// answers errSubscriptionNotFound when there is none. The namespace does the
// scoping by construction: an id from another org is not found rather than found
// and then filtered, so there is no window in which the wrong row is in hand.
func loadSubscription(ctx context.Context, org *organization.Organization, id string) (*subscription.Subscription, error) {
	if org == nil {
		return nil, errors.New("subscriptions: no organization")
	}
	sub := subscription.New(datastore.New(org.Namespaced(ctx)))
	if err := sub.GetById(id); err != nil {
		return nil, fmt.Errorf("%w: %v", errSubscriptionNotFound, err)
	}
	return sub, nil
}

// CancelSubscription ends a subscription — at the end of the period already paid
// for, or immediately — and answers with the row as it now stands.
//
// It takes values rather than a request because the customer who cancels is not
// always at a browser: the same act arrives over the internal plane from a peer
// that holds no ledger of its own, and a second implementation of "cancel" is
// how a billing page and a renewal come to disagree about who is still paying.
//
// The lifecycle belongs to the engine, so a move it will not make comes back as
// the caller's own refusal (IsSubscriptionRefused) rather than being re-checked
// here: one state machine, in one place.
//
// holder is whose subscriptions the caller may change ([AnyHolder] or the wallet it
// pays from). A subscription it does not hold is not found (IsSubscriptionNotFound).
func CancelSubscription(ctx context.Context, org *organization.Organization, holder, id string, atPeriodEnd bool) (*Subscription, error) {
	sub, err := cancelSubscription(ctx, org, holder, id, atPeriodEnd)
	if err != nil {
		return nil, err
	}
	return viewSubscription(sub), nil
}

// cancelSubscription is the worker: it returns the ROW, so the HTTP endpoint renders
// its long-standing subscriptionResponse body and fires its analytics event off
// the model, while the typed caller reads Subscription. Two projections of one
// result, never two implementations.
//
// The emit stays at the endpoint on purpose — it reads the collector off the
// request, and nothing that needs a request belongs in here.
func cancelSubscription(ctx context.Context, org *organization.Organization, holder, id string, atPeriodEnd bool) (*subscription.Subscription, error) {
	sub, err := heldSubscription(ctx, org, holder, id)
	if err != nil {
		return nil, err
	}
	if err := engine.CancelSubscription(sub, atPeriodEnd); err != nil {
		return nil, subValidationError{err.Error()}
	}
	if err := sub.Update(); err != nil {
		return nil, err
	}
	// Ended now, the row is served no further period, so an invoice it still owes
	// for one is void rather than left to be paid onto a canceled plan.
	if !atPeriodEnd {
		if err := engine.VoidOpen(datastore.New(org.Namespaced(ctx)), sub); err != nil {
			return nil, err
		}
	}
	// Cancelled now or at its period's end, the plan's reload stops with the
	// cancel: a reload is a charge the payer agreed to while keeping the plan.
	disarm(ctx, org, sub.UserId, subscriptionSlug(sub))
	return sub, nil
}

// ReactivateSubscription puts a canceled subscription back on its plan and
// answers with the row as it now stands. Values rather than a request for the
// reason CancelSubscription gives, and with more force: reactivation is the act
// least likely to come from a browser, since what asks for it is usually a
// recovered payment method or a support tool. holder is as [CancelSubscription]
// takes it.
func ReactivateSubscription(ctx context.Context, org *organization.Organization, holder, id string) (*Subscription, error) {
	sub, err := reactivateSubscription(ctx, org, holder, id)
	if err != nil {
		return nil, err
	}
	return viewSubscription(sub), nil
}

// reactivateSubscription is the worker. See cancelSubscription.
func reactivateSubscription(ctx context.Context, org *organization.Organization, holder, id string) (*subscription.Subscription, error) {
	sub, err := heldSubscription(ctx, org, holder, id)
	if err != nil {
		return nil, err
	}
	if sub.ProviderType == giftProvider {
		// A gift is days given, canceled at the end of them so it lapses with no
		// card. Reactivated, it would renew onto whatever the subject can be
		// charged or, with no renewal, serve forever.
		return nil, subValidationError{"a gift ends when its days do and cannot be reactivated"}
	}
	if err := engine.ReactivateSubscription(sub); err != nil {
		return nil, subValidationError{err.Error()}
	}
	if err := sub.Update(); err != nil {
		return nil, err
	}
	return sub, nil
}

// CancelBillingSubscription cancels a subscription.
//
//	POST /v1/billing/subscriptions/:id/cancel
func CancelBillingSubscription(c *zip.Ctx) error {
	// The OK form: IAMTokenRequired falls through WITHOUT setting the
	// "organization" local when the gateway named no principal, and the MustGet
	// form panics there — a 500 with no body, after the money has moved. Refuse
	// before touching anything. See SubscribeWithCard, where this cost a $99
	// charge with no subscription behind it.
	org, ok := middleware.GetOrganizationOK(c)
	if !ok || org == nil {
		return http.Fail(c, 401, "sign in to change your subscription", nil)
	}
	var req cancelSubscriptionRequest
	if err := c.Bind(&req); err != nil {
		// Default to cancel at period end
		req.AtPeriodEnd = true
	}

	sub, err := cancelSubscription(c.Context(), org, callerHolder(c), c.Param("id"), req.AtPeriodEnd)
	if err != nil {
		switch {
		case IsSubscriptionNotFound(err):
			return http.Fail(c, 404, "subscription not found", err)
		case IsSubscriptionRefused(err):
			return http.Fail(c, 400, err.Error(), nil)
		}
		log.Error("Failed to cancel subscription: %v", err, c)
		return http.Fail(c, 500, "failed to cancel subscription", err)
	}

	emitSubscriptionCanceled(c, org.Name, sub)

	return c.JSON(200, subscriptionResponse(sub))
}

// ReactivateBillingSubscription reactivates a canceled subscription.
//
//	POST /v1/billing/subscriptions/:id/reactivate
func ReactivateBillingSubscription(c *zip.Ctx) error {
	// The OK form: IAMTokenRequired falls through WITHOUT setting the
	// "organization" local when the gateway named no principal, and the MustGet
	// form panics there — a 500 with no body, after the money has moved. Refuse
	// before touching anything. See SubscribeWithCard, where this cost a $99
	// charge with no subscription behind it.
	org, ok := middleware.GetOrganizationOK(c)
	if !ok || org == nil {
		return http.Fail(c, 401, "sign in to change your subscription", nil)
	}
	sub, err := reactivateSubscription(c.Context(), org, callerHolder(c), c.Param("id"))
	if err != nil {
		switch {
		case IsSubscriptionNotFound(err):
			return http.Fail(c, 404, "subscription not found", err)
		case IsSubscriptionRefused(err):
			return http.Fail(c, 400, err.Error(), nil)
		}
		log.Error("Failed to reactivate subscription: %v", err, c)
		return http.Fail(c, 500, "failed to reactivate subscription", err)
	}

	return c.JSON(200, subscriptionResponse(sub))
}

// RenewBillingSubscription manually triggers a billing cycle renewal.
// Normally this would be automated by Temporal, but this endpoint allows
// manual triggering for testing and for deployments without Temporal.
//
//	POST /v1/billing/subscriptions/:id/renew
func RenewBillingSubscription(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))

	id := c.Param("id")
	sub := subscription.New(db)
	if err := sub.GetById(id); err != nil || !Holds(callerHolder(c), sub.UserId) {
		return http.Fail(c, 404, "subscription not found", err)
	}

	inv, result, err := engine.RenewSubscription(c.Context(), db, sub, prepaidFor(c.Context(), org), chargeProviderForOrg(org))
	if err != nil {
		log.Error("Failed to renew subscription: %v", err, c)
		return http.Fail(c, 500, "failed to renew subscription", err)
	}

	if err := sub.Update(); err != nil {
		log.Error("Failed to update subscription after renewal: %v", err, c)
		return http.Fail(c, 500, "failed to update subscription", err)
	}

	resp := map[string]any{
		"subscription": subscriptionResponse(sub),
		"collection":   result,
	}
	// inv is nil when the period was not due (or a concurrent renewal is already in
	// flight): no invoice was generated and nothing was charged.
	if inv != nil {
		emitSubscriptionRenewed(c, org.Name, sub)
		resp["invoice"] = invoiceResponse(inv)
	}
	return c.JSON(200, resp)
}

func subscriptionResponse(sub *subscription.Subscription) map[string]any {
	resp := map[string]any{
		"id":                 sub.Id(),
		"userId":             sub.UserId,
		"planId":             sub.PlanId,
		"status":             sub.Status,
		"quantity":           sub.Quantity,
		"currentPeriodStart": sub.PeriodStart,
		"currentPeriodEnd":   sub.PeriodEnd,
		"cancelAtPeriodEnd":  sub.EndCancel,
		// What this subscription contributes to MRR, computed here so no reader
		// has to re-derive it from price and interval. The hanzoai/cloud admin
		// used to, with its own copy of the normalization.
		"mrrCents":             SubscriptionMRRCents(sub),
		"providerType":         sub.ProviderType,
		"defaultPaymentMethod": sub.DefaultPaymentMethod,
		"held":                 holdsPlan(sub),
		"plan": map[string]any{
			"id":       sub.Plan.Id(),
			"slug":     sub.Plan.Slug,
			"name":     sub.Plan.Name,
			"price":    sub.Plan.Price,
			"currency": sub.Plan.Currency,
			"interval": sub.Plan.Interval,
		},
		"createdAt": sub.CreatedAt,
		"updatedAt": sub.UpdatedAt,
	}

	if sub.PendingQuantity > 0 {
		resp["pendingQuantity"] = sub.PendingQuantity
	}
	if len(sub.Lines) > 0 {
		resp["lines"] = viewSubscription(sub).Lines
	}
	if len(sub.Assigned) > 0 {
		resp["assigned"] = sub.Assigned
	}
	if !sub.TrialStart.IsZero() {
		resp["trialStart"] = sub.TrialStart
		resp["trialEnd"] = sub.TrialEnd
	}
	if !sub.CanceledAt.IsZero() {
		resp["canceledAt"] = sub.CanceledAt
	}
	if !sub.Ended.IsZero() {
		resp["endedAt"] = sub.Ended
	}

	return resp
}

// seats is the seat count a subscription to p opens with, or why it cannot open:
// at least one; for a per-seat plan at least the catalog's floor (limits.minSeats),
// and never fewer seats than members. It is the ONE seat rule, asked by every path
// that opens a subscription — and by a path that takes money for one, BEFORE it takes
// the money.
//
// A team holds its other seat types as lines, and the floor, the ceiling and the
// members count the whole team: quantity seats of p and every line's.
func seats(p *plan.Plan, quantity int, lines []subscription.Line, members int) (int, error) {
	if quantity < 1 {
		quantity = 1
	}
	s := seatOf(p)
	if why := s.refusal(p.Slug, quantity, lines); why != "" {
		return 0, subValidationError{why}
	}
	if !s.each {
		return quantity, nil
	}
	if team := quantity + lineSeats(lines); members > team {
		return 0, subValidationError{fmt.Sprintf("members (%d) exceed seats (%d)", members, team)}
	}
	return quantity, nil
}
