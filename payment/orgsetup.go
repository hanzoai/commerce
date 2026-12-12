// Package payment provides per-org payment processor configuration.
//
// The payment/processor registry holds global singleton processors registered at
// init() time. These singletons are NOT safe for multi-tenant use because
// credentials would be shared across orgs.
//
// ProcessorsForOrg creates a FRESH registry with per-org processor instances,
// each configured with the credentials on the Organization: the org's own when
// a merchant path loaded them (Hydrate), else the deployment's environment.
package payment

import (
	"strings"

	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/payment/providers/adyen"
	"hanzo.ai/commerce/payment/providers/braintree"
	"hanzo.ai/commerce/payment/providers/lemonsqueezy"
	"hanzo.ai/commerce/payment/providers/paypal"
	"hanzo.ai/commerce/payment/providers/recurly"
	"hanzo.ai/commerce/payment/providers/square"
	"hanzo.ai/commerce/payment/providers/stripe"
	sqenv "hanzo.ai/commerce/thirdparty/square"
)

// defaultSquareWebhookURL is the canonical commerce API ingress URL that
// Square callbacks are delivered to. Square signs each delivery over this URL
// plus the raw body, so it must match the URL registered in the Square
// dashboard byte-for-byte. pay.hanzo.ai is the customer-facing payment host
// (the commerce API ingress); commerce.hanzo.ai serves the marketing SPA, not
// the API. Overridable per-org (org.Square.WebhookURL) or per-deployment
// (SQUARE_WEBHOOK_URL) for non-production hosts.
//
// It answers under COMMERCE's root because that is the capability that verifies
// it. /v1/billing is the billing capability's address and billing holds no
// signature key; this callback is commerce's own, and a processor posts it to
// the app that can check it.
//
// THIS VALUE IS PART OF THE SIGNATURE, not merely where the request lands, so
// changing it is a coordinated change and never a redirect: the Square
// dashboard's notification URL and any SQUARE_WEBHOOK_URL override must move
// with it, or every delivery fails verification with a valid signature.
const defaultSquareWebhookURL = "https://pay.hanzo.ai/v1/commerce/webhooks/square"

// ProcessorsForOrg returns a processor registry for PLATFORM BILLING (Hanzo
// charging Hanzo Cloud customers via api/billing/*): each processor is a fresh
// per-org instance configured with the org's own credentials when present,
// falling back to the deployment's platform account of the matching mode.
//
// Merchant checkout and storefront paths MUST NOT use ProcessorsForOrg — use
// MerchantProcessorsForOrg so a merchant organization without its own
// credentials fails closed and NEVER falls back to Hanzo's platform accounts.
func ProcessorsForOrg(org *organization.Organization) *processor.Registry {
	return processorsFor(org, false)
}

// PlatformProcessors is ProcessorsForOrg for platform-owned billing, where the org is
// a customer paying the platform: Stripe, Square and PayPal fall back to the
// deployment's own accounts. Only billing paid TO the platform calls it; a merchant's
// checkout never does.
func PlatformProcessors(org *organization.Organization) *processor.Registry {
	return processorsFor(org, true)
}

