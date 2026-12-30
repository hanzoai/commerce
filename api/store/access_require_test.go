package store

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
	"hanzo.ai/commerce/api/resources"
	"hanzo.ai/commerce/billing/paywall"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/billinginvoice"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/subscription"
	"hanzo.ai/commerce/util/bit"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/test/ae"
)

// gate mounts the real merchant product routes behind the real paywall.Require,
// and the real GET /store/access, as api.Route does. The org resolver is a stand-in
// for TokenRequired that puts `org` (or none, when nil) on the request.
type gate struct {
	t   *testing.T
	app *zip.App
}

func newGate(t *testing.T, ctx context.Context, org *organization.Organization) *gate {
	t.Helper()
	app := zip.New(zip.Config{DisableStartupMessage: true})
	resolve := func(c *zip.Ctx) error {
		if org != nil {
			c.Locals("organization", org)
		}
		// TokenRequired also resolves the caller's permissions; the rest list
		// handler reads them.
		c.Locals("permissions", bit.Field(permission.All))
		c.SetContext(ctx)
		return c.Next()
	}
	group := app.Group("")
	resources.Route(group, resolve, resolve, paywall.Require, nil)
	Route(group, resolve)
	return &gate{t: t, app: app}
}

func (g *gate) get(path string, header map[string]string) (int, []byte) {
	g.t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := g.app.Test(req, patient)
	if err != nil {
		g.t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	var body json.RawMessage
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body
}

// products is the status of the merchant product list.
func (g *gate) products(header map[string]string) int {
	code, _ := g.get("/product", header)
	return code
}

// access is GET /store/access: its status code and its answer.
func (g *gate) access(header map[string]string) (int, accessState) {
	code, body := g.get("/store/access", header)
	var st accessState
	if code == http.StatusOK || code == http.StatusServiceUnavailable {
		if err := json.Unmarshal(body, &st); err != nil {
			g.t.Fatalf("/store/access body %s: %v", body, err)
		}
	}
	return code, st
}

func seeded(t *testing.T) context.Context {
	t.Helper()
	ctx := ae.NewContext()
	t.Cleanup(ctx.Close)
	if _, _, err := billing.SeedPlans(ctx); err != nil {
		t.Fatalf("seed: %v", err)
	}
	t.Cleanup(func() { paywall.SetPlanLink(nil) })
	return ctx
}

func acme() *organization.Organization {
	org := &organization.Organization{}
	org.Name = "acme"
	return org
}

// linkTo installs a host plan link that answers `answer` for exactly `org`.
func linkTo(org string, answer bool, err error) {
	paywall.SetPlanLink(func(_ context.Context, asked string) (bool, error) {
		if err != nil {
			return false, err
		}
		return answer && asked == org, nil
	})
}

func subscribe(t *testing.T, ctx context.Context, org *organization.Organization, periodEnd time.Time, paid bool) {
	t.Helper()
	db := datastore.New(org.Namespaced(ctx))
	sub := subscription.New(db)
	sub.UserId = org.Name
	sub.PlanId = "go"
	sub.Plan.Slug, sub.Plan.Category, sub.Plan.Price = "go", "personal", 800
	sub.ProviderType = "square"
	sub.Status = subscription.Active
	sub.PeriodStart = time.Now().Add(-time.Hour)
	sub.PeriodEnd = periodEnd
	if err := sub.Create(); err != nil {
		t.Fatalf("create subscription: %v", err)
	}
	if !paid {
		return
	}
	inv := billinginvoice.New(db)
	inv.UserId = sub.UserId
	inv.SubscriptionId = sub.Id()
	inv.Status = billinginvoice.Paid
	inv.AmountDue = 800
	inv.AmountPaid = 800
	inv.PeriodStart = sub.PeriodStart
	inv.PeriodEnd = sub.PeriodEnd
	inv.PaidAt = sub.PeriodStart
	inv.PaymentMethod = "square"
	inv.PaymentRef = "pay_" + sub.Id()
	if err := inv.Create(); err != nil {
		t.Fatalf("create paid invoice: %v", err)
	}
	sub.CurrentInvoiceId = inv.Id()
	if err := sub.Update(); err != nil {
		t.Fatalf("link invoice: %v", err)
	}
}

// An org on a plan the host links it to, with no subscription row of its own,
// is a paying customer: the product list answers 200 and /store/access says
// allowed. Before, Require read only the org's own rows and answered 402.
func TestPlanLinkedOrgWithNoSubscriptionIsAllowed(t *testing.T) {
	ctx := seeded(t)
	linkTo("acme", true, nil)
	g := newGate(t, ctx, acme())

	if code := g.products(nil); code != http.StatusOK {
		t.Fatalf("product list for a plan-linked org = %d, want 200", code)
	}
	code, st := g.access(nil)
	if code != http.StatusOK || !st.Allowed || st.Status != "plan_link" {
		t.Fatalf("/store/access for a plan-linked org = %d %+v, want 200 allowed plan_link", code, st)
	}
}

// A link the host keeps for another org opens nothing here.
func TestPlanLinkIsTheOrgsOwn(t *testing.T) {
	ctx := seeded(t)
	linkTo("someone-else", true, nil)
	g := newGate(t, ctx, acme())

	if code := g.products(nil); code != http.StatusPaymentRequired {
		t.Fatalf("product list with another org's link = %d, want 402", code)
	}
	if _, st := g.access(nil); st.Allowed {
		t.Fatalf("/store/access with another org's link = %+v, want refused", st)
	}
}

// No org resolved is refused by both, never let through. Before, Require passed
// such a request on and GET /store/access panicked on the missing org.
func TestNoOrgIsRefused(t *testing.T) {
	ctx := seeded(t)
	linkTo("acme", true, nil)
	g := newGate(t, ctx, nil)

	if code := g.products(nil); code != http.StatusForbidden {
		t.Fatalf("product list with no org = %d, want 403", code)
	}
	code, st := g.access(nil)
	if code != http.StatusOK || st.Allowed || st.Status != paywall.OrgRequired {
		t.Fatalf("/store/access with no org = %d %+v, want refused %s", code, st, paywall.OrgRequired)
	}
}

// The gate and the read agree in every state: the product list is 200 exactly
// when /store/access says allowed, and both fail closed (503) together when the
// question cannot be answered.
func TestRequireAndAccessAlwaysAgree(t *testing.T) {
	superadmin := map[string]string{"X-User-IsAdmin": "true"}
	for _, tc := range []struct {
		name    string
		org     bool
		setup   func(t *testing.T, ctx context.Context, org *organization.Organization)
		header  map[string]string
		allowed bool
		down    bool
		refusal int // the refused product list's status; 0 is 402
	}{
		{name: "nothing", org: true, setup: func(*testing.T, context.Context, *organization.Organization) {}},
		{name: "own paid plan", org: true, allowed: true, setup: func(t *testing.T, ctx context.Context, o *organization.Organization) {
			subscribe(t, ctx, o, time.Now().Add(time.Hour), true)
		}},
		{name: "own unpaid plan", org: true, setup: func(t *testing.T, ctx context.Context, o *organization.Organization) {
			subscribe(t, ctx, o, time.Now().Add(time.Hour), false)
		}},
		{name: "own plan ended", org: true, setup: func(t *testing.T, ctx context.Context, o *organization.Organization) {
			subscribe(t, ctx, o, time.Now().Add(-time.Hour), true)
		}},
		{name: "plan link", org: true, allowed: true, setup: func(*testing.T, context.Context, *organization.Organization) {
			linkTo("acme", true, nil)
		}},
		{name: "plan link unanswered", org: true, down: true, setup: func(*testing.T, context.Context, *organization.Organization) {
			linkTo("acme", false, errors.New("host billing down"))
		}},
		{name: "no org", refusal: http.StatusForbidden, setup: func(*testing.T, context.Context, *organization.Organization) {}},
		{name: "superadmin, no plan", org: true, header: superadmin, allowed: true, setup: func(*testing.T, context.Context, *organization.Organization) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := seeded(t)
			var org *organization.Organization
			if tc.org {
				org = acme()
			}
			tc.setup(t, ctx, org)
			g := newGate(t, ctx, org)

			products := g.products(tc.header)
			code, st := g.access(tc.header)

			switch {
			case tc.down:
				if products != http.StatusServiceUnavailable || code != http.StatusServiceUnavailable {
					t.Fatalf("unanswered: products %d, access %d; want both 503", products, code)
				}
			default:
				if code != http.StatusOK {
					t.Fatalf("/store/access = %d, want 200", code)
				}
				if st.Allowed != tc.allowed {
					t.Fatalf("/store/access allowed = %v (%s), want %v", st.Allowed, st.Status, tc.allowed)
				}
				if (products == http.StatusOK) != st.Allowed {
					t.Fatalf("disagree: product list %d but /store/access allowed=%v (%s)", products, st.Allowed, st.Status)
				}
				want := tc.refusal
				if want == 0 {
					want = http.StatusPaymentRequired
				}
				if !st.Allowed && products != want {
					t.Fatalf("refused product list = %d, want %d", products, want)
				}
			}
		})
	}
}
