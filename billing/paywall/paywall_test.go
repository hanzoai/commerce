package paywall

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"zap-proto.io/zip"

	billing "hanzo.ai/commerce/api/billing"
	"hanzo.ai/commerce/billing/engine"
	"hanzo.ai/commerce/billing/invite"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/billinginvoice"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/plan"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/models/transaction"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/util/test/ae"
)

const org = "acme"

// newDB opens a store with the catalog seeded into the plan authority, as a boot
// does: the admin opens only on a Hanzo plan, a row of the authority.
func newDB(t *testing.T) (*datastore.Datastore, func()) {
	t.Helper()
	ctx := ae.NewContext()
	if _, _, err := billing.SeedPlans(ctx); err != nil {
		t.Fatalf("seed: %v", err)
	}
	return datastore.New(ctx), func() { ctx.Close() }
}

// allow drives the decision over ONE store (subscriptions, trial credit and
// invites share the test db), creating and reading through the same handle.
func allow(db *datastore.Datastore, at time.Time) (bool, string, error) {
	return decide(context.Background(), []*datastore.Datastore{db}, db, db, org, at)
}

func seedSubscription(t *testing.T, db *datastore.Datastore, status subscription.Status, at time.Time) {
	t.Helper()
	sub := subscription.New(db)
	sub.UserId = org
	sub.PlanId = "go"
	sub.Plan.Slug, sub.Plan.Category, sub.Plan.Price = "go", "personal", 800
	sub.ProviderType = "square"
	sub.Status = status
	switch status {
	case subscription.Active:
		sub.PeriodStart = at.Add(-time.Hour)
		sub.PeriodEnd = at.Add(time.Hour)
	case subscription.Trialing:
		sub.TrialStart = at.Add(-24 * time.Hour)
		sub.TrialEnd = at.Add(24 * time.Hour)
	}
	if err := sub.Create(); err != nil {
		t.Fatalf("create subscription: %v", err)
	}
	if status == subscription.Active {
		if _, err := engine.CreatePaidFirstInvoice(db, sub, "square", "sq_seed_"+org); err != nil {
			t.Fatalf("create paid invoice: %v", err)
		}
		if err := sub.Update(); err != nil {
			t.Fatalf("update subscription: %v", err)
		}
	}
}

// TestAllowed_Subscribed proves an org with a current active paid subscription is
// allowed (reason "active").
func TestAllowed_Subscribed(t *testing.T) {
	db, done := newDB(t)
	defer done()
	now := time.Now()

	seedSubscription(t, db, subscription.Active, now)

	ok, reason, err := allow(db, now)
	if err != nil || !ok || reason != reasonActive {
		t.Fatalf("subscribed access = %v %q err=%v, want allow/active", ok, reason, err)
	}
}

// TestAllowed_Trialing proves a trial opened before commerce stopped selling them
// (its window still open) is allowed (reason "trialing") until its end.
func TestAllowed_Trialing(t *testing.T) {
	db, done := newDB(t)
	defer done()
	now := time.Now()

	seedSubscription(t, db, subscription.Trialing, now)

	ok, reason, err := allow(db, now)
	if err != nil || !ok || reason != reasonTrialing {
		t.Fatalf("trialing access = %v %q err=%v, want allow/trialing", ok, reason, err)
	}
}

// trialCredit writes a store trial's credit as billing/trial wrote it, expiring at
// expires (zero: no expiry).
func trialCredit(t *testing.T, db *datastore.Datastore, expires time.Time) {
	t.Helper()
	tx := transaction.New(db)
	tx.Type = transaction.Deposit
	tx.DestinationId = org + "/alice"
	tx.DestinationKind = "iam-user"
	tx.Currency = "usd"
	tx.Amount = currency.Cents(2000)
	tx.Tags = "trial-credit"
	tx.ExpiresAt = expires
	if err := tx.Create(); err != nil {
		t.Fatalf("create trial credit: %v", err)
	}
}

