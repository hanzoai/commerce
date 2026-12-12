package checkout

import (
	"context"
	"errors"
	"testing"

	"hanzo.ai/commerce/api/checkout/authorizenet"
	"hanzo.ai/commerce/api/checkout/paypal"
	"hanzo.ai/commerce/api/checkout/square"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/payment/processor"
	tpaypal "hanzo.ai/commerce/thirdparty/paypal"
	tsquare "hanzo.ai/commerce/thirdparty/square"
	"hanzo.ai/money"
)

// TestCheckoutProviders_NeverFallBackToPlatformCredentials verifies that
// Square, PayPal, and Authorize.Net merchant checkout handlers fail closed when
// the merchant org has no credentials of its own (or mode-mismatched
// credentials), even when all platform env vars are set.
func TestCheckoutProviders_NeverFallBackToPlatformCredentials(t *testing.T) {
	t.Cleanup(processor.EnvSeed{
		"SQUARE_ENVIRONMENT":            "production",
		"SQUARE_ACCESS_TOKEN":           "EAAA_PLATFORM_PROD",
		"SQUARE_LOCATION_ID":            "LOC_PLATFORM_PROD",
		"SQUARE_SANDBOX_ACCESS_TOKEN":   "EAAA_PLATFORM_SBX",
		"SQUARE_SANDBOX_LOCATION_ID":    "LOC_PLATFORM_SBX",
		"PAYPAL_ENVIRONMENT":            "live",
		"PAYPAL_CLIENT_ID":              "pp_cid_PLATFORM_LIVE",
		"PAYPAL_CLIENT_SECRET":          "pp_sec_PLATFORM_LIVE",
		"PAYPAL_SANDBOX_CLIENT_ID":      "pp_cid_PLATFORM_SBX",
		"PAYPAL_SANDBOX_CLIENT_SECRET":  "pp_sec_PLATFORM_SBX",
		"STRIPE_SECRET_KEY":             "sk_live_PLATFORM",
		"STRIPE_TEST_SECRET_KEY":        "sk_test_PLATFORM",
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

	// 2. api/checkout/square Authorize & Capture: fail closed (never panic, never fall back).
	ord := &order.Order{Currency: currency.USD, Total: 1000}
	usr := &user.User{Email: "buyer@example.com"}
	pay := &payment.Payment{Amount: 1000, Currency: currency.USD}

	for _, org := range []*organization.Organization{nil, unconfiguredSandbox, unconfiguredLive} {
		if err := square.Authorize(org, ord, usr, pay); !errors.Is(err, square.ErrSquareNotConfigured) {
			t.Fatalf("square.Authorize(%v) err=%v want ErrSquareNotConfigured", org, err)
		}
		if _, _, err := square.Capture(org, ord); !errors.Is(err, square.ErrSquareNotConfigured) {
			t.Fatalf("square.Capture(%v) err=%v want ErrSquareNotConfigured", org, err)
		}
	}

	// 3. thirdparty/square unconfigured processor fails closed cleanly on every money verb.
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

	// 4. PayPal merchant checkout: fail closed for unconfigured and mode-mismatched orgs
	// without making any network call or borrowing platform PayPal credentials.
	modeMismatchPayPal := &organization.Organization{Name: "merchant-pp-mismatch", Live: false}
	modeMismatchPayPal.Paypal.Live.SecurityUserId = "live_user"
	modeMismatchPayPal.Paypal.Live.SecurityPassword = "live_pass"
	modeMismatchPayPal.Paypal.Live.SecuritySignature = "live_sig"
	modeMismatchPayPal.Paypal.Live.Email = "merchant@example.com"

	ppClient := tpaypal.New(context.Background())
	for _, org := range []*organization.Organization{nil, unconfiguredSandbox, unconfiguredLive, modeMismatchPayPal} {
		if _, err := ppClient.Pay(pay, ord, org); !errors.Is(err, tpaypal.ErrPayPalNotConfigured) {
			t.Fatalf("thirdparty/paypal.Pay(%v) err=%v want ErrPayPalNotConfigured", org, err)
		}
		if err := paypal.Authorize(org, ord, usr, pay); !errors.Is(err, tpaypal.ErrPayPalNotConfigured) {
			t.Fatalf("checkout/paypal.Authorize(%v) err=%v want ErrPayPalNotConfigured", org, err)
		}
	}

	// 5. Authorize.Net merchant checkout: fail closed for unconfigured & mode-mismatched orgs.
	modeMismatchAuthNet := &organization.Organization{Name: "merchant-an-mismatch", Live: false}
	modeMismatchAuthNet.AuthorizeNet.Live.LoginId = "live_login"
	modeMismatchAuthNet.AuthorizeNet.Live.TransactionKey = "live_txkey"

	for _, org := range []*organization.Organization{nil, unconfiguredSandbox, unconfiguredLive, modeMismatchAuthNet} {
		if err := authorizenet.Authorize(org, ord, usr, pay); !errors.Is(err, authorizenet.ErrAuthorizeNetNotConfigured) {
			t.Fatalf("authorizenet.Authorize(%v) err=%v want ErrAuthorizeNetNotConfigured", org, err)
		}
		if _, _, err := authorizenet.Capture(org, ord); !errors.Is(err, authorizenet.ErrAuthorizeNetNotConfigured) {
			t.Fatalf("authorizenet.Capture(%v) err=%v want ErrAuthorizeNetNotConfigured", org, err)
		}
	}
}
