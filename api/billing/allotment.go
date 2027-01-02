package billing

import (
	"context"
	"errors"
	"strings"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/billing/allotment"
	"hanzo.ai/commerce/billing/engine"
	"hanzo.ai/commerce/billing/tier"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/models/transaction"
	txutil "hanzo.ai/commerce/models/transaction/util"
	"hanzo.ai/commerce/models/types/currency"
	types "hanzo.ai/commerce/types"
	"hanzo.ai/commerce/util/json/http"
)

// userSubscriptions loads every subscription keyed to `user` that speaks to a
// reader in this mode. Subscriptions are registered ancestor-less and keyed by
// UserId (the canonical create path, billing/grant.Grant), so they
// are queried by a bare UserId filter — NOT under the synckey ancestor, which
// matches nothing. Shared by the money-path plan resolver and the tier derivation;
// each applies its own fail-safe policy to the returned error (the mint path
// denies on error; the tier read must not downgrade a paid subscriber on a
// transient error).
//
// test is the reader's mode (org.TestMode). A subscription bought in test mode
// is left out of a live read: a sandbox processor settles test cards, so that
// sale moved no money and opens no live tier or allotment.
func userSubscriptions(db *datastore.Datastore, user string, test bool) ([]*subscription.Subscription, error) {
	all := make([]*subscription.Subscription, 0)
	if _, err := subscription.Query(db).Filter("UserId=", user).GetAll(&all); err != nil {
		return nil, err
	}
	subs := all[:0]
	for _, s := range all {
		if speaks(s, test) {
			subs = append(subs, s)
		}
	}
	return subs, nil
}

// speaks reports whether s confers its plan on a reader in this mode: a live
// subscription speaks to every reader, a test one only to a test reader.
func speaks(s *subscription.Subscription, test bool) bool {
	return !s.Test || test
}

// subscriptionPlanSlug returns the plan slug of the subscription that serves
// `user` (servedSubscription), or "" when none. This is the user's REAL,
// un-spoofable entitlement — the SOLE authority for how much included allotment
// may be minted on their behalf. It never trusts a client-supplied plan.
func subscriptionPlanSlug(db *datastore.Datastore, user string, test bool) (string, error) {
	s, err := servedSubscription(db, user, test)
	if err != nil || s == nil {
		return "", err
	}
	return subscriptionSlug(s), nil
}