// A trial opened before commerce stopped selling them runs to its end: its credit
// opens the admin until it expires, and not after; a credit that names no end
// opens nothing.
func TestAllowed_AnOpenTrialCreditRunsToItsEnd(t *testing.T) {
	now := time.Now()
	for name, c := range map[string]struct {
		expires time.Time
		allowed bool
	}{
		"open":      {now.Add(7 * 24 * time.Hour), true},
		"expired":   {now.Add(-24 * time.Hour), false},
		"no expiry": {time.Time{}, false},
		"a year":    {now.AddDate(1, 0, 0), false},
	} {
		db, done := newDB(t)
		trialCredit(t, db, c.expires)
		ok, reason, err := allow(db, now)
		switch {
		case err != nil:
			t.Errorf("%s: %v", name, err)
		case c.allowed && (!ok || reason != reasonTrialCredit):
			t.Errorf("%s trial credit: %v %q, want allowed by its trial credit", name, ok, reason)
		case !c.allowed && (ok || reason != DeniedCode):
			t.Errorf("%s trial credit: %v %q, want deny/subscription_required", name, ok, reason)
		}
		done()
	}
}

// Any paid plan opens the admin — a rung on sale or a retired one still held —
// and a free plan, or a paid row no payment backs, does not.
func TestAllowed_AnyPaidPlan(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		slug, provider string
		cents          int64
		paid           bool
		want           bool
	}{
		{"ultra", "square", 19500, true, true},
		{"max-20x", "square", 20000, true, true},
		{"free", "square", 0, true, false},
		{"pro-3x", "internal", 1500, false, false},
		{"pro-3x", "paypal", 1500, false, false},
		{"pro-3x", "credit", 1500, false, false},
		{"merchant-box", "square", 2900, true, false},
	} {
		db, done := newDB(t)
		sub := subscription.New(db)
		sub.UserId, sub.PlanId, sub.ProviderType, sub.Status = org, tc.slug, tc.provider, subscription.Active
		sub.Plan.Slug, sub.Plan.Category, sub.Plan.Price = tc.slug, "personal", currency.Cents(tc.cents)
		sub.PeriodStart, sub.PeriodEnd = now.Add(-time.Hour), now.Add(time.Hour)
		if err := sub.Create(); err != nil {
			t.Fatalf("create %s: %v", tc.slug, err)
		}
		if tc.paid && tc.cents > 0 {
			if _, err := engine.CreatePaidFirstInvoice(db, sub, tc.provider, "pay_"+tc.slug); err != nil {
				t.Fatalf("invoice %s: %v", tc.slug, err)
			}
			if err := sub.Update(); err != nil {
				t.Fatalf("update %s: %v", tc.slug, err)
			}
		}
		if ok, _, err := allow(db, now); err != nil || ok != tc.want {
			t.Errorf("%s by %s (paid=%v): allowed=%v err=%v, want %v", tc.slug, tc.provider, tc.paid, ok, err, tc.want)
		}
		done()
	}
}

// TestAllowed_InviteRedeemed proves an org that has redeemed an invite code —
// with no subscription — is allowed (reason "invite").
func TestAllowed_InviteRedeemed(t *testing.T) {
	db, done := newDB(t)
	defer done()
	now := time.Now()

	if _, err := invite.Mint(db, "WELCOME", "beta"); err != nil {
		t.Fatalf("mint invite: %v", err)
	}
	if _, redeemed, err := invite.Redeem(db, "WELCOME", org); err != nil || !redeemed {
		t.Fatalf("redeem invite = redeemed:%v err=%v, want redeemed", redeemed, err)
	}

	ok, reason, err := allow(db, now)
	if err != nil || !ok || reason != reasonInvite {
		t.Fatalf("invite access = %v %q err=%v, want allow/invite", ok, reason, err)
	}
}

// TestAllowed_None proves an org with neither access path is denied
// with the subscription_required code.
func TestAllowed_None(t *testing.T) {
	db, done := newDB(t)
	defer done()

	ok, reason, err := allow(db, time.Now())
	if err != nil || ok || reason != DeniedCode {
		t.Fatalf("no-access = %v %q err=%v, want deny/subscription_required", ok, reason, err)
	}
}

