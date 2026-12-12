package payment

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"sync"
	"testing"
	"time"

	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/payment/providers/paypal"
	"hanzo.ai/commerce/payment/providers/square"
	"hanzo.ai/commerce/payment/providers/stripe"
)

// seedAllPlatformCredentials populates platform deployment credentials across
// Stripe, Square, PayPal, and crypto processors to simulate a real production
// Hanzo Cloud process hosting both platform billing and multi-tenant merchants.
func seedAllPlatformCredentials(t *testing.T) {
	t.Helper()
	ensureDefaultProcessorPolicy(t)

	cleanupEnv := processor.EnvSeed{
		"STRIPE_SECRET_KEY":             "sk_live_PLATFORM_DO_NOT_LEAK",
		"STRIPE_PUBLISHABLE_KEY":        "pk_live_PLATFORM_DO_NOT_LEAK",
		"STRIPE_TEST_SECRET_KEY":        "sk_test_PLATFORM_DO_NOT_LEAK",
		"STRIPE_TEST_PUBLISHABLE_KEY":   "pk_test_PLATFORM_DO_NOT_LEAK",
		"STRIPE_WEBHOOK_SECRET":         "whsec_PLATFORM_STRIPE_LIVE",
		"SQUARE_ENVIRONMENT":            "production",
		"SQUARE_ACCESS_TOKEN":           "EAAA_PLATFORM_SQUARE_LIVE",
		"SQUARE_LOCATION_ID":            "LOC_PLATFORM_SQUARE_LIVE",
		"SQUARE_APPLICATION_ID":         "sq0idp-PLATFORM_LIVE",
		"SQUARE_SANDBOX_ACCESS_TOKEN":   "EAAA_PLATFORM_SQUARE_SANDBOX",
		"SQUARE_SANDBOX_LOCATION_ID":    "LOC_PLATFORM_SQUARE_SANDBOX",
		"SQUARE_SANDBOX_APPLICATION_ID": "sandbox-sq0idb-PLATFORM",
		"SQUARE_WEBHOOK_SIGNATURE_KEY":  "sqwh_PLATFORM_SECRET",
		"SQUARE_WEBHOOK_URL":            "https://pay.hanzo.ai/v1/commerce/webhooks/square",
		"PAYPAL_ENVIRONMENT":            "live",
		"PAYPAL_CLIENT_ID":              "pp_cid_PLATFORM_LIVE",
		"PAYPAL_CLIENT_SECRET":          "pp_sec_PLATFORM_LIVE",
		"PAYPAL_WEBHOOK_ID":             "WH-PLATFORM-LIVE",
		"PAYPAL_SANDBOX_CLIENT_ID":      "pp_cid_PLATFORM_SANDBOX",
		"PAYPAL_SANDBOX_CLIENT_SECRET":  "pp_sec_PLATFORM_SANDBOX",
		"PAYPAL_SANDBOX_WEBHOOK_ID":     "WH-PLATFORM-SANDBOX",
	}.Apply()
	t.Cleanup(cleanupEnv)

	// Also seed Stripe webhook secret directly on the policy account so platform
	// global webhook validation has an active secret.
	restoreStripe := processor.SetAccounts(processor.Stripe, []processor.Account{
		{
			ID:       "live",
			Settings: map[string]string{"publishableKey": "pk_live_PLATFORM_DO_NOT_LEAK"},
			Secrets:  map[string]string{"secretKey": "sk_live_PLATFORM_DO_NOT_LEAK", "webhook": "whsec_PLATFORM_STRIPE_LIVE"},
		},
		{
			ID:       "test",
			Settings: map[string]string{"publishableKey": "pk_test_PLATFORM_DO_NOT_LEAK"},
			Secrets:  map[string]string{"secretKey": "sk_test_PLATFORM_DO_NOT_LEAK", "webhook": "whsec_PLATFORM_STRIPE_TEST"},
		},
	})
	t.Cleanup(restoreStripe)
}

