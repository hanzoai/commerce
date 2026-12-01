package billing

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/zap-proto/zip"

	"github.com/hanzoai/commerce/billing/engine"
	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/billinginvoice"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/subscription"
	"github.com/hanzoai/commerce/models/types/currency"
	pkgauth "github.com/hanzoai/commerce/pkg/auth"
	types "github.com/hanzoai/commerce/types"
	"github.com/hanzoai/commerce/util/test/ae"
)

func invokeFoundersCard(org *organization.Organization, ctx ae.Context, body string, headers map[string]string) *http.Response {
	req := httptest.NewRequest(http.MethodPost, "/v1/billing/subscribe/card", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	app := zip.New(zip.Config{DisableStartupMessage: true})
	app.Raw("POST", "/v1/billing/subscribe/card", func(c *zip.Ctx) error {
		c.Locals("organization", org)
		c.SetContext(ctx)
		return c.Next()
	}, pkgauth.Identity(false), SubscribeWithCard)
	resp, err := app.Test(req, patient)
	if err != nil {
		panic(err)
	}
	return resp
}

func foundersHeaders(user, key string) map[string]string {
	return map[string]string{
		"X-User-Id":         user,
		"X-User-Email":      "alice@example.com",
		"X-Idempotency-Key": key,
	}
}

func buyFounders(t *testing.T) (ae.Context, *organization.Organization, *MockSquareProcessor, *subscription.Subscription, *billinginvoice.BillingInvoice) {
	t.Helper()
	ctx := ae.NewContext()
	t.Cleanup(ctx.Close)
	org := moneyOrg("hanzo")
	m := squareMock("cust_founders", "ccof_founders", "sqpay_founders")
	withFakeSquare(t, m)
	resp := invokeFoundersCard(org, ctx, `{
		"sourceId":"cnon:ok","planId":"founders-edition","userId":"hanzo/victim",
		"quantity":7,"currency":"eur","interval":"year","coupon":"IGNORED","balanceCents":100
	}`, foundersHeaders("alice", "founders-purchase"))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("purchase = %d %s, want 201", resp.StatusCode, bodyOf(resp))
	}
	db := datastore.New(org.Namespaced(ctx))
	sub := parentSub(t, db, "hanzo/alice", foundersEditionSlug)
	if sub == nil {
		t.Fatal("no founders subscription for the verified user")
	}
	invs := invoicesForSub(t, db, sub.Id())
	if len(invs) != 1 {
		t.Fatalf("invoices = %d, want 1", len(invs))
	}
	inv := billinginvoice.New(db)
	if err := inv.GetById(invs[0].Id()); err != nil {
		t.Fatalf("read invoice by id: %v", err)
	}
	return ctx, org, m, sub, inv
}

func TestFoundersEditionPurchaseBindsNamedUserAndExactTerms(t *testing.T) {
	ctx, org, m, sub, inv := buyFounders(t)
	if sub.UserId != "hanzo/alice" {
		t.Fatalf("subscription user = %q, want verified IAM user hanzo/alice", sub.UserId)
	}
	if sub.Quantity != 1 || sub.Plan.Interval != types.OneTime || sub.Plan.Currency != currency.USD {
		t.Fatalf("subscription terms = qty %d interval %q currency %q, want 1/one_time/usd", sub.Quantity, sub.Plan.Interval, sub.Plan.Currency)
	}
	if !sub.PeriodEnd.IsZero() {
		t.Fatalf("one-time subscription has recurring period end %v, want none", sub.PeriodEnd)
	}
	if m.chargeCalls != 1 || m.lastChargeAmount != 9900 || m.lastChargeCurrency != currency.USD {
		t.Fatalf("charge = %d call(s), %d %s; want one 9900 USD charge", m.chargeCalls, m.lastChargeAmount, m.lastChargeCurrency)
	}
	if inv.Status != billinginvoice.Paid || inv.AmountPaid != 9900 || inv.UserId != sub.UserId || inv.SubscriptionId != sub.Id() {
		t.Fatalf("invoice = %+v, want paid 9900 invoice bound to the subscription/user", inv)
	}
	if !inv.PeriodStart.IsZero() || !inv.PeriodEnd.IsZero() {
		t.Fatalf("one-time invoice has recurring period %v..%v, want none", inv.PeriodStart, inv.PeriodEnd)
	}
	if got := subscriptionPlanSlug(datastore.New(org.Namespaced(ctx)), sub.UserId, false); got != foundersEditionSlug {
		t.Fatalf("eligibility = %q, want %s from the paid invoice", got, foundersEditionSlug)
	}
	if SubscriptionMRRCents(sub) != 0 {
		t.Fatalf("one-time MRR = %d, want 0", SubscriptionMRRCents(sub))
	}
	if p := lookupPlan(foundersEditionSlug); p == nil || p.UsagePolicy != "metered" {
		t.Fatalf("founders usage policy = %+v, want metered AI outside the software licence", p)
	}
}

