// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package billing

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/billing/tier"
	"hanzo.ai/commerce/datastore"
	dbpkg "hanzo.ai/commerce/db"
	"hanzo.ai/commerce/models/billinginvoice"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/subscription"
	types "hanzo.ai/commerce/types"
	"hanzo.ai/commerce/util/test/ae"
)

// invoiceAct is one invoice endpoint as an org owner calls it.
func invoiceAct(t *testing.T, org *organization.Organization, ctx ae.Context, h zip.Handler, pattern, path, body string) map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	r := driveSeeded(func(c *zip.Ctx) {
		c.Locals("organization", org)
		c.SetContext(ctx)
		c1OrgAdmin(c)
	}, pattern, req, h)
	out := bodyOf(r)
	if r.StatusCode >= 300 {
		t.Fatalf("%s: status %d %s", path, r.StatusCode, out)
	}
	v := map[string]any{}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// payNothing is an owner raising an invoice against their subscription,
// discounting it to zero and "paying" it.
func payNothing(t *testing.T, org *organization.Organization, ctx ae.Context, s *subscription.Subscription) {
	t.Helper()
	made := invoiceAct(t, org, ctx, CreateInvoice, "/v1/billing/invoices", "/v1/billing/invoices",
		fmt.Sprintf(`{"userId":%q,"subscriptionId":%q,"lineItems":[{"description":"x","amount":1000}]}`, s.UserId, s.Id()))
	id, _ := made["id"].(string)
	base := "/v1/billing/invoices/" + id
	invoiceAct(t, org, ctx, ApplyInvoiceDiscount, "/v1/billing/invoices/:id/apply-discount", base+"/apply-discount", `{"discountAmount":1000}`)
	invoiceAct(t, org, ctx, FinalizeInvoice, "/v1/billing/invoices/:id/finalize", base+"/finalize", `{}`)
	invoiceAct(t, org, ctx, PayInvoice, "/v1/billing/invoices/:id/pay", base+"/pay", `{}`)
	inv := billinginvoice.New(datastore.New(org.Namespaced(ctx)))
	if err := inv.GetById(id); err != nil || inv.Status != billinginvoice.Paid || inv.AmountPaid != 0 {
		t.Fatalf("the owner's invoice: %v %s paid %d", err, inv.Status, inv.AmountPaid)
	}
}

// lifetime is a one-time plan with its sale's invoice of cents.
func lifetime(t *testing.T, db *datastore.Datastore, user string, cents int64) (*subscription.Subscription, *billinginvoice.BillingInvoice) {
	t.Helper()
	s := subscription.New(db)
	s.UserId, s.Status, s.ProviderType = user, subscription.Active, "square"
	s.PlanId, s.Plan.Slug, s.Plan.Interval = "max", "max", types.OneTime
	if err := s.Create(); err != nil {
		t.Fatal(err)
	}
	inv := billinginvoice.New(db)
	inv.UserId, inv.SubscriptionId, inv.Status = user, s.Id(), billinginvoice.Paid
	inv.Subtotal, inv.AmountDue, inv.AmountPaid = cents, cents, cents
	if err := inv.Create(); err != nil {
		t.Fatal(err)
	}
	return s, inv
}

// An owner cannot restore a refunded plan, or open an unpaid one, with an
// invoice of their own that asks for nothing.
func TestAnOwnersZeroInvoiceRestoresNothing(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	org := moneyOrg("acme")
	db := datastore.New(org.Namespaced(ctx))

	s, sale := lifetime(t, db, "acme/refunded", 100000)
	reads(t, db, "acme/refunded", tier.Pro)
	sale.Refund("rf_1", 100000)
	if err := sale.Update(); err != nil {
		t.Fatal(err)
	}
	reads(t, db, "acme/refunded", tier.Free)
	payNothing(t, org, ctx, s)
	reads(t, db, "acme/refunded", tier.Free)

	never := subscription.New(db)
	never.UserId, never.Status, never.ProviderType = "acme/never", subscription.Active, "internal"
	never.PlanId, never.Plan.Slug, never.Plan.Interval = "max", "max", types.OneTime
	if err := never.Create(); err != nil {
		t.Fatal(err)
	}
	payNothing(t, org, ctx, never)
	reads(t, db, "acme/never", tier.Free)

	// A refunded plan stays refunded when a later invoice takes money too.
	later, laterSale := lifetime(t, db, "acme/later", 100000)
	laterSale.Refund("rf_2", 100000)
	if err := laterSale.Update(); err != nil {
		t.Fatal(err)
	}
	one := billinginvoice.New(db)
	one.UserId, one.SubscriptionId, one.Status = later.UserId, later.Id(), billinginvoice.Paid
	one.Subtotal, one.AmountDue, one.AmountPaid = 1, 1, 1
	if err := one.Create(); err != nil {
		t.Fatal(err)
	}
	reads(t, db, "acme/later", tier.Free)
}

