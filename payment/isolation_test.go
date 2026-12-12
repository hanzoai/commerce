package payment

import (
	"testing"

	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/payment/processor"
)

// A merchant never resolves the deployment's credential for Stripe, Square or PayPal:
// not for charging, not for its public config, not through the processor registry. The
// platform reaches them only by name (Platform*), and a merchant only by naming the
// service in PlatformServices.
func TestMerchantNeverResolvesThePlatformsCredentials(t *testing.T) {
	ensureDefaultProcessorPolicy(t)
	t.Cleanup(processor.EnvSeed{
		"STRIPE_SECRET_KEY": "sk_live_DEPLOY", "STRIPE_PUBLISHABLE_KEY": "pk_live_DEPLOY",
		"STRIPE_TEST_SECRET_KEY": "sk_test_DEPLOY", "STRIPE_TEST_PUBLISHABLE_KEY": "pk_test_DEPLOY",
		"SQUARE_ACCESS_TOKEN": "EAAA-prod", "SQUARE_LOCATION_ID": "PRODLOC", "SQUARE_APPLICATION_ID": "sq0idp-PROD",
		"SQUARE_SANDBOX_ACCESS_TOKEN": "EAAA-sbx", "SQUARE_SANDBOX_LOCATION_ID": "SBXLOC", "SQUARE_SANDBOX_APPLICATION_ID": "sq0idb-SBX",
		"PAYPAL_CLIENT_ID": "pp-prod", "PAYPAL_CLIENT_SECRET": "pp-prod-secret",
		"PAYPAL_SANDBOX_CLIENT_ID": "pp-sbx", "PAYPAL_SANDBOX_CLIENT_SECRET": "pp-sbx-secret",
	}.Apply())

	for _, live := range []bool{false, true} {
		merchant := &organization.Organization{Name: "carbon", Live: live}
		if k := StripeKeys(merchant); k.SecretKey != "" || k.PublishableKey != "" {
			t.Fatalf("live=%v: merchant resolved the platform's Stripe keys: %+v", live, k)
		}
		if StripePublicConfig(merchant).PublishableKey != "" {
			t.Fatalf("live=%v: merchant was shown the platform's publishable key", live)
		}
		if sq := SquarePublicConfig(merchant); sq.ApplicationID != "" || sq.LocationID != "" {
			t.Fatalf("live=%v: merchant resolved the platform's Square: %+v", live, sq)
		}
		if PayPalPublicConfig(merchant).ClientID != "" {
			t.Fatalf("live=%v: merchant resolved the platform's PayPal", live)
		}
		reg := ProcessorsForOrg(merchant)
		for _, ty := range []processor.ProcessorType{processor.Stripe, processor.Square, processor.PayPal} {
			if _, err := reg.Registered(ty); err == nil {
				t.Fatalf("live=%v: merchant registry holds %s from the platform's account", live, ty)
			}
		}

		// Platform billing names itself and gets the platform's accounts.
		if PlatformStripeKeys(merchant).SecretKey == "" || PlatformSquarePublicConfig(merchant).ApplicationID == "" ||
			PlatformPayPalPublicConfig(merchant).ClientID == "" {
			t.Fatalf("live=%v: platform billing lost the platform's accounts", live)
		}
		preg := PlatformProcessors(merchant)
		for _, ty := range []processor.ProcessorType{processor.Stripe, processor.Square, processor.PayPal} {
			if _, err := preg.Registered(ty); err != nil {
				t.Fatalf("live=%v: platform registry lacks %s: %v", live, ty, err)
			}
		}

		// A merchant that names a service is authorized for that service only.
		granted := &organization.Organization{Name: "carbon", Live: live, PlatformServices: []string{"stripe"}}
		if StripeKeys(granted).SecretKey == "" {
			t.Fatalf("live=%v: an authorized org does not get the service it names", live)
		}
		if SquarePublicConfig(granted).ApplicationID != "" || PayPalPublicConfig(granted).ClientID != "" {
			t.Fatalf("live=%v: naming stripe opened square or paypal", live)
		}
	}

	// An org with nothing of its own holds no processor at all, for any provider.
	for _, live := range []bool{false, true} {
		if got := ProcessorsForOrg(&organization.Organization{Name: "carbon", Live: live}).RegisteredProcessors(); len(got) != 0 {
			t.Fatalf("live=%v: a blank merchant holds %d processors", live, len(got))
		}
	}
}
