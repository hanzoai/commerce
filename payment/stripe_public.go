package payment

import (
	"strings"

	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/payment/providers/stripe"
)

// StripePublic is the PUBLIC Stripe.js configuration a browser needs to mount
// Stripe's card form for an org: the publishable key and the kind of money it
// moves. Stripe publishes the publishable key to every page that loads
// Stripe.js; the secret key never leaves the server.
type StripePublic struct {
	PublishableKey string `json:"publishableKey"`
	Environment    string `json:"environment"` // "test" | "live"
	Live           bool   `json:"live"`
}

// OwnStripeKeys resolves ONLY the org's own Stripe keys for its mode
// (org.TestMode), never falling back to the deployment's platform account.
// A key of the other mode (e.g. sk_live_ on a test org or sk_test_ on a live
// org) or wrong prefix is dropped. Merchant storefronts and checkouts MUST use
// OwnStripeKeys (or MerchantProcessorsForOrg), never StripeKeys.
func OwnStripeKeys(org *organization.Organization) stripe.Credentials {
	if org == nil || processor.DisabledByEnv(processor.Stripe) {
		return stripe.Credentials{}
	}
	test := org.TestMode()
	own, want := org.Stripe.Live, "_live_"
	if test {
		own, want = org.Stripe.Test, "_test_"
	}
	sk := kind(strings.TrimSpace(own.AccessToken), want, "sk", "rk")
	if sk == "" {
		return stripe.Credentials{}
	}
	return stripe.Credentials{
		SecretKey:      sk,
		PublishableKey: kind(strings.TrimSpace(own.PublishableKey), want, "pk"),
	}
}

// StripeKeys resolves the Stripe keys for PLATFORM BILLING, through the single
// test-mode authority (org.TestMode): the org's own (Hydrate fills them from
// KMS), else the deployment's of the same kind (stripe.Deployment). The secret
// and the publishable key always come from ONE account, so the card the browser
// tokenizes is a card the server can charge.
//
// Merchant checkout/storefront paths MUST NOT call StripeKeys — use
// OwnStripeKeys or MerchantProcessorsForOrg instead so a merchant org can never
// fall back to Hanzo's platform Stripe credentials.
func StripeKeys(org *organization.Organization) stripe.Credentials {
	if processor.DisabledByEnv(processor.Stripe) {
		return stripe.Credentials{}
	}
	if org == nil {
		org = &organization.Organization{}
	}
	test := org.TestMode()
	own := org.Stripe.Live
	if test {
		own = org.Stripe.Test
	}
	if strings.TrimSpace(own.AccessToken) != "" {
		return OwnStripeKeys(org)
	}
	return stripe.Deployment(test)
}

// StripePublicConfig is the public half of StripeKeys. An org whose account has
// no publishable key has no card form to mount, and says so with an empty key.
func StripePublicConfig(org *organization.Organization) StripePublic {
	if org == nil {
		org = &organization.Organization{}
	}
	keys := StripeKeys(org)
	pk := keys.PublishableKey
	if keys.SecretKey == "" {
		pk = ""
	}
	return StripePublic{
		PublishableKey: pk,
		Environment:    org.StripeEnvironment(),
		Live:           !org.TestMode(),
	}
}

// StripeOwned reports whether the org holds valid mode-matched Stripe keys of
// its own (never the deployment's platform keys).
func StripeOwned(org *organization.Organization) bool {
	return OwnStripeKeys(org).SecretKey != ""
}

// kind returns key when it is one of prefixes followed by the wanted mode.
func kind(key, want string, prefixes ...string) string {
	for _, p := range prefixes {
		if strings.HasPrefix(key, p+want) {
			return key
		}
	}
	return ""
}

// OwnStripeSecret is the org's OWN secret key for its mode, checked as StripeKeys
// checks it, and never the deployment's: a merchant's hosted checkout charges the
// merchant's account only. "" when it holds none, or one of the wrong mode.
func OwnStripeSecret(org *organization.Organization) string {
	return OwnStripeKeys(org).SecretKey
}