// resolveTierAndServed evaluates a subject's subscriptions in ONE pass,
// computing BOTH the highest tier conferred (same semantics as deriveTier) and
// the governing subscription row that serves their plan (same semantics as
// servedSubscription), with at most one paid-backing / invoice query per
// subscription instead of re-querying subscriptions and invoices across
// separate deriveTier, servedSubscription, and rowTier passes.
func resolveTierAndServed(db *datastore.Datastore, user string, test bool) (tier.Name, *subscription.Subscription, tier.Name, error) {
	subs, err := userSubscriptions(db, user, test)
	if err != nil {
		return tier.Free, nil, tier.Free, err
	}

	bestTier := tier.Free
	var served *subscription.Subscription
	servedTier := tier.Free
	now := time.Now()

	for _, s := range subs {
		if engine.Over(s, now) {
			continue // canceled at the end of a period that is over
		}
		// A seat is served and confers a tier exactly when what pays for it does (seatTier).
		if isSeat(s) {
			if s.Status != subscription.Active && s.Status != subscription.Trialing {
				continue
			}
			t, err := seatTier(db, s)
			if err != nil {
				return tier.Free, nil, tier.Free, err
			}
			if tierRank(t) > tierRank(bestTier) {
				bestTier = t
			}
			if t != tier.Free && (served == nil || outranks(t, s, servedTier, served)) {
				served, servedTier = s, t
			}
			continue
		}

		switch s.Status {
		case subscription.Trialing:
			if s.TrialStart.IsZero() || !s.TrialEnd.After(now) || s.TrialEnd.Sub(s.TrialStart) > trialMost {
				continue
			}
			t := tier.Starter
			if tierRank(t) > tierRank(bestTier) {
				bestTier = t
			}
			if s.Plan.Interval == types.OneTime {
				paid, err := OneTimeInvoicePaid(db, s)
				if err != nil {
					return tier.Free, nil, tier.Free, err
				}
				if !paid {
					continue
				}
			}
			if served == nil || outranks(t, s, servedTier, served) {
				served, servedTier = s, t
			}

		case subscription.Active:
			owes := owesPayment(s)
			if s.Plan.Interval == types.OneTime {
				// Standard paid one-time rows share OneTimeInvoicePaid for both
				// tier backing and servability — evaluate once.
				if owes && !strings.EqualFold(strings.TrimSpace(s.ProviderType), giftProvider) && s.Type != subscription.External {
					paid, err := OneTimeInvoicePaid(db, s)
					if err != nil {
						return tier.Free, nil, tier.Free, err
					}
					if !paid {
						continue
					}
					t := activeTier(s)
					if tierRank(t) > tierRank(bestTier) {
						bestTier = t
					}
					if served == nil || outranks(t, s, servedTier, served) {
						served, servedTier = s, t
					}
					continue
				}
				t := activeTier(s)
				if owes {
					paid, err := subscriptionHasPaidBacking(db, s)
					if err != nil {
						return tier.Free, nil, tier.Free, err
					}
					if !paid {
						t = tier.Free
					}
				}
				if tierRank(t) > tierRank(bestTier) {
					bestTier = t
				}
				otPaid, err := OneTimeInvoicePaid(db, s)
				if err != nil {
					return tier.Free, nil, tier.Free, err
				}
				if !otPaid {
					continue
				}
				if owes && t == tier.Free {
					continue
				}
				if served == nil || outranks(t, s, servedTier, served) {
					served, servedTier = s, t
				}
				continue
			}

			if owes {
				paid, err := subscriptionHasPaidBacking(db, s)
				if err != nil {
					return tier.Free, nil, tier.Free, err
				}
				if !paid {
					continue
				}
			}
			t := activeTier(s)
			if tierRank(t) > tierRank(bestTier) {
				bestTier = t
			}
			if served == nil || outranks(t, s, servedTier, served) {
				served, servedTier = s, t
			}
		}
	}

	return bestTier, served, servedTier, nil
}

// servedSubscription is the row a subject's plan is served from: among its
// active/trialing rows that may anchor a plan, the one conferring the highest tier
// (rowTier), the newest of those on a tie. nil when there is none, and an error
// when a row's payment could not be read: the answer is then unknown.
//
// Subscriptions are registered ancestor-less (orm.Register without WithParent)
// and keyed by UserId, so they are queried the SAME way
// userSubscriptions queries them — a bare UserId filter, NOT
// under the synckey ancestor. The prior Ancestor(synckey) filter (inherited by
// the old resolvePlanSlug) matched NOTHING, which would make the grant clamp
// reject even a legitimate self-service grant for the user's actual plan.
//
// The highest tier wins, so a free row held beside a paid one never answers for the
// subject, whichever of their periods began last.
func servedSubscription(db *datastore.Datastore, user string, test bool) (*subscription.Subscription, error) {
	_, served, _, err := resolveTierAndServed(db, user, test)
	return served, err
}

// outranks reports whether s, conferring t, is served over best, conferring top:
// the higher tier, the newer period on a tie.
func outranks(t tier.Name, s *subscription.Subscription, top tier.Name, best *subscription.Subscription) bool {
	r, b := tierRank(t), tierRank(top)
	return r > b || (r == b && s.PeriodStart.After(best.PeriodStart))
}

