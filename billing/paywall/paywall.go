// Package paywall is the commerce admin subscription gate. Org == store ==
// namespace: an org may use the commerce admin only when it holds a paid Hanzo
// plan (billing.Unlocks: any plan on sale, or a retired one it still pays for),
// holds a plan through a link the host keeps (SetPlanLink), is inside a trial
// opened before commerce stopped selling trials, or holds a redeemed invite code.
// Otherwise the gate returns 402 subscription_required.
//
// Allowed is the ONE rule. Require (the route gate) and GET /store/access (what
// the admin asks before it renders) both answer through Decide, so a page the
// admin shows is a page the API serves.
//
// It reuses the existing money primitives — it does NOT invent a parallel billing
// stack:
//
//   - subscription: models/subscription, the same records SubscribeWithCard
//     writes, asked by billing.Unlocks.
//   - trial credit: the expiring trial-credit deposit a store trial was funded
//     with, before trials ended; it opens the admin until it expires, and
//     nothing grants one now.
//   - invite: billing/invite (the referrals code→org primitive, reimplemented
//     natively — commerce never imports cloud).
//   - plan link: an org whose plan the HOST bills (cloud links an org to a plan
//     it sells) holds no subscription row here. The host answers for it through
//     the PlanLink it installs at boot; a standalone binary installs none.
//
// Require is the per-request middleware — a sibling to middleware.TokenRequired
// in the zip chain, mounted AFTER it so the org is already resolved. It is NOT
// mounted on /healthz, /v1/billing/*, the subscribe/invite endpoints, or
// the public catalog (those are how an org acquires access, or are unauthenticated
// probes/reads), and it passes platform-admin callers straight through. A request
// that reaches it with no org is refused (403 org_required): there is no one to
// entitle.
package paywall

import (
	"context"
	"strings"
	"sync/atomic"
	"time"

	"zap-proto.io/zip"

	billing "hanzo.ai/commerce/api/billing"
	"hanzo.ai/commerce/billing/invite"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/models/transaction"
)

// DeniedCode is the machine-readable denial code the console routes to an
// upgrade/redeem prompt. Mirrors the cloud edge gate's denyVerdict shape.
const DeniedCode = "subscription_required"

// Allow reasons (also the machine-readable status returned to the caller).
const (
	reasonActive      = "active"
	reasonTrialing    = "trialing"
	reasonTrialCredit = "trial_credit"
	reasonInvite      = "invite"
	reasonPlanLink    = "plan_link"
	reasonSuperAdmin  = "superadmin"
)

// OrgRequired is the denial when no org is in hand: refused (403, its own code,
// so a caller whose org failed to resolve is not told to subscribe), never let
// through. Before, Require passed such a request on, so a route mounted without
// the org resolver in front of it was open to anyone.
const OrgRequired = "org_required"

// PlanLink answers whether org holds a plan through a link the host keeps — a
// plan the host sells and bills, which writes no subscription row in commerce.
// An error is an unanswered question, and the gate fails closed on it (503).
type PlanLink func(ctx context.Context, org string) (bool, error)

var planLink atomic.Pointer[PlanLink]

// SetPlanLink installs the host's plan-link source. Embed calls it at boot with
// EmbedConfig.PlanLink, before the server takes requests; nil removes it
// (standalone has none). The link is asked only when no local entitlement
// (own plan, trial credit, invite) answers, on each such request: a host that
// reaches a remote store for it should cache.
func SetPlanLink(link PlanLink) {
	if link == nil {
		planLink.Store(nil)
		return
	}
	planLink.Store(&link)
}

func linked(ctx context.Context, org string) (bool, error) {
	link := planLink.Load()
	if link == nil {
		return false, nil
	}
	return (*link)(ctx, org)
}

// Allowed is the single access decision for org, read now: its own paid plan in
// either money store, a plan the host links it to, a trial credit still running,
// or a redeemed invite. ctx is the request's context (un-namespaced); no org is
// refused with OrgRequired. A store or plan-link error is returned so the caller
// fails closed.
func Allowed(ctx context.Context, org *organization.Organization) (bool, string, error) {
	if org == nil || strings.TrimSpace(org.Name) == "" {
		return false, OrgRequired, nil
	}
	nsCtx := org.Namespaced(ctx)
	// Subscriptions may live in EITHER money store (see decide); trial credit is
	// read from the shared namespace-scoped store the balance gate uses.
	shared := datastore.New(nsCtx)
	perOrg := datastore.NewNamespaced(nsCtx)
	invDB := invite.SystemDB(ctx) // invites — global system namespace
	return decide(ctx, []*datastore.Datastore{shared, perOrg}, shared, invDB, org.Name, time.Now())
}

// Decide is Allowed for a request: a platform superadmin administrates across
// orgs and is never paywalled; anyone else is the org the request resolved.
// Require and GET /store/access both answer through it, so they cannot disagree.
func Decide(c *zip.Ctx) (bool, string, error) {
	if claims := iammiddleware.GetIAMClaims(c); claims != nil && claims.IsSuperAdmin() {
		return true, reasonSuperAdmin, nil
	}
	org, _ := middleware.GetOrganizationOK(c)
	return Allowed(c.Context(), org)
}

