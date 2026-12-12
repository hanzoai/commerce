package checkout

import (
	"testing"

	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/payment/processor"
)

// TestOrgResolver_NonDefaultBrandNeverBorrowsPlatformProcessors proves that
// when platform Stripe, Square, and PayPal credentials are configured in the
// deployment, a non-default merchant brand without its own credentials NEVER
// receives platform Stripe, Square, OR PayPal in its resolved Org or processor
// registry.
func TestOrgResolver_NonDefaultBrandNeverBorrowsPlatformProcessors(t *testing.T) {
	t.Cleanup(processor.SetChargePolicy(func() map[processor.ProcessorType]bool { return processor.ChargeNames("*") }))
	t.Cleanup(processor.EnvSeed{
		"STRIPE_SECRET_KEY":             "sk_live_PLATFORM",
		"STRIPE_PUBLISHABLE_KEY":        "pk_live_PLATFORM",
		"STRIPE_TEST_SECRET_KEY":        "sk_test_PLATFORM",
		"STRIPE_TEST_PUBLISHABLE_KEY":   "pk_test_PLATFORM",
		"SQUARE_ENVIRONMENT":            "production",
		"SQUARE_ACCESS_TOKEN":           "EAAA_PLATFORM_PROD",
		"SQUARE_LOCATION_ID":            "LOC_PLATFORM_PROD",
		"SQUARE_APPLICATION_ID":         "sq0idp-PLATFORM",
		"SQUARE_SANDBOX_ACCESS_TOKEN":   "EAAA_PLATFORM_SBX",
		"SQUARE_SANDBOX_LOCATION_ID":    "LOC_PLATFORM_SBX",
		"SQUARE_SANDBOX_APPLICATION_ID": "sandbox-sq0idb-PLATFORM",
		"PAYPAL_ENVIRONMENT":            "live",
		"PAYPAL_CLIENT_ID":              "pp_cid_PLATFORM_LIVE",
		"PAYPAL_CLIENT_SECRET":          "pp_sec_PLATFORM_LIVE",
		"PAYPAL_SANDBOX_CLIENT_ID":      "pp_cid_PLATFORM_SBX",
		"PAYPAL_SANDBOX_CLIENT_SECRET":  "pp_sec_PLATFORM_SBX",
	}.Apply())

	r := NewOrgResolver(func(slug string) (*organization.Organization, bool) {
		return &organization.Organization{Name: slug, Live: false}, true
	})

	// Lux is a non-default brand when default brand is hanzo.
	org, err := r.Resolve("pay.lux.network")
	if err != nil {
		t.Fatalf("Resolve(pay.lux.network): %v", err)
	}
	if org.Square.ApplicationID != "" || org.Square.LocationID != "" {
		t.Fatalf("non-default brand leaked platform Square config: %+v", org.Square)
	}
	if org.Stripe.PublishableKey != "" {
		t.Fatalf("non-default brand leaked platform Stripe config: %+v", org.Stripe)
	}
	if org.PayPal.ClientID != "" {
		t.Fatalf("non-default brand leaked platform PayPal config: %+v", org.PayPal)
	}
	for _, pt := range []processor.ProcessorType{processor.Stripe, processor.Square, processor.PayPal} {
		if p, err := org.reg.Get(pt); err == nil && p != nil {
			t.Fatalf("non-default brand Org.reg leaked platform %s processor", pt)
		}
	}
}