// subscriptionPaymentBacked reports whether a subscription represents a REAL paid
// relationship — one managed by an external payment provider (Stripe/Square/…),
// or one that has progressed through invoicing (a linked invoice) — as opposed to
// the zero-payment internal subscription CreateBillingSubscription starts Active
// instantly. It is the entitlement anchor for a PAID tier's minted allotment: a
// forged internal Active sub (ProviderType="internal", no collected invoice) is
// NOT payment-backed, so its higher-tier allotment can never be minted (C1-a).
func subscriptionPaymentBacked(s *subscription.Subscription) bool {
	if s.Type == subscription.External {
		return true // opened only by recording a payment the processor already collected
	}
	switch strings.ToLower(strings.TrimSpace(s.ProviderType)) {
	case "stripe", "square", "paypal", "authorizenet", "authorize.net", "braintree":
		return true // a real external payment provider manages billing
	}
	// internal / bundle / unset: backed only once it has actually been invoiced.
	return strings.TrimSpace(s.CurrentInvoiceId) != ""
}

// resolvePlanSlug is the READ-side plan resolver (usage rollup): an explicit
// query param wins as a harmless projection preview, else the user's real
// subscription plan. It NEVER gates money — the mint path (GrantAllotment) uses
// planForGrant, which does not honor an unprivileged caller's plan override.
func resolvePlanSlug(db *datastore.Datastore, user, explicit string, test bool) (string, error) {
	if explicit = strings.TrimSpace(explicit); explicit != "" {
		return explicit, nil
	}
	return subscriptionPlanSlug(db, user, test)
}

// planForGrant resolves the plan whose included allotment `user` may be GRANTED.
// The cents an allotment mints (IncludedMonthlyCents) is a pure function of the
// plan, so the plan itself is the money lever — an org-level admin must NOT be
// able to name a higher tier ("max") and mint its $100/mo for free. Therefore:
//
//   - a client-supplied override is honored ONLY for a privileged MINT caller
//     (the internal service token or a SuperAdmin — the SAME
//     principals PlatformOnly admits and the ONLY ones allowed to mint an
//     arbitrary amount via /deposit), for legitimate comps/backfills; and
//   - for EVERYONE else it is verified against the real subscription and IGNORED
//     on mismatch — the grant clamps to the user's actually-paid entitlement
//     (subscriptionPlanSlug), which yields 0 cents when there is no subscription.
//
// This makes /allotment/grant self-service-safe (an org grants its OWN allotment,
// but only ever its OWN paid plan's amount) without a blanket platform-only gate.
func planForGrant(c *zip.Ctx, db *datastore.Datastore, user, explicit string, test bool) (string, error) {
	explicit = strings.TrimSpace(explicit)
	if explicit != "" && middleware.MayMintMoney(c) {
		return explicit, nil
	}
	sub, err := subscriptionPlanSlug(db, user, test)
	if err != nil {
		return "", err
	}
	if sub != "" && strings.EqualFold(explicit, sub) {
		return explicit, nil
	}
	return sub, nil
}

type grantAllotmentRequest struct {
	User string `json:"user"`
	Plan string `json:"plan"` // optional override; else resolved from subscription
}

// GrantAllotment grants the calling/target user's plan-included monthly usage
// credit for the current UTC month, idempotently.
//
//	POST /v1/billing/allotment/grant   { "user": "hanzo/alice", "plan": "pro" }
//
// The credit lands as an expiring balance deposit, so the gateway prepaid
// balance gate (available > 0) passes while the tenant is within allotment and
// fails closed once both the included credit and any purchased balance are
// exhausted. Admin token required.
func GrantAllotment(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))

	var req grantAllotmentRequest
	if err := c.Bind(&req); err != nil {
		return http.Fail(c, 400, "invalid request body", err)
	}
	req.User = strings.ToLower(strings.TrimSpace(req.User))
	if req.User == "" {
		return http.Fail(c, 400, "user is required", nil)
	}

	// MINT path: clamp the plan to the caller's REAL subscription unless the
	// caller is a privileged mint principal. An org-level admin cannot inflate
	// their allotment by naming a higher tier (was: resolvePlanSlug trusted
	// req.Plan verbatim → org-admin grants "max" $100/mo free — C1 miss).
	plan, err := planForGrant(c, db, req.User, req.Plan, org.TestMode())
	if err != nil {
		return http.Fail(c, 500, "failed to resolve the subscription", err)
	}
	cents := IncludedMonthlyCents(plan)

	res, err := allotment.Grant(db, req.User, plan, cents, time.Now(), org.TestMode())
	if err != nil {
		log.Error("Failed to grant monthly allotment for %s: %v", req.User, err, c)
		return http.Fail(c, 500, "failed to grant monthly allotment", err)
	}

	status := 200
	if res.Granted {
		status = 201
	}
	return c.JSON(status, map[string]any{
		"user":          req.User,
		"plan":          plan,
		"currency":      "usd",
		"granted":       res.Granted,
		"reason":        res.Reason,
		"amountCents":   res.AmountCents,
		"period":        res.Period,
		"transactionId": res.TransactionId,
	})
}

