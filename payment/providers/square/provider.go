// Package square is commerce's one Square payment processor: the type every
// registry holds for processor.Square. processor.Global() holds one seeded from
// the deployment environment, which is what verifies webhooks; a per-org registry
// (payment.ProcessorsForOrg) holds one configured with the charging org's
// credentials.
//
// thirdparty/square is the Square API client underneath. It moves money and
// manages customers and cards; it does not verify webhooks and does not register
// itself anywhere. The lifecycle — configuration, availability, verification —
// is here.
package square

import (
	"context"
	"strings"
	"time"

	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/payment/processor"
	"hanzo.ai/commerce/thirdparty/egress"
	thirdparty "hanzo.ai/commerce/thirdparty/square"
)

// Config holds Square credentials and environment settings.
type Config struct {
	// ApplicationID is the Square Developer Dashboard application ID.
	// Required for the Web Payments SDK (browser-side tokenization).
	ApplicationID string
	// AccessToken is the server-side bearer that authenticates calls to the
	// Square API.
	AccessToken string
	// LocationID pins charges to a specific Square merchant location.
	LocationID string
	// WebhookSignatureKey is the signature key of the Square webhook
	// subscription; ValidateWebhook keys its HMAC with it.
	WebhookSignatureKey string
	// WebhookURL is the EXACT notification URL of that subscription. Square
	// signs HMAC over notificationURL+body, so this is part of the proof.
	WebhookURL string
	// Environment must be "sandbox" or "production".
	Environment string
	// Endpoint is Square's API origin when it is not the one the Environment names;
	// empty for Square itself.
	Endpoint string
	// Org is the org this Square account belongs to: a delivery it verifies is
	// applied to that org's books. Empty is the deployment's own account.
	Org string
}

// Provider implements processor.PaymentProcessor and
// processor.CustomerProcessor for Square, delegating every API call to one
// *thirdparty.SquareProcessor.
type Provider struct {
	*processor.BaseProcessor
	config Config
	inner  *thirdparty.SquareProcessor
}

func init() {
	// The global registry's Square slot. It is the sessionless verifier
	// HandleProviderWebhook reaches with no tenant resolver in front, so it exists from
	// the start and is configured from the policy's square accounts (Reconfigure).
	processor.Register(&Provider{BaseProcessor: processor.NewBaseProcessor(processor.Square, nil)})
}

// Reconfigure reads the deployment's own Square account from the routing policy.
func (p *Provider) Reconfigure() { p.Configure(configFromAccounts()) }

// configFromAccounts is the deployment's own Square account: the one the policy marks as
// the deployment's picks the sandbox or production credential set, and only that set
// (thirdparty.Deployment), plus the webhook subscription's key and URL.
func configFromAccounts() Config {
	sandbox := thirdparty.SandboxEnv()
	creds := thirdparty.Deployment(sandbox)
	active := thirdparty.Active()
	env := "production"
	if sandbox {
		env = "sandbox"
	}
	return Config{
		ApplicationID:       creds.ApplicationID,
		AccessToken:         creds.AccessToken,
		LocationID:          creds.LocationID,
		WebhookSignatureKey: strings.TrimSpace(active.Secret("webhookSignature")),
		WebhookURL:          strings.TrimSpace(active.Setting("webhookUrl")),
		Environment:         env,
	}
}

// NewProvider builds and configures a Provider in one shot.
func NewProvider(cfg Config) *Provider {
	p := &Provider{
		BaseProcessor: processor.NewBaseProcessor(processor.Square, nil),
	}
	p.Configure(cfg)
	return p
}

// usesEgress reports whether this Square provider routes deployment-account
// API traffic through hanzo-egress (/v1/route/square or /v1/route/square-sandbox).
// Explicit test/override endpoints and per-tenant merchant accounts with their
// own AccessToken always stay direct.
func (p *Provider) usesEgress() bool {
	if p.config.Endpoint != "" {
		return false
	}
	if p.config.Org != "" && strings.TrimSpace(p.config.AccessToken) != "" {
		return false
	}
	if p.config.Org != "" {
		return false
	}
	return egress.Enforced() || (strings.TrimSpace(p.config.AccessToken) == "" && egress.Enabled())
}

// Configure replaces the provider's configuration. The webhook half is kept
// whether or not charge credentials are present; the API client exists only
// with an access token (or hanzo-egress custody) and a location.
func (p *Provider) Configure(cfg Config) {
	p.config = cfg
	useEgress := p.usesEgress()
	if (cfg.AccessToken == "" && !useEgress) || cfg.LocationID == "" {
		p.inner = nil
		p.SetConfigured(false)
		return
	}
	p.inner = thirdparty.NewProcessor(thirdparty.Config{
		AccessToken: cfg.AccessToken,
		LocationID:  cfg.LocationID,
		Environment: cfg.Environment,
		UseEgress:   useEgress,
	})
	p.SetConfigured(true)
}

// Type returns the processor type.
func (p *Provider) Type() processor.ProcessorType {
	return processor.Square
}

// IsAvailable reports whether the provider can charge: an API client exists.
func (p *Provider) IsAvailable(ctx context.Context) bool {
	return p.inner != nil && (p.config.AccessToken != "" || p.usesEgress()) && p.config.LocationID != ""
}

// SupportedCurrencies returns the currencies Square supports.
func (p *Provider) SupportedCurrencies() []currency.Type {
	// The currency of the merchant's location, when it takes cards: nothing else
	// would be charged. No eligible location, no currency, and Square is not offered.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if s, ok := p.Location(ctx); ok && s.Cards {
		return []currency.Type{s.Currency}
	}
	return nil
}

// Reaches reports whether Square takes a payment by method. WHERE the buyer is does
// not matter: Square takes a card from any buyer the merchant's location can charge
// in its currency (SupportedCurrencies). Methods: what Square's Web Payments SDK
// tokenizes and this service charges, a typed card, Apple Pay, Google Pay and Cash
// App Pay. ACH is declined (its settlement is not synchronous), and "" is a token
// already minted, whose method was Square's to choose.
func (p *Provider) Reaches(country, method string) bool {
	return squareMethods[method]
}

var squareMethods = map[string]bool{"": true, "card": true, "apple_pay": true, "google_pay": true, "cash_app": true}

// ApplicationID returns the browser-facing application ID.
func (p *Provider) ApplicationID() string { return p.config.ApplicationID }

// LocationID returns the configured merchant location.
func (p *Provider) LocationID() string { return p.config.LocationID }

// Environment returns "sandbox" or "production".
func (p *Provider) Environment() string { return p.config.Environment }

// InnerProcessor returns the underlying SquareProcessor for advanced operations
func (p *Provider) InnerProcessor() *thirdparty.SquareProcessor {
	return p.inner
}

var (
	_ processor.PaymentProcessor  = (*Provider)(nil)
	_ processor.CustomerProcessor = (*Provider)(nil)
	_ processor.Reach             = (*Provider)(nil)
)
