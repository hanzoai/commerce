package checkout

import (
	"context"
	"errors"
	"testing"

	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment/processor"
	tsquare "hanzo.ai/commerce/thirdparty/square"
	"hanzo.ai/money"
)

// TestCheckoutProviders_NeverFallBackToPlatformCredentials verifies that
// hosted checkout and its Square processor fail closed when the merchant org has
// no credentials of its own, even when all platform env vars are set.
func TestCheckoutProviders_NeverFallBackToPlatformCredentials(t *testing.T) {
	t.Cleanup(processor.EnvSeed{
		"SQUARE_ENVIRONMENT":           "production",
		"SQUARE_ACCESS_TOKEN":          "EAAA_PLATFORM_PROD",
		"SQUARE_LOCATION_ID":           "LOC_PLATFORM_PROD",
		"SQUARE_SANDBOX_ACCESS_TOKEN":  "EAAA_PLATFORM_SBX",
		"SQUARE_SANDBOX_LOCATION_ID":   "LOC_PLATFORM_SBX",
		"PAYPAL_ENVIRONMENT":           "live",
		"PAYPAL_CLIENT_ID":             "pp_cid_PLATFORM_LIVE",
		"PAYPAL_CLIENT_SECRET":         "pp_sec_PLATFORM_LIVE",
		"PAYPAL_SANDBOX_CLIENT_ID":     "pp_cid_PLATFORM_SBX",
		"PAYPAL_SANDBOX_CLIENT_SECRET": "pp_sec_PLATFORM_SBX",
		"STRIPE_SECRET_KEY":            "sk_live_PLATFORM",
		"STRIPE_TEST_SECRET_KEY":       "sk_test_PLATFORM",
	}.Apply())

	unconfiguredSandbox := &organization.Organization{Name: "merchant-sandbox", Live: false}
	unconfiguredLive := &organization.Organization{Name: "merchant-live", Live: true}

	// 1. Hosted checkout Square sessions: fail closed in BOTH sandbox and live modes.
	for _, org := range []*organization.Organization{nil, unconfiguredSandbox, unconfiguredLive} {
		if _, loc, err := squareCheckoutClientForOrg(org); err == nil {
			t.Fatalf("squareCheckoutClientForOrg(%v) succeeded with platform location %q", org, loc)
		}
		reg := checkoutProcessors(org)
		if p, err := reg.Get(processor.Square); err == nil && p != nil {
			t.Fatalf("checkoutProcessors(%v) leaked platform Square processor", org)
		}
	}

	// 2. thirdparty/square unconfigured processor fails closed cleanly on every money verb.
	unconfSq := tsquare.NewProcessor(tsquare.Config{})
	req := processor.PaymentRequest{Amount: 1000, Currency: currency.USD, Token: "cnon:card-nonce-ok"}
	if _, err := unconfSq.Charge(context.Background(), req); !errors.Is(err, processor.ErrProcessorNotAvailable) {
		t.Fatalf("unconfigured Square Charge err=%v want ErrProcessorUnavailable", err)
	}
	if _, err := unconfSq.Authorize(context.Background(), req); !errors.Is(err, processor.ErrProcessorNotAvailable) {
		t.Fatalf("unconfigured Square Authorize err=%v want ErrProcessorUnavailable", err)
	}
	if _, err := unconfSq.Capture(context.Background(), "pay_1", money.FromMinor(1000, currency.USD.Money())); !errors.Is(err, processor.ErrProcessorNotAvailable) {
		t.Fatalf("unconfigured Square Capture err=%v want ErrProcessorUnavailable", err)
	}
	if _, err := unconfSq.Refund(context.Background(), processor.RefundRequest{TransactionID: "pay_1"}); !errors.Is(err, processor.ErrProcessorNotAvailable) {
		t.Fatalf("unconfigured Square Refund err=%v want ErrProcessorUnavailable", err)
	}

}