// grantOrgAllotments grants the monthly included allotment to every user with
// an active/trialing subscription in the given org datastore, for the UTC month
// containing `now`. Idempotent per (user, period). Returns a result per user.
// Shared by the standalone allotment-run endpoint and the billing cycle.
func grantOrgAllotments(c *zip.Ctx, db *datastore.Datastore, now time.Time, live bool) (granted, skipped int, results []map[string]any) {
	rootKey := db.NewKey("synckey", "", 1, nil)

	subs := make([]*subscription.Subscription, 0)
	if _, err := subscription.Query(db).Ancestor(rootKey).GetAll(&subs); err != nil {
		log.Error("Failed to list subscriptions for allotment run: %v", err, c)
		return 0, 0, nil
	}

	// Collapse to one plan per user (newest active/trialing wins), so each
	// user is granted exactly once per run regardless of subscription count.
	planByUser := make(map[string]string)
	startByUser := make(map[string]time.Time)
	for _, s := range subs {
		switch s.Status {
		case subscription.Active, subscription.Trialing:
		default:
			continue
		}
		if s.UserId == "" || !speaks(s, !live) {
			continue
		}
		slug := s.Plan.Slug
		if slug == "" {
			slug = s.PlanId
		}
		if prev, ok := startByUser[s.UserId]; !ok || s.PeriodStart.After(prev) {
			planByUser[s.UserId] = slug
			startByUser[s.UserId] = s.PeriodStart
		}
	}

	results = make([]map[string]any, 0, len(planByUser))
	for user, plan := range planByUser {
		cents := IncludedMonthlyCents(plan)
		res, err := allotment.Grant(db, user, plan, cents, now, !live)
		if err != nil {
			log.Error("allotment run: grant failed for %s: %v", user, err, c)
			results = append(results, map[string]any{"user": user, "plan": plan, "granted": false, "error": err.Error()})
			continue
		}
		if res.Granted {
			granted++
		} else {
			skipped++
		}
		results = append(results, map[string]any{
			"user":        user,
			"plan":        plan,
			"granted":     res.Granted,
			"reason":      res.Reason,
			"amountCents": res.AmountCents,
		})
	}
	return granted, skipped, results
}

// RunAllotments grants the monthly included allotment to every user with an
// active/trialing subscription in the request's organization, for the current
// UTC month. Idempotent per (user, period). Intended for the platform
// scheduler to invoke at period start (alongside the billing cycle).
//
//	POST /v1/billing/allotment/run
func RunAllotments(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))

	now := time.Now()
	// live = !TestMode: allotment grants land in the SAME bucket as charges/usage.
	granted, skipped, results := grantOrgAllotments(c, db, now, !org.TestMode())

	return c.JSON(200, map[string]any{
		"period":  allotment.Period(now),
		"granted": granted,
		"skipped": skipped,
		"results": results,
	})
}

