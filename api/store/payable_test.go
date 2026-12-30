package store

import (
	"context"
	"strings"
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/page"
	"hanzo.ai/commerce/payment/processor"
	stripeprovider "hanzo.ai/commerce/payment/providers/stripe"
	"hanzo.ai/commerce/secrets"
)

func publishRequiredPages(t *testing.T, ctx context.Context, org *organization.Organization) {
	t.Helper()
	for _, handle := range requiredPages {
		p := page.New(datastore.NewNamespaced(org.Namespaced(ctx)))
		p.Handle, p.Title, p.Body, p.Published = handle, handle, strings.Repeat("A written page. ", 10), true
		if err := p.Create(); err != nil {
			t.Fatalf("publish %s: %v", handle, err)
		}
	}
}

// No store is paid before the pages its buyer accepts are published.
func TestNoPaymentWithoutPublishedTermsAndPrivacy(t *testing.T) {
	env := setupCartTestEnv(t)
	env.carbon.NativeCheckout = "test"
	sandboxKeys(t, env.carbon)
	offered := func() int {
		got, err := StorefrontPaymentProviders(env.ctx, env.carbon)
		if err != nil {
			t.Fatal(err)
		}
		return len(got)
	}
	if offered() == 0 {
		t.Fatal("a published store with keys offers no way to pay")
	}
	var all []*page.Page
	db := datastore.NewNamespaced(env.carbon.Namespaced(env.ctx))
	if _, err := page.Query(db).GetAll(&all); err != nil || len(all) == 0 {
		t.Fatalf("pages: %d %v", len(all), err)
	}
	terms := page.New(db)
	if err := terms.GetById(all[0].Id()); err != nil {
		t.Fatal(err)
	}
	terms.Published = false
	if err := terms.Update(); err != nil {
		t.Fatal(err)
	}
	if n := offered(); n != 0 {
		t.Fatalf("%d ways to pay with %s unpublished", n, terms.Handle)
	}
}

func TestNoPaymentWithoutAWebhookSecret(t *testing.T) {
	env := setupCartTestEnv(t)
	env.carbon.NativeCheckout = "test"
	sandboxKeys(t, env.carbon)
	secrets.Set(kmsFake{})
	got, err := StorefrontPaymentProviders(env.ctx, env.carbon)
	if err != nil || len(got) != 0 {
		t.Fatalf("providers without a webhook secret: %+v %v", got, err)
	}
}

func webhookSecrets(orgs ...string) kmsFake {
	vals := kmsFake{}
	for _, org := range orgs {
		for _, mode := range []string{"TEST", "LIVE"} {
			vals["orgs/"+org+"/stripe/STRIPE_"+mode+"_WEBHOOK_SECRET"] = testHook
		}
	}
	return vals
}

// A published page with nothing in it is not the terms.
func TestNoPaymentOnAnEmptyTermsPage(t *testing.T) {
	env := setupCartTestEnv(t)
	env.carbon.NativeCheckout = "test"
	sandboxKeys(t, env.carbon)
	db := datastore.NewNamespaced(env.carbon.Namespaced(env.ctx))
	var all []*page.Page
	if _, err := page.Query(db).GetAll(&all); err != nil {
		t.Fatal(err)
	}
	for _, found := range all {
		p := page.New(db)
		if err := p.GetById(found.Id()); err != nil {
			t.Fatal(err)
		}
		p.Body = "  "
		if err := p.Update(); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := StorefrontPaymentProviders(env.ctx, env.carbon); err != nil || len(got) != 0 {
		t.Fatalf("providers over empty pages: %+v %v", got, err)
	}
}

// fakeStripe is the suite's provider double, installed for one test.
func fakeStripe(t *testing.T) {
	t.Helper()
	pay, prev := newFakePay(), PaymentsFor
	PaymentsFor = func(context.Context, *organization.Organization) (Payments, error) { return pay, nil }
	t.Cleanup(func() { PaymentsFor = prev })
	t.Cleanup(setStripeCreateHook(func(_ context.Context, _ *organization.Organization, _ stripeprovider.Credentials, in processor.LocalIntent) (*processor.LocalIntentOut, error) {
		return &processor.LocalIntentOut{ID: "pi_" + in.Metadata["cart_id"].(string), ClientSecret: "secret"}, nil
	}))
}
