package store

import (
	"context"
	"testing"

	"hanzo.ai/commerce/models/organization"
)

// sandboxKeys gives an org its own Stripe test keys, so it has a way to pay.
func sandboxKeys(t *testing.T, org *organization.Organization) {
	t.Helper()
	org.Stripe.Test.AccessToken = "sk_test_guard_fake_1234567890"
	org.Stripe.Test.PublishableKey = "pk_test_guard_fake_1234567890"
	if err := org.Update(); err != nil {
		t.Fatalf("set stripe test keys: %v", err)
	}
}

// A store that cannot complete a checkout, or has no keys of its own, offers no
// way to pay: otherwise "Place order" makes an order nobody paid for.
func TestNoWayToPayWithoutAConfiguredProvider(t *testing.T) {
	env := setupCartTestEnv(t)
	for _, mode := range []string{"", "test", "live"} {
		env.carbon.NativeCheckout = mode
		got, err := StorefrontPaymentProviders(context.Background(), env.carbon)
		if err != nil || len(got) != 0 {
			t.Fatalf("mode %q without keys: providers %+v, err %v", mode, got, err)
		}
	}

	env.carbon.NativeCheckout = ""
	sandboxKeys(t, env.carbon)
	got, err := StorefrontPaymentProviders(context.Background(), env.carbon)
	if err != nil || len(got) != 0 {
		t.Fatalf("checkout off with keys: providers %+v, err %v", got, err)
	}
}