// RollupAllotment is the PLAN side of the month: what the subscription includes,
// what has been granted against it, what has been spent out of that grant, and
// what is left of it.
//
// Every figure here is measured against the GRANT, never against the wallet. A
// holder within their allotment has spent nothing of their own, and adding these
// cents to RollupBalance counts one month of usage twice.
type RollupAllotment struct {
	// MonthlyCents is what the catalog says the plan includes each month.
	MonthlyCents int64 `json:"monthlyCents"`
	// GrantedCents is what the allotment run has actually placed on the balance
	// for this period. It matches MonthlyCents once the grant has run; before the
	// first grant it is 0 while the catalog figure already shows the entitlement.
	GrantedCents int64 `json:"grantedCents"`
	// ConsumedCents is the part of the month's spend the grant covered — never
	// more than GrantedCents, so this block stays a statement about the plan.
	ConsumedCents int64 `json:"consumedCents"`
	// RemainingCents is what is left of the grant, floored at zero.
	RemainingCents int64 `json:"remainingCents"`
}

// RollupBalance is the WALLET side: prepaid money the holder bought, exactly as
// the gateway's balance gate computes it. It is a separate block from
// RollupAllotment because the two are separate monies — one was sold with the
// plan, one was bought with a card — and a sum of them is not a number anyone
// holds.
type RollupBalance struct {
	// BalanceCents is the ledger balance.
	BalanceCents int64 `json:"balanceCents"`
	// HoldsCents is what is held against pending charges.
	HoldsCents int64 `json:"holdsCents"`
	// AvailableCents is balance less holds, floored at zero.
	AvailableCents int64 `json:"availableCents"`
}

// RollupView is a subject's month as a TYPED value: the plan, its included
// allotment, what was consumed, what ran over, and the wallet beside it.
type RollupView struct {
	// User is the billing subject this answers for.
	User string `json:"user"`
	// Plan is the slug the figures were computed against, after resolution.
	Plan string `json:"plan"`
	// Currency is the ISO code the cents are denominated in.
	Currency string `json:"currency"`
	// Period is the UTC month, YYYY-MM.
	Period string `json:"period"`
	// Included is the plan side: see RollupAllotment.
	Included RollupAllotment `json:"included"`
	// ConsumedCents is everything spent this month, inside the allotment and out.
	// Included.ConsumedCents is the part of it the grant covered.
	ConsumedCents int64 `json:"consumedCents"`
	// OverageCents is the part that ran past the grant — what the wallet pays for.
	OverageCents int64 `json:"overageCents"`
	// Balance is the wallet side: see RollupBalance.
	Balance RollupBalance `json:"balance"`
}

// errRollupNoOrg is ReadRollup REFUSING the question: with no tenant named there
// is no ledger to read, and an empty month is not the same answer as an unread one.
var errRollupNoOrg = errors.New("rollup: no organization")

// IsRollupRefusal reports whether ReadRollup refused the question — no tenant
// named — as against failing to read the ledger. The endpoint answers the first 400
// and the second 500, and a caller that collapses them shows a customer a month
// in which they spent nothing when the truth is that nothing could be read.
func IsRollupRefusal(err error) bool { return errors.Is(err, errRollupNoOrg) }