func TestFoundersEditionGuestRefusedBeforeCharge(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	org := moneyOrg("hanzo")
	m := squareMock("cust_guest", "ccof_guest", "sqpay_guest")
	withFakeSquare(t, m)
	resp := invokeFoundersCard(org, ctx, `{"sourceId":"cnon:ok","planId":"founders-edition","userId":"hanzo/victim"}`,
		map[string]string{"X-User-IsOrgAdmin": "true", "X-Idempotency-Key": "founders-guest"})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("guest purchase = %d %s, want 401", resp.StatusCode, bodyOf(resp))
	}
	if m.chargeCalls != 0 || m.addCardNonce != "" {
		t.Fatalf("guest purchase touched card: charges=%d nonce=%q", m.chargeCalls, m.addCardNonce)
	}
	if n, err := subscription.Query(datastore.New(org.Namespaced(ctx))).Filter("UserId=", "hanzo/victim").Count(); err != nil || n != 0 {
		t.Fatalf("guest purchase created %d subscriptions (%v)", n, err)
	}
}

func TestFoundersEditionNeverRenewsOrChargesAgain(t *testing.T) {
	ctx, org, m, sub, inv := buyFounders(t)
	db := datastore.New(org.Namespaced(ctx))
	if engine.IsDue(sub, time.Now()) {
		t.Fatal("one-time subscription is due")
	}
	charges := 0
	_, result, err := engine.RenewSubscription(context.Background(), db, sub, nil,
		func(context.Context, *datastore.Datastore, *billinginvoice.BillingInvoice, int64) (string, error) {
			charges++
			return "", fmt.Errorf("unexpected renewal charge")
		})
	if err != nil || result == nil || result.Success {
		t.Fatalf("renewal = %+v, %v; want no renewal", result, err)
	}
	if charges != 0 || m.chargeCalls != 1 {
		t.Fatalf("renewal charged %d time(s), total card charges %d; want 0/1", charges, m.chargeCalls)
	}
	if got := invoicesForSub(t, db, sub.Id()); len(got) != 1 || got[0].Id() != inv.Id() {
		t.Fatalf("renewal invoices = %+v, want only the first paid invoice", got)
	}
}

func TestFoundersEditionInvoiceRefundAndDisputeStateGatesEligibility(t *testing.T) {
	ctx, org, _, sub, inv := buyFounders(t)
	db := datastore.New(org.Namespaced(ctx))
	eligible := func() bool {
		return subscriptionPlanSlug(db, sub.UserId, false) == foundersEditionSlug
	}
	if !eligible() {
		t.Fatal("paid invoice does not grant eligibility")
	}
	if !inv.Refund("partial", 1000) {
		t.Fatal("partial refund was not recorded")
	}
	if err := inv.Update(); err != nil {
		t.Fatal(err)
	}
	if !eligible() {
		t.Fatal("partial refund removed eligibility")
	}
	if !inv.Refund("remainder", 8900) {
		t.Fatal("remaining refund was not recorded")
	}
	if err := inv.Update(); err != nil {
		t.Fatal(err)
	}
	if eligible() {
		t.Fatal("full refund still grants eligibility")
	}

	inv.Refunds = nil
	if !inv.SetDispute("PROCESSING", 1, time.Now()) {
		t.Fatal("dispute was not recorded")
	}
	if err := inv.Update(); err != nil {
		t.Fatal(err)
	}
	if eligible() {
		t.Fatal("disputed invoice still grants eligibility")
	}
	if !inv.SetDispute("WON", 2, time.Now()) {
		t.Fatal("won dispute was not recorded")
	}
	if err := inv.Update(); err != nil {
		t.Fatal(err)
	}
	if !eligible() {
		t.Fatal("won dispute with paid funds does not restore eligibility")
	}
}

func TestFoundersEditionRefundBeforeFirstEligibilityReadFailsClosed(t *testing.T) {
	ctx, org, _, sub, inv := buyFounders(t)
	if !inv.Refund("before-activation", inv.AmountPaid) {
		t.Fatal("full refund was not recorded")
	}
	if err := inv.Update(); err != nil {
		t.Fatal(err)
	}
	if got := subscriptionPlanSlug(datastore.New(org.Namespaced(ctx)), sub.UserId, false); got != "" {
		t.Fatalf("refunded-before-activation eligibility = %q, want none", got)
	}
}