// decide is the rule Allowed applies. It ALLOWS when the org has, in order:
//
//  1. a paid plan in ANY of subDBs (billing.Unlocks), OR
//  2. a trial credit still running (txDB, org namespace), OR
//  3. a redeemed invite (invDB, the system-namespace invite directory), OR
//  4. a plan the host links it to (PlanLink) — last, so a host outage never
//     closes an org entitled here, and the host is asked only when needed.
//
// Otherwise it returns (false, DeniedCode, nil). A backing-store error is
// surfaced so the gate can fail closed with 503 rather than silently allow.
//
// subDBs is a slice because in production a subscription may live in EITHER the
// per-org file store (rows written through NewNamespaced) OR the shared
// namespace-scoped store (SubscribeWithCard via New) — the gate must be a strict
// superset of both money paths and never block a paying customer. txDB carries
// the trial-credit ledger; invDB is the global "system" invite directory.
func decide(ctx context.Context, subDBs []*datastore.Datastore, txDB, invDB *datastore.Datastore, org string, at time.Time) (bool, string, error) {
	for _, subDB := range subDBs {
		if subDB == nil {
			continue
		}
		if ok, reason, err := hasSubscription(subDB, at); err != nil {
			return false, "", err
		} else if ok {
			return true, reason, nil
		}
	}

	if ok, err := hasTrialCredit(txDB, at); err != nil {
		return false, "", err
	} else if ok {
		return true, reasonTrialCredit, nil
	}

	if ok, err := invite.OrgRedeemed(invDB, org); err != nil {
		return false, "", err
	} else if ok {
		return true, reasonInvite, nil
	}

	if ok, err := linked(ctx, org); err != nil {
		return false, "", err
	} else if ok {
		return true, reasonPlanLink, nil
	}

	return false, DeniedCode, nil
}

// hasSubscription reports whether the org holds a plan that unlocks it at `at`
// (billing.Unlocks): any paid Hanzo plan in the org namespace, on sale or retired.
func hasSubscription(db *datastore.Datastore, at time.Time) (bool, string, error) {
	subs := make([]*subscription.Subscription, 0)
	if _, err := subscription.Query(db).GetAll(&subs); err != nil {
		return false, "", err
	}
	// A row whose payment cannot be read does not decide against another that
	// does unlock; with none, the error closes the gate with 503, never 402.
	var unread error
	for _, sub := range subs {
		ok, err := billing.Unlocks(db.Context, sub, at)
		if err != nil {
			unread = err
		}
		if !ok {
			continue
		}
		if sub.Status == subscription.Trialing {
			return true, reasonTrialing, nil
		}
		return true, reasonActive, nil
	}
	return false, "", unread
}

// trialCreditTag is the tag a store trial's credit carried: "trial-credit", or
// "trial-credit:<storeID>" for one store's.
const trialCreditTag = "trial-credit"

// trialCreditMost is the longest a trial credit ran: 30 days, and a day's grace.
const trialCreditMost = 31 * 24 * time.Hour

// hasTrialCredit reports whether the org is inside a trial opened before commerce
// stopped selling trials: an unexpired, positive trial-credit deposit in its
// ledger. Every such credit carried the end of its trial; one with no expiry, or
// one longer than any trial commerce sold, opens nothing.
func hasTrialCredit(db *datastore.Datastore, at time.Time) (bool, error) {
	root := db.NewKey("synckey", "", 1, nil)
	deps := make([]*transaction.Transaction, 0, 8)
	if _, err := transaction.Query(db).Ancestor(root).
		Filter("DestinationKind=", "iam-user").GetAll(&deps); err != nil {
		return false, err
	}
	for _, t := range deps {
		if t.Type != transaction.Deposit || t.Amount <= 0 {
			continue
		}
		if t.Tags != trialCreditTag && !strings.HasPrefix(t.Tags, trialCreditTag+":") {
			continue
		}
		// A trial credit ran no longer than any trial commerce sold.
		if !t.ExpiresAt.IsZero() && t.ExpiresAt.After(at) && t.ExpiresAt.Sub(t.CreatedAt) <= trialCreditMost {
			return true, nil
		}
	}
	return false, nil
}

// Require is the per-request access gate. Mount it as a sibling to
// middleware.TokenRequired, AFTER it, on the commerce admin route surface.
func Require(c *zip.Ctx) error {
	allowed, reason, err := Decide(c)
	if err != nil {
		return unavailable(c)
	}
	if !allowed {
		if reason == OrgRequired {
			return noOrg(c)
		}
		return deny(c, reason)
	}
	return c.Next()
}

// deny renders the 402 subscription_required denial. Top-level `code` is the
// stable contract the console reads; the nested `error` envelope mirrors the
// cloud edge gate's denyVerdict shape so every Hanzo surface denies alike.
func deny(c *zip.Ctx, reason string) error {
	if reason == "" {
		reason = DeniedCode
	}
	return c.JSON(402, map[string]any{
		"code": DeniedCode,
		"error": map[string]string{
			"code":    DeniedCode,
			"reason":  reason,
			"message": "This store needs an active subscription. Subscribe to a plan, or redeem an invite code.",
		},
	})
}

// noOrg renders the refusal of a request with no org: 403 org_required, not a
// subscribe prompt — paying would not open it.
func noOrg(c *zip.Ctx) error {
	return c.JSON(403, map[string]any{
		"code": OrgRequired,
		"error": map[string]string{
			"code":    OrgRequired,
			"message": "No organization is selected for this request.",
		},
	})
}

// unavailable renders the fail-closed 503 when the billing backend can't be read,
// matching the cloud gate's balance_unavailable shape.
func unavailable(c *zip.Ctx) error {
	return c.JSON(503, map[string]any{
		"error": map[string]string{
			"code":    "billing_unavailable",
			"message": "Billing temporarily unavailable; retry.",
		},
	})
}