// ReadRollup is a subject's month — plan, included allotment, consumption,
// overage and balance — the QUESTION, with no HTTP in it.
//
// It takes values rather than a request so a caller that is not a request can
// ask: the same month is read over the internal plane by a peer that holds no
// ledger, and re-deriving it there would be a second answer to "how much of the
// plan is left", which is the figure a customer is shown and a gate acts on.
//
// Every figure comes off the SAME transactions the gateway's balance gate reads,
// at ONE instant (`now`), so no two of them can straddle a period boundary.
//
// An empty plan means "resolve it from the subscription", which is what an absent
// query parameter has always meant here; a named one is a projection preview and
// never mints, so it is safe to honour from anyone (the mint path resolves its
// plan through planForGrant instead). The plan the figures were actually computed
// against comes back on the value.
func ReadRollup(ctx context.Context, org *organization.Organization, user, plan string, now time.Time) (*RollupView, error) {
	if org == nil {
		return nil, errRollupNoOrg
	}
	ctx = org.Namespaced(ctx)
	db := datastore.New(ctx)

	plan, err := resolvePlanSlug(db, user, plan, org.TestMode())
	if err != nil {
		return nil, err
	}

	// Catalog-declared included allotment, and what is actually granted on the
	// balance this month (they match once the grant has run; before the first
	// grant the granted amount is 0 while the catalog amount shows the plan's
	// entitlement).
	includedMonthlyCents := IncludedMonthlyCents(plan)
	includedGrantedCents := allotment.GrantedCents(db, user, now, org.TestMode())

	// Consumption this UTC month (api-usage withdrawals).
	consumedCents := monthlyUsageCents(ctx, user, org.TestMode())

	includedRemaining := includedGrantedCents - consumedCents
	if includedRemaining < 0 {
		includedRemaining = 0
	}
	overageCents := consumedCents - includedGrantedCents
	if overageCents < 0 {
		overageCents = 0
	}
	// The part of the month's spend the GRANT covered — never more than was
	// granted, so the plan block stays a statement about the plan.
	consumedAgainstGrant := consumedCents
	if consumedAgainstGrant > includedGrantedCents {
		consumedAgainstGrant = includedGrantedCents
	}

	// Balance exactly as the gateway gate computes it.
	var balance, holds currency.Cents
	datas, err := txutil.GetTransactionsByCurrency(ctx, user, "iam-user", currency.USD, org.TestMode())
	if err != nil {
		return nil, err
	}
	if data, ok := datas.Data[currency.USD]; ok {
		balance = data.Balance
		holds = data.Holds
	}
	available := balance - holds
	if available < 0 {
		available = 0
	}

	return &RollupView{
		User:     user,
		Plan:     plan,
		Currency: "usd",
		Period:   allotment.Period(now),
		Included: RollupAllotment{
			MonthlyCents:   includedMonthlyCents,
			GrantedCents:   includedGrantedCents,
			ConsumedCents:  consumedAgainstGrant,
			RemainingCents: includedRemaining,
		},
		ConsumedCents: consumedCents,
		OverageCents:  overageCents,
		Balance: RollupBalance{
			BalanceCents:   int64(balance),
			HoldsCents:     int64(holds),
			AvailableCents: int64(available),
		},
	}, nil
}

// GetUsageRollup is the endpoint over ReadRollup. This is the single read surface
// the console billing UI renders.
//
//	GET /v1/billing/usage/rollup?user=hanzo/alice&plan=pro
//
// `plan` is optional; when omitted it is resolved from the user's subscription.
func GetUsageRollup(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)

	user := strings.ToLower(strings.TrimSpace(c.Query("user")))
	if user == "" {
		return http.Fail(c, 400, "user query parameter is required", nil)
	}

	view, err := ReadRollup(c.Context(), org, user, c.Query("plan"), time.Now())
	if err != nil {
		return http.Fail(c, 500, "failed to query balance", err)
	}
	return c.JSON(200, view)
}

// monthlyUsageCents sums api-usage withdrawals for a user since the first
// instant of the current UTC month. Mirrors dailyUsageCents but over the
// billing month, so the rollup's consumption aligns with the monthly allotment
// window.
func monthlyUsageCents(ctx context.Context, user string, isTest bool) int64 {
	db := datastore.New(ctx)
	rootKey := db.NewKey("synckey", "", 1, nil)

	now := time.Now().UTC()
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)

	transs := make([]*transaction.Transaction, 0)
	q := transaction.Query(db).Ancestor(rootKey).
		Filter("Test=", isTest).
		Filter("SourceKind=", "iam-user").
		Filter("SourceId=", user).
		Filter("Tags=", "api-usage")
	if _, err := q.GetAll(&transs); err != nil {
		return 0
	}

	var total int64
	for _, t := range transs {
		if !t.CreatedAt.Before(monthStart) {
			total += int64(t.Amount)
		}
	}
	return total
}
