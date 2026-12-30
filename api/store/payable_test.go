package store

import (
	"context"
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/page"
	"hanzo.ai/commerce/secrets"
)

func publishRequiredPages(t *testing.T, ctx context.Context, org *organization.Organization) {
	t.Helper()
	for _, handle := range requiredPages {
		p := page.New(datastore.NewNamespaced(org.Namespaced(ctx)))
		p.Handle, p.Title, p.Body, p.Published = handle, handle, "text", true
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