func processorsFor(org *organization.Organization, deployment bool) *processor.Registry {
	reg := processor.NewRegistry(processor.DefaultConfig())

	// Stripe — the org's own keys; the deployment's of the org's kind only for
	// platform billing. The webhook secret is the deployment's and lives on the global
	// provider.
	if keys := stripeKeys(org, deployment || org.PlatformManaged("stripe")); keys.SecretKey != "" {
		reg.Register(stripe.NewProvider(stripe.Config{
			SecretKey:      keys.SecretKey,
			PublishableKey: keys.PublishableKey,
		}))
	}

	// Square. The ORG is the single authority for sandbox-vs-production (see
	// org.TestMode): it selects BOTH which credential set to use AND
	// the Environment passed to the provider (which drives the Square API base
	// URL). This used to be the deployment's SQUARE_ENVIRONMENT, which forced every
	// tenant in the process into one mode; per-org resolution is what lets one
	// replica serve a sandbox merchant and a live merchant. Falls back to process
	// env vars when KMS is disabled or the org has no stored Square credentials —
	// that fallback still reads the env and is the next thing to retire, since it
	// lets a tenant transact on the deployment's own payment account.
	{
		useSandbox := org.TestMode()
		env := org.SquareEnvironment()

		sqCfg := org.SquareConfig(useSandbox)
		token := sqCfg.AccessToken
		locationID := sqCfg.LocationId
		appID := sqCfg.ApplicationId
		webhookKey := org.Square.WebhookSignatureKey
		// Notification URL that Square signs deliveries against. Prefer the
		// org's configured value, then the deployment's square account, then the canonical
		// commerce ingress URL. Must match the URL registered in the Square
		// dashboard byte-for-byte or HMAC verification fails.
		webhookURL := org.Square.WebhookURL
		if webhookURL == "" {
			webhookURL = strings.TrimSpace(sqenv.Active().Setting("webhookUrl"))
		}
		if webhookURL == "" {
			webhookURL = defaultSquareWebhookURL
		}

		// Env-var credential fallback (KMS disabled or no stored Square creds).
		// The SAME useSandbox authority picks the sandbox vs production env vars,
		// so the credential set always matches `env`, and a sandbox org reads
		// the sandbox names only (sqenv.Deployment).
		if token == "" && (deployment || org.PlatformManaged("square")) {
			creds := sqenv.Deployment(useSandbox)
			token, locationID, appID = creds.AccessToken, creds.LocationID, creds.ApplicationID
			if webhookKey == "" {
				webhookKey = strings.TrimSpace(sqenv.Active().Secret("webhookSignature"))
			}
		}

		if token != "" && locationID != "" {
			reg.Register(square.NewProvider(square.Config{
				ApplicationID:       appID,
				AccessToken:         token,
				LocationID:          locationID,
				WebhookSignatureKey: webhookKey,
				WebhookURL:          webhookURL,
				Environment:         env,
				Org:                 org.Name,
			}))
		}
	}

	// Adyen
	if org.Adyen.APIKey != "" {
		reg.Register(adyen.NewProvider(adyen.Config{
			APIKey:          org.Adyen.APIKey,
			MerchantAccount: org.Adyen.MerchantAccount,
			HMACKey:         org.Adyen.HMACKey,
			Environment:     adyen.Environment(org.Adyen.Environment),
			LiveURLPrefix:   org.Adyen.LiveURLPrefix,
		}))
	}

	// Braintree
	if org.Braintree.PublicKey != "" {
		reg.Register(braintree.NewProvider(braintree.Config{
			MerchantID:  org.Braintree.MerchantID,
			PublicKey:   org.Braintree.PublicKey,
			PrivateKey:  org.Braintree.PrivateKey,
			Environment: org.Braintree.Environment,
		}))
	}

	// PayPal — REST API v2 OAuth2 client credentials, resolved through the same
	// single org.TestMode() authority as Square: per-org REST v2 ClientId/ClientSecret
	// first, then legacy SecurityUserId/SecurityPassword when both are present,
	// then the deployment's env fallback (paypal.Deployment) matching useSandbox.
	{
		useSandbox := org.TestMode()
		ppCfg := org.PayPalConfig(useSandbox)
		clientID := strings.TrimSpace(ppCfg.ClientId)
		clientSecret := strings.TrimSpace(ppCfg.ClientSecret)
		webhookID := strings.TrimSpace(ppCfg.WebhookId)
		if webhookID == "" && !useSandbox {
			webhookID = strings.TrimSpace(org.Paypal.WebhookId)
		}
		if clientID == "" && ppCfg.SecurityUserId != "" && ppCfg.SecurityPassword != "" {
			clientID = strings.TrimSpace(ppCfg.SecurityUserId)
			clientSecret = strings.TrimSpace(ppCfg.SecurityPassword)
		}
		if (clientID == "" || clientSecret == "") && (deployment || org.PlatformManaged("paypal")) {
			creds := paypal.Deployment(useSandbox)
			clientID, clientSecret = creds.ClientID, creds.ClientSecret
			if webhookID == "" {
				webhookID = creds.WebhookID
			}
		}
		if clientID != "" && clientSecret != "" {
			reg.Register(paypal.NewProvider(paypal.Config{
				ClientID:     clientID,
				ClientSecret: clientSecret,
				WebhookID:    webhookID,
				Sandbox:      useSandbox,
				Org:          org.Name,
			}))
		}
	}

	// Recurly
	if org.Recurly.APIKey != "" {
		reg.Register(recurly.NewProvider(recurly.Config{
			APIKey:    org.Recurly.APIKey,
			Subdomain: org.Recurly.Subdomain,
		}))
	}

	// LemonSqueezy
	if org.LemonSqueezy.APIKey != "" {
		reg.Register(lemonsqueezy.NewProvider(lemonsqueezy.Config{
			APIKey:           org.LemonSqueezy.APIKey,
			StoreID:          org.LemonSqueezy.StoreID,
			WebhookSecret:    org.LemonSqueezy.WebhookSecret,
			DefaultVariantID: org.LemonSqueezy.DefaultVariantID,
		}))
	}

	return reg
}