// seatsReading is how many of members read the team's plan.
func seatsReading(t *testing.T, db *datastore.Datastore, members []string) []string {
	t.Helper()
	var out []string
	for _, m := range members {
		if must(deriveTier(db, m, false)) == tier.Pro {
			out = append(out, m)
		}
	}
	return out
}

func TestSeatsNeverExceedTheSeatsPaidFor(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	org := moneyOrg("cap")
	db := datastore.New(org.Namespaced(ctx))

	w := invokeSub(org, ctx, c1MintPrincipal, CreateBillingSubscription,
		`{"userId":"cap/owner","planId":"team","quantity":2}`)
	if w.StatusCode != http.StatusCreated {
		t.Fatalf("create: %d %s", w.StatusCode, bodyOf(w))
	}
	var made map[string]any
	if err := json.Unmarshal([]byte(bodyOf(w)), &made); err != nil {
		t.Fatal(err)
	}
	id, _ := made["id"].(string)
	s := subscription.New(db)
	if err := s.GetById(id); err != nil {
		t.Fatal(err)
	}
	inv := attachPaidInvoice(t, db, s, 5000, "square", "pay_cap")
	inv.LineItems[0].Quantity = 2
	if err := inv.Update(); err != nil {
		t.Fatal(err)
	}

	var all []string
	patch := func(members ...string) {
		body, _ := json.Marshal(map[string]any{"members": append([]string{}, members...)})
		if r := invokeSubPatch(org, ctx, c1MintPrincipal, id, string(body)); r.StatusCode != http.StatusOK {
			t.Fatalf("patch %v: %d %s", members, r.StatusCode, bodyOf(r))
		}
	}
	for i := range 6 {
		a, b := fmt.Sprintf("cap/a%d", i), fmt.Sprintf("cap/b%d", i)
		all = append(all, a, b)
		patch(a, b)
	}
	if got := seatsReading(t, db, all); fmt.Sprint(got) != "[cap/a5 cap/b5]" {
		t.Errorf("after six updates of two, the seats reading Pro are %v", got)
	}
	patch("cap/a5")
	if got := seatsReading(t, db, all); fmt.Sprint(got) != "[cap/a5]" {
		t.Errorf("a member dropped from the list keeps the tier: %v", got)
	}
	patch()
	if got := seatsReading(t, db, all); len(got) != 0 {
		t.Errorf("an empty team still has %v", got)
	}

	// Rows left over from before the list replaced are capped when read.
	for _, m := range []string{"cap/c", "cap/d", "cap/e"} {
		row := subscription.New(db)
		row.UserId, row.Status, row.ProviderType = m, subscription.Active, "bundle"
		row.PlanId, row.Plan.Slug = "team", "team"
		row.Metadata = map[string]interface{}{"bundleParent": id}
		if err := row.Create(); err != nil {
			t.Fatal(err)
		}
	}
	if got := seatsReading(t, db, []string{"cap/c", "cap/d", "cap/e"}); len(got) != 2 {
		t.Errorf("three rows on two seats read Pro: %v", got)
	}
}

// Only commerce's own spelling is a seat, and no spelling of a provider commerce
// writes is a merchant's to name.
func TestOnlyCommercesRowsAreSeats(t *testing.T) {
	for _, p := range []string{"bundle", "Bundle", " BUNDLE ", "Manual_Gift", "TRIAL"} {
		if !Reserved(p) {
			t.Errorf("a merchant may name the provider %q", p)
		}
	}
	ctx := ae.NewContext()
	defer ctx.Close()
	db := datastore.New(moneyOrg("spelled").Namespaced(ctx))
	parent := team(t, db, "spelled/owner", billinginvoice.Paid, "spelled/a")
	row := subscription.New(db)
	row.UserId, row.Status, row.ProviderType = "spelled/b", subscription.Active, "Bundle"
	row.PlanId, row.Plan.Slug = "team", "team"
	row.Metadata = map[string]interface{}{"bundleParent": parent.Id()}
	if err := row.Create(); err != nil {
		t.Fatal(err)
	}
	reads(t, db, "spelled/b", tier.Free)
}

// A sale that cannot see what the subject already pays for takes no money.
func TestASaleIsRefusedWhenSubscriptionsCannotBeRead(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	org := moneyOrg("subs-unread")
	m := squareMock("cust_su", "ccof_su", "sqpay_su")
	withFakeSquare(t, m)
	up := datastore.New(ctx).DB()
	datastore.SetDefaultDB(subscriptionsDown{up})
	defer datastore.SetDefaultDB(up)
	_, err := subscribe(ctx, org, SubscribeIn{Subject: "subs-unread", SourceID: "cnon:ok", PlanID: "go"})
	if !IsSaleUnavailable(err) || m.chargeCalls != 0 {
		t.Fatalf("answered %v with %d charges, want unavailable and none", err, m.chargeCalls)
	}
}

// subscriptionsDown is the store with its subscription queries failing.
type subscriptionsDown struct{ dbpkg.DB }

func (d subscriptionsDown) Query(kind string) dbpkg.Query {
	if kind == "subscription" {
		return downQuery{d.DB.Query(kind)}
	}
	return d.DB.Query(kind)
}