func TestFoundersEditionOneTimePredicateRequiresAPaidReceipt(t *testing.T) {
	ctx, org, _, sub, inv := buyFounders(t)
	db := datastore.New(org.Namespaced(ctx))
	unpaid := billinginvoice.New(db)
	unpaid.UserId, unpaid.SubscriptionId = sub.UserId, sub.Id()
	unpaid.Status, unpaid.AmountDue = billinginvoice.Open, 9900
	if err := unpaid.Create(); err != nil {
		t.Fatal(err)
	}
	if !OneTimeInvoicePaid(db, sub) {
		t.Fatal("an unpaid duplicate hid the paid one-time receipt")
	}
	if !inv.Refund("full", inv.AmountPaid) {
		t.Fatal("full refund was not recorded")
	}
	if err := inv.Update(); err != nil {
		t.Fatal(err)
	}
	if OneTimeInvoicePaid(db, sub) {
		t.Fatal("an unpaid duplicate granted a refunded one-time purchase")
	}
}

func TestFoundersEditionDuplicatePurchaseAndWebhookAreIdempotent(t *testing.T) {
	ctx, org, m, sub, inv := buyFounders(t)
	body := `{
		"sourceId":"cnon:ok","planId":"founders-edition","userId":"hanzo/victim",
		"quantity":7,"currency":"eur","interval":"year","coupon":"IGNORED","balanceCents":100
	}`
	again := invokeFoundersCard(org, ctx, body, foundersHeaders("alice", "founders-purchase"))
	if again.StatusCode != http.StatusOK {
		t.Fatalf("duplicate purchase = %d %s, want 200 replay", again.StatusCode, bodyOf(again))
	}

	const secret = "whsec_founders_duplicate"
	event := []byte(fmt.Sprintf(`{
		"merchant_id":"M1","type":"payment.completed","event_id":"evt_founders_duplicate",
		"created_at":%q,"data":{"type":"payment","id":"sqpay_founders","object":{
			"id":"sqpay_founders","status":"COMPLETED","reference_id":"hanzo/alice",
			"amount_money":{"amount":9900,"currency":"USD"}
		}}
	}`, time.Now().UTC().Format(time.RFC3339)))
	for i := 0; i < 2; i++ {
		if resp := deliverWebhook(ctx, org.Name, secret, event, ""); resp.StatusCode != http.StatusOK {
			t.Fatalf("webhook delivery %d = %d %s, want 200", i+1, resp.StatusCode, bodyOf(resp))
		}
	}
	db := datastore.New(org.Namespaced(ctx))
	if m.chargeCalls != 1 {
		t.Fatalf("duplicate purchase/event charged %d times, want 1", m.chargeCalls)
	}
	if n, err := subscription.Query(db).Filter("UserId=", sub.UserId).Count(); err != nil || n != 1 {
		t.Fatalf("subscriptions after duplicates = %d (%v), want 1", n, err)
	}
	if got := invoicesForSub(t, db, sub.Id()); len(got) != 1 || got[0].Id() != inv.Id() {
		t.Fatalf("invoices after duplicates = %+v, want only %s", got, inv.Id())
	}
	if got := subscriptionPlanSlug(db, sub.UserId, false); got != foundersEditionSlug {
		t.Fatalf("eligibility after duplicates = %q, want %s", got, foundersEditionSlug)
	}
}

func TestFoundersEditionIntervalAndView(t *testing.T) {
	sp := lookupPlan(foundersEditionSlug)
	if sp == nil || sp.Interval != string(types.OneTime) || sp.Price != 9900 {
		t.Fatalf("catalog founders = %+v, want one-time $99", sp)
	}
	row := planFromStatic(sp)
	for _, interval := range []types.Interval{"", types.OneTime} {
		at, err := planAtInterval(row, interval)
		if err != nil || at.Interval != types.OneTime || at.Price != 9900 {
			t.Fatalf("interval %q = %+v, %v; want one-time $99", interval, at, err)
		}
	}
	for _, interval := range []types.Interval{types.Monthly, types.Yearly} {
		if _, err := planAtInterval(row, interval); err == nil {
			t.Fatalf("one-time plan accepted recurring interval %q", interval)
		}
	}
	view := sp.view()
	if view.Interval != string(types.OneTime) || view.Reload != nil || view.PriceAnnual != nil || view.AnnualTotal != 0 {
		t.Fatalf("one-time view = %+v, want no recurring price or reload", view)
	}
}
