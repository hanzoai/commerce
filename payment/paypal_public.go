package payment

import (
	"strings"

	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/payment/providers/paypal"
)

// PayPalPublic is the PUBLIC PayPal JS SDK configuration the browser needs to
// mount PayPal Smart Buttons for an org: the OAuth2 client ID and environment.
// Every field is public (PayPal exposes client-id in the browser SDK query
// string) — no client secret and no webhook ID.
type PayPalPublic struct {
	ClientID    string `json:"clientId"`
	Environment string `json:"environment"` // "sandbox" | "live"
	Live        bool   `json:"live"`
}

// PayPalPublicConfig resolves the PUBLIC PayPal config for an org through the
// SINGLE test-mode authority (org.TestMode) and the same KMS-then-env fallback
// the charge path uses, so the client ID the browser mounts PayPal Buttons with
// always matches the environment + client secret commerce will capture/authorize
// with.
func PayPalPublicConfig(org *organization.Organization) PayPalPublic {
	return paypalPublic(org, org != nil && org.PlatformManaged("paypal"))
}

// PlatformPayPalPublicConfig is PayPalPublicConfig for platform-owned billing.
func PlatformPayPalPublicConfig(org *organization.Organization) PayPalPublic {
	return paypalPublic(org, true)
}

func paypalPublic(org *organization.Organization, deployment bool) PayPalPublic {
	if org == nil {
		org = &organization.Organization{}
	}
	useSandbox := org.TestMode()
	env := org.PayPalEnvironment()

	pp := org.PayPalConfig(useSandbox)
	clientID := strings.TrimSpace(pp.ClientId)
	if clientID == "" && deployment {
		creds := paypal.Deployment(useSandbox)
		clientID = creds.ClientID
	}

	return PayPalPublic{
		ClientID:    clientID,
		Environment: env,
		Live:        !useSandbox,
	}
}

// PayPalOwned reports whether the org holds PayPal REST v2 credentials of its
// own — the same test PayPalPublicConfig makes before falling back to the
// deployment's env credentials, which belong to the deployment's own brand.
func PayPalOwned(org *organization.Organization) bool {
	if org == nil {
		return false
	}
	pp := org.PayPalConfig(org.TestMode())
	return strings.TrimSpace(pp.ClientId) != ""
}

// OwnPayPalCredentials resolves ONLY the org's own PayPal REST v2 credentials
// for its mode (org.TestMode), never falling back to the deployment's platform
// PayPal account. Returns empty clientID/clientSecret when unconfigured.
func OwnPayPalCredentials(org *organization.Organization) (clientID, clientSecret, webhookID string) {
	if org == nil || processor.DisabledByEnv(processor.PayPal) {
		return "", "", ""
	}
	useSandbox := org.TestMode()
	ppCfg := org.PayPalConfig(useSandbox)
	clientID = strings.TrimSpace(ppCfg.ClientId)
	clientSecret = strings.TrimSpace(ppCfg.ClientSecret)
	webhookID = strings.TrimSpace(ppCfg.WebhookId)
	if webhookID == "" && !useSandbox {
		webhookID = strings.TrimSpace(org.Paypal.WebhookId)
	}
	if clientID == "" && ppCfg.SecurityUserId != "" && ppCfg.SecurityPassword != "" {
		clientID = strings.TrimSpace(ppCfg.SecurityUserId)
		clientSecret = strings.TrimSpace(ppCfg.SecurityPassword)
	}
	if clientID == "" || clientSecret == "" {
		return "", "", ""
	}
	return clientID, clientSecret, webhookID
}

// IsPayPalCountry reports whether PayPal operates in the given ISO 3166-1
// alpha-2 country/region code. PayPal operates in ~200 countries/regions; in
// the unsupported or OFAC-restricted jurisdictions listed below, checkout
// disables PayPal so customers fall back to a card form, Crypto (or Wire).
func IsPayPalCountry(code string) bool {
	c := strings.ToUpper(strings.TrimSpace(code))
	if c == "" {
		return true
	}
	switch c {
	case "AF", "BD", "BY", "CF", "CI", "CM", "CU", "ER", "GH", "HT",
		"IQ", "IR", "KP", "LB", "LR", "LY", "MM", "PK", "PS", "RU",
		"SD", "SS", "SY", "TL", "TR", "UZ", "YE", "ZW":
		return false
	default:
		return len(c) == 2
	}
}