func TestMerchantProcessorsForOrg_NeverFallsBackToPlatformCredentials(t *testing.T) {
	seedAllPlatformCredentials(t)
	ctx := context.Background()

	allProviders := []processor.ProcessorType{
		processor.Stripe,
		processor.Square,
		processor.PayPal,
		processor.Adyen,
		processor.Braintree,
		processor.Recurly,
		processor.LemonSqueezy,
		processor.BitPay,
		processor.CoinbaseCommerce,
		processor.Kraken,
		processor.MoonPay,
		processor.OpenNode,
		processor.SolanaPay,
		processor.MPC,
	}

	for _, tc := range []struct {
		name string
		org  *organization.Organization
	}{
		{"nil-org", nil},
		{"unconfigured-sandbox-merchant", &organization.Organization{Name: "carbon", Live: false}},
		{"unconfigured-live-merchant", &organization.Organization{Name: "carbon", Live: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if k := OwnStripeKeys(tc.org); k.SecretKey != "" || k.PublishableKey != "" {
				t.Fatalf("OwnStripeKeys leaked platform credentials: %+v", k)
			}
			if StripeOwned(tc.org) {
				t.Fatal("StripeOwned must be false for unconfigured merchant")
			}
			if tok, loc, app, whk, whu := OwnSquareCredentials(tc.org); tok != "" || loc != "" || app != "" || whk != "" || whu != "" {
				t.Fatalf("OwnSquareCredentials leaked platform credentials: tok=%q loc=%q app=%q whk=%q whu=%q", tok, loc, app, whk, whu)
			}
			if cid, csec, whid := OwnPayPalCredentials(tc.org); cid != "" || csec != "" || whid != "" {
				t.Fatalf("OwnPayPalCredentials leaked platform credentials: cid=%q csec=%q whid=%q", cid, csec, whid)
			}

			reg := MerchantProcessorsForOrg(tc.org)
			if avail := reg.Available(ctx); len(avail) != 0 {
				t.Fatalf("expected 0 available merchant processors, got %d", len(avail))
			}
			for _, pt := range allProviders {
				if p, err := reg.Get(pt); err == nil && p != nil {
					t.Fatalf("provider %s MUST NOT be registered for unconfigured merchant", pt)
				}
			}
		})
	}
}

func TestMerchantProcessorsForOrg_ModeMismatchFailsClosed(t *testing.T) {
	seedAllPlatformCredentials(t)

	// Merchant with ONLY sandbox/test credentials running in LIVE mode must fail closed.
	liveOrgWithTestCreds := &organization.Organization{Name: "carbon", Live: true}
	liveOrgWithTestCreds.Stripe.Test.AccessToken = "sk_test_CARBON_ONLY"
	liveOrgWithTestCreds.Stripe.Test.PublishableKey = "pk_test_CARBON_ONLY"
	liveOrgWithTestCreds.Stripe.Live.AccessToken = "sk_test_MISFILED_IN_LIVE"
	liveOrgWithTestCreds.Square.Sandbox.AccessToken = "EAAA_CARBON_SBX"
	liveOrgWithTestCreds.Square.Sandbox.LocationId = "LOC_CARBON_SBX"
	liveOrgWithTestCreds.Paypal.Test.ClientId = "pp_cid_CARBON_SBX"
	liveOrgWithTestCreds.Paypal.Test.ClientSecret = "pp_sec_CARBON_SBX"

	if organization.Ceiling == organization.Live {
		reg := MerchantProcessorsForOrg(liveOrgWithTestCreds)
		for _, pt := range []processor.ProcessorType{processor.Stripe, processor.Square, processor.PayPal} {
			if _, err := reg.Get(pt); err == nil {
				t.Fatalf("live merchant with only test/sandbox %s credentials must fail closed", pt)
			}
		}
	}

	// Merchant with ONLY live credentials running in TEST/SANDBOX mode must fail closed.
	testOrgWithLiveCreds := &organization.Organization{Name: "carbon", Live: false}
	testOrgWithLiveCreds.Stripe.Live.AccessToken = "sk_live_CARBON_ONLY"
	testOrgWithLiveCreds.Stripe.Live.PublishableKey = "pk_live_CARBON_ONLY"
	testOrgWithLiveCreds.Stripe.Test.AccessToken = "sk_live_MISFILED_IN_TEST"
	testOrgWithLiveCreds.Square.Production.AccessToken = "EAAA_CARBON_PROD"
	testOrgWithLiveCreds.Square.Production.LocationId = "LOC_CARBON_PROD"
	testOrgWithLiveCreds.Paypal.Live.ClientId = "pp_cid_CARBON_LIVE"
	testOrgWithLiveCreds.Paypal.Live.ClientSecret = "pp_sec_CARBON_LIVE"

	reg := MerchantProcessorsForOrg(testOrgWithLiveCreds)
	for _, pt := range []processor.ProcessorType{processor.Stripe, processor.Square, processor.PayPal} {
		if _, err := reg.Get(pt); err == nil {
			t.Fatalf("sandbox merchant with only live %s credentials must fail closed", pt)
		}
	}
}