// TestAllowed_InviteForAnotherOrgRejected proves an invite redeemed by a
// DIFFERENT org does not unlock this org.
func TestAllowed_InviteForAnotherOrgRejected(t *testing.T) {
	db, done := newDB(t)
	defer done()

	if _, err := invite.Mint(db, "OTHER", ""); err != nil {
		t.Fatalf("mint invite: %v", err)
	}
	if _, _, err := invite.Redeem(db, "OTHER", "someone-else"); err != nil {
		t.Fatalf("redeem invite: %v", err)
	}

	ok, reason, err := allow(db, time.Now())
	if err != nil || ok || reason != DeniedCode {
		t.Fatalf("other-org invite = %v %q err=%v, want deny/subscription_required", ok, reason, err)
	}
}

// TestRequire_Denies402Shape drives the Require middleware end to end for an org
// with no access and asserts the 402 status and the {code:"subscription_required"}
// body contract the console reads.
func TestRequire_Denies402Shape(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	o := organization.New(datastore.New(ctx))
	o.Name = org

	reached := false
	app := zip.New(zip.Config{DisableStartupMessage: true})
	app.Use(zip.H(func(c *zip.Ctx) error {
		c.Locals("organization", o)
		return c.Next()
	}))
	app.Use(zip.H(Require))
	app.Raw(http.MethodGet, "/x", func(c *zip.Ctx) error { reached = true; return c.NoContent(http.StatusOK) })

	resp, err := app.Test(httptest.NewRequest(http.MethodGet, "/x", nil))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	if resp.StatusCode != http.StatusPaymentRequired || reached {
		t.Fatalf("no-access gate: status=%d reached=%v, want 402 & not-reached", resp.StatusCode, reached)
	}
	var body struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body.Code != DeniedCode {
		t.Fatalf("deny code = %q, want %q", body.Code, DeniedCode)
	}
}

// A merchant's own plan, in its namespace, is not a Hanzo plan even when it wears
// a Hanzo slug: a customer of the merchant paying for it opens nothing.
func TestAllowed_IgnoresAMerchantsOwnPlan(t *testing.T) {
	db, done := newDB(t)
	defer done()
	now := time.Now()
	own := plan.New(db)
	own.Slug, own.Name, own.Category, own.Price = "go", "Merchant's Go box", "personal", 800
	if err := own.Create(); err != nil {
		t.Fatalf("merchant plan: %v", err)
	}
	sub := subscription.New(db)
	sub.UserId, sub.PlanId, sub.ProviderType, sub.Status = org, own.Id(), "square", subscription.Active
	sub.Plan.Slug, sub.Plan.Category, sub.Plan.Price = "go", "personal", 800
	sub.PeriodStart, sub.PeriodEnd = now.Add(-time.Hour), now.Add(time.Hour)
	if err := sub.Create(); err != nil {
		t.Fatalf("create subscription: %v", err)
	}
	if ok, _, err := allow(db, now); err != nil || ok {
		t.Fatalf("a merchant's own go plan: allowed=%v err=%v, want refused", ok, err)
	}
}

// A staff gift is written as billing/grant writes it: the Hanzo plan copied into
// the org's namespace, the row naming that copy's id. It opens the admin for its
// period, as the plan it was copied from would.
func TestAllowed_OpensOnAStaffGiftOfAPlanCopy(t *testing.T) {
	db, done := newDB(t)
	defer done()
	now := time.Now()
	copied := plan.New(db)
	copied.Slug, copied.Name, copied.Price = "dev", "Pro", 2000
	if err := copied.Create(); err != nil {
		t.Fatalf("plan copy: %v", err)
	}
	sub := subscription.New(db)
	sub.UserId, sub.PlanId, sub.ProviderType, sub.Status = org, copied.Id(), "manual_gift", subscription.Active
	sub.Plan.Slug, sub.Plan.Category, sub.Plan.Price = "dev", "personal", 2000
	sub.PeriodStart, sub.PeriodEnd = now.Add(-time.Hour), now.AddDate(0, 6, 0)
	if err := sub.Create(); err != nil {
		t.Fatalf("create subscription: %v", err)
	}
	if ok, _, err := allow(db, now); err != nil || !ok {
		t.Fatalf("a staff gift on a plan copy: allowed=%v err=%v, want open", ok, err)
	}
}