// MerchantProcessorsForOrg returns a strict per-merchant processor registry for
// storefront and merchant checkout paths (/store/*, /checkout/*, retail).
//
// Invariant: EVERY processor registered here MUST be backed strictly by org's
// OWN mode-matched credentials (hydrated via payment.Hydrate). It NEVER falls
// back to the deployment's platform Stripe, Square, PayPal, or webhook
// credentials (even in sandbox/test mode). An org with no credentials for a
// provider gets no registered processor for that provider (fail closed).
func MerchantProcessorsForOrg(org *organization.Organization) *processor.Registry {
	reg := processor.NewRegistry(processor.DefaultConfig())
	if org == nil {
		return reg
	}

	// Stripe — org's own mode-matched keys and webhook secret ONLY.
	if keys := OwnStripeKeys(org); keys.SecretKey != "" {
		hook := strings.TrimSpace(org.Stripe.Live.WebhookSecret)
		if org.TestMode() {
			hook = strings.TrimSpace(org.Stripe.Test.WebhookSecret)
		}
		reg.Register(stripe.NewProvider(stripe.Config{
			SecretKey:      keys.SecretKey,
			PublishableKey: keys.PublishableKey,
			WebhookSecret:  hook,
		}))
	}

	// Square — org's own mode-matched credentials and webhook key/URL ONLY.
	if token, locationID, appID, webhookKey, webhookURL := OwnSquareCredentials(org); token != "" && locationID != "" {
		reg.Register(square.NewProvider(square.Config{
			ApplicationID:       appID,
			AccessToken:         token,
			LocationID:          locationID,
			WebhookSignatureKey: webhookKey,
			WebhookURL:          webhookURL,
			Environment:         org.SquareEnvironment(),
			Org:                 org.Name,
		}))
	}

	// PayPal — org's own mode-matched REST v2 credentials and webhook ID ONLY.
	if clientID, clientSecret, webhookID := OwnPayPalCredentials(org); clientID != "" && clientSecret != "" {
		reg.Register(paypal.NewProvider(paypal.Config{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			WebhookID:    webhookID,
			Sandbox:      org.TestMode(),
			Org:          org.Name,
		}))
	}

	// Adyen — org's own credentials ONLY.
	if org.Adyen.APIKey != "" {
		reg.Register(adyen.NewProvider(adyen.Config{
			APIKey:          org.Adyen.APIKey,
			MerchantAccount: org.Adyen.MerchantAccount,
			HMACKey:         org.Adyen.HMACKey,
			Environment:     adyen.Environment(org.Adyen.Environment),
			LiveURLPrefix:   org.Adyen.LiveURLPrefix,
		}))
	}

	// Braintree — org's own credentials ONLY.
	if org.Braintree.PublicKey != "" {
		reg.Register(braintree.NewProvider(braintree.Config{
			MerchantID:  org.Braintree.MerchantID,
			PublicKey:   org.Braintree.PublicKey,
			PrivateKey:  org.Braintree.PrivateKey,
			Environment: org.Braintree.Environment,
		}))
	}

	// Recurly — org's own credentials ONLY.
	if org.Recurly.APIKey != "" {
		reg.Register(recurly.NewProvider(recurly.Config{
			APIKey:    org.Recurly.APIKey,
			Subdomain: org.Recurly.Subdomain,
		}))
	}

	// LemonSqueezy — org's own credentials ONLY.
	if org.LemonSqueezy.APIKey != "" {
		reg.Register(lemonsqueezy.NewProvider(lemonsqueezy.Config{
			APIKey:           org.LemonSqueezy.APIKey,
			StoreID:          org.LemonSqueezy.StoreID,
			WebhookSecret:    org.LemonSqueezy.WebhookSecret,
			DefaultVariantID: org.LemonSqueezy.DefaultVariantID,
		}))
	}

	return reg
}