func TestMerchantProcessorsForOrg_WebhookAndCrossTenantIsolationUnderRace(t *testing.T) {
	seedAllPlatformCredentials(t)
	ctx := context.Background()

	orgA := &organization.Organization{Name: "org-a", Live: false}
	orgA.Stripe.Test.AccessToken = "sk_test_ORG_A"
	orgA.Stripe.Test.PublishableKey = "pk_test_ORG_A"
	orgA.Stripe.Test.WebhookSecret = "whsec_ORG_A_ONLY"
	orgA.Square.Sandbox.AccessToken = "EAAA_ORG_A_SBX"
	orgA.Square.Sandbox.LocationId = "LOC_ORG_A_SBX"
	orgA.Square.WebhookSignatureKey = "sqwh_ORG_A_ONLY"
	orgA.Square.WebhookURL = "https://org-a.example/webhooks/square"
	orgA.Paypal.Test.ClientId = "pp_cid_ORG_A"
	orgA.Paypal.Test.ClientSecret = "pp_sec_ORG_A"
	orgA.Paypal.Test.WebhookId = "WH-ORG-A"

	// Org B has Stripe/Square keys but NO webhook secrets of its own — must NEVER
	// validate webhooks signed with platform or Org A secrets.
	orgB := &organization.Organization{Name: "org-b", Live: false}
	orgB.Stripe.Test.AccessToken = "sk_test_ORG_B"
	orgB.Stripe.Test.PublishableKey = "pk_test_ORG_B"
	orgB.Square.Sandbox.AccessToken = "EAAA_ORG_B_SBX"
	orgB.Square.Sandbox.LocationId = "LOC_ORG_B_SBX"
	orgB.Paypal.Test.ClientId = "pp_cid_ORG_B"
	orgB.Paypal.Test.ClientSecret = "pp_sec_ORG_B"

	orgC := &organization.Organization{Name: "org-c", Live: false}

	// Sign Stripe payload with platform secret and Org A secret.
	stripePayload := []byte(`{"id":"evt_1","type":"payment_intent.succeeded","livemode":false,"data":{"object":{"id":"pi_1"}}}`)
	signStripe := func(secret string) string {
		ts := fmt.Sprintf("%d", time.Now().Unix())
		m := hmac.New(sha256.New, []byte(secret))
		m.Write([]byte(ts + "." + string(stripePayload)))
		return "t=" + ts + ",v1=" + hex.EncodeToString(m.Sum(nil))
	}

	// Sign Square payload with platform secret and Org A secret.
	squarePayload := []byte(`{"event_id":"sq_evt_1","type":"payment.completed","data":{"object":{}}}`)
	signSquare := func(secret, notifURL string) string {
		m := hmac.New(sha256.New, []byte(secret))
		m.Write([]byte(notifURL))
		m.Write(squarePayload)
		return base64.StdEncoding.EncodeToString(m.Sum(nil))
	}

	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()

			regA := MerchantProcessorsForOrg(orgA)
			regB := MerchantProcessorsForOrg(orgB)
			regC := MerchantProcessorsForOrg(orgC)

			// Org C has zero processors.
			if len(regC.Available(ctx)) != 0 {
				t.Errorf("org-c leaked processors: %d", len(regC.Available(ctx)))
				return
			}

			// Org A's Stripe accepts Org A signature and rejects platform signature.
			pA, err := regA.Get(processor.Stripe)
			if err != nil {
				t.Errorf("org-a stripe missing: %v", err)
				return
			}
			spA := pA.(*stripe.Provider)
			if _, err := spA.ValidateWebhook(ctx, stripePayload, signStripe("whsec_ORG_A_ONLY")); err != nil {
				t.Errorf("org-a stripe valid sig failed: %v", err)
			}
			if _, err := spA.ValidateWebhook(ctx, stripePayload, signStripe("whsec_PLATFORM_STRIPE_TEST")); err == nil {
				t.Errorf("org-a stripe accepted platform webhook signature")
			}

			// Org B's Stripe (no webhook secret) rejects BOTH platform and Org A signatures.
			pB, err := regB.Get(processor.Stripe)
			if err != nil {
				t.Errorf("org-b stripe missing: %v", err)
				return
			}
			spB := pB.(*stripe.Provider)
			if _, err := spB.ValidateWebhook(ctx, stripePayload, signStripe("whsec_PLATFORM_STRIPE_TEST")); err == nil {
				t.Errorf("org-b stripe accepted platform webhook signature")
			}
			if _, err := spB.ValidateWebhook(ctx, stripePayload, signStripe("whsec_ORG_A_ONLY")); err == nil {
				t.Errorf("org-b stripe accepted org-a webhook signature")
			}

			// Org A's Square has Org A location & webhook; Org B's Square has Org B location & rejects platform webhook.
			sqPA, err := regA.Get(processor.Square)
			if err != nil {
				t.Errorf("org-a square missing: %v", err)
				return
			}
			sqA := sqPA.(*square.Provider)
			if sqA.LocationID() != "LOC_ORG_A_SBX" {
				t.Errorf("org-a square location=%q want LOC_ORG_A_SBX", sqA.LocationID())
			}
			if _, err := sqA.ValidateWebhook(ctx, squarePayload, signSquare("sqwh_ORG_A_ONLY", "https://org-a.example/webhooks/square")); err != nil {
				t.Errorf("org-a square valid sig failed: %v", err)
			}
			if _, err := sqA.ValidateWebhook(ctx, squarePayload, signSquare("sqwh_PLATFORM_SECRET", "https://pay.hanzo.ai/v1/commerce/webhooks/square")); err == nil {
				t.Errorf("org-a square accepted platform webhook signature")
			}

			sqPB, err := regB.Get(processor.Square)
			if err != nil {
				t.Errorf("org-b square missing: %v", err)
				return
			}
			sqB := sqPB.(*square.Provider)
			if sqB.LocationID() != "LOC_ORG_B_SBX" {
				t.Errorf("org-b square location=%q want LOC_ORG_B_SBX", sqB.LocationID())
			}
			if sqB.ReceivesWebhooks() {
				t.Errorf("org-b square borrowed platform webhook key/URL")
			}
			if _, err := sqB.ValidateWebhook(ctx, squarePayload, signSquare("sqwh_PLATFORM_SECRET", "https://pay.hanzo.ai/v1/commerce/webhooks/square")); err == nil {
				t.Errorf("org-b square accepted platform webhook signature")
			}

			// Org B's PayPal has no webhook ID — must NOT borrow platform PayPal webhook ID.
			ppPB, err := regB.Get(processor.PayPal)
			if err != nil {
				t.Errorf("org-b paypal missing: %v", err)
				return
			}
			ppB := ppPB.(*paypal.Provider)
			if ppB.ReceivesWebhooks() {
				t.Errorf("org-b paypal borrowed platform webhook id")
			}
			if _, err := ppB.ValidateWebhook(ctx, []byte(`{"id":"WH-1"}`), `{}`); err == nil {
				t.Errorf("org-b paypal without webhook id validated webhook")
			}
		}()
	}
	wg.Wait()
}