// Allowed with no org refuses, and never reaches a store.
func TestAllowed_NoOrgRefused(t *testing.T) {
	for _, o := range []*organization.Organization{nil, {}} {
		ok, reason, err := Allowed(context.Background(), o)
		if err != nil || ok || reason != OrgRequired {
			t.Fatalf("no org %+v: %v %q err=%v, want refused %s", o, ok, reason, err, OrgRequired)
		}
	}
}

// A host plan link opens an org with no subscription; an unanswered link fails
// closed with its error rather than reading as "no link".
func TestAllowed_PlanLink(t *testing.T) {
	db, done := newDB(t)
	defer done()
	defer SetPlanLink(nil)
	now := time.Now()

	if ok, _, err := allow(db, now); err != nil || ok {
		t.Fatalf("no link installed: allowed=%v err=%v, want refused", ok, err)
	}
	SetPlanLink(func(_ context.Context, asked string) (bool, error) { return asked == org, nil })
	if ok, reason, err := allow(db, now); err != nil || !ok || reason != reasonPlanLink {
		t.Fatalf("linked: %v %q err=%v, want allowed plan_link", ok, reason, err)
	}
	down := errors.New("host billing down")
	SetPlanLink(func(context.Context, string) (bool, error) { return true, down })
	if ok, _, err := allow(db, now); !errors.Is(err, down) || ok {
		t.Fatalf("unanswered link: allowed=%v err=%v, want refused with the error", ok, err)
	}
}

func TestDenied_UnpaidOrRevokedInvoices(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name string
		edit func(t *testing.T, inv *billinginvoice.BillingInvoice)
	}{
		{
			name: "open_invoice",
			edit: func(t *testing.T, inv *billinginvoice.BillingInvoice) {
				inv.Status = billinginvoice.Open
				inv.AmountPaid = 0
			},
		},
		{
			name: "uncollectible_denied_capture",
			edit: func(t *testing.T, inv *billinginvoice.BillingInvoice) {
				inv.Status = billinginvoice.Uncollectible
				inv.AmountPaid = 0
			},
		},
		{
			name: "zero_amount_paid",
			edit: func(t *testing.T, inv *billinginvoice.BillingInvoice) {
				inv.AmountPaid = 0
			},
		},
		{
			name: "fully_refunded",
			edit: func(t *testing.T, inv *billinginvoice.BillingInvoice) {
				inv.Refund("rf-full", inv.AmountPaid)
			},
		},
		{
			name: "disputed",
			edit: func(t *testing.T, inv *billinginvoice.BillingInvoice) {
				if !inv.SetDispute("PROCESSING", 1, now) {
					t.Fatal("SetDispute failed")
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, done := newDB(t)
			defer done()
			seedSubscription(t, db, subscription.Active, now)
			var invs []*billinginvoice.BillingInvoice
			if _, err := billinginvoice.Query(db).GetAll(&invs); err != nil || len(invs) != 1 {
				t.Fatalf("seeded invoices = %d, err=%v", len(invs), err)
			}
			inv := billinginvoice.New(db)
			if err := inv.GetById(invs[0].Id()); err != nil {
				t.Fatal(err)
			}
			tc.edit(t, inv)
			if err := inv.Update(); err != nil {
				t.Fatal(err)
			}
			if ok, reason, err := allow(db, now); err != nil || ok || reason != DeniedCode {
				t.Fatalf("%s: allowed=%v reason=%q err=%v, want denied/%s", tc.name, ok, reason, err, DeniedCode)
			}
		})
	}
}
