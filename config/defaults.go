package config

import (
	"os"
	"path/filepath"

	"hanzo.ai/commerce/types/email"
	"hanzo.ai/commerce/types/integration"
)

// Default settings
func Defaults() *Config {
	config := new(Config)

	config.Protocol = "//" // Protocol relative
	config.Hosts = make(map[string]string, 10)
	config.Prefixes = make(map[string]string, 10)
	config.RootDir, _ = filepath.Abs(cwd + "/../..")
	config.SiteTitle = "Hanzo"
	config.DashboardUrl = "https://dash3.hanzo.ai"

	config.Fee = 0.05

	config.Secret = os.Getenv("SESSION_SECRET")
	config.SessionName = "session"

	config.DemoMode = demoMode

	config.Email = struct {
		From     email.Email
		ReplyTo  email.Email
		Provider integration.Integration
	}{
		email.Email{
			Name:    "Hanzo",
			Address: "platform@hanzo.ai",
		},
		email.Email{
			Name:    "Hanzo",
			Address: "noreply@hanzo.ai",
		},
		integration.Integration{
			Mandrill: integration.Mandrill{
				APIKey: os.Getenv("MANDRILL_API_KEY"),
			},
		},
	}

	config.Paypal.Email = "dev@hanzo.ai"
	config.Paypal.Api = "https://svcs.sandbox.paypal.com"
	config.Paypal.IpnUrl = "https://api.staging.hanzo.ai/paypal/ipn/"
	config.Paypal.PaypalIpnUrl = "https://www.sandbox.paypal.com/cgi-bin/webscr"

	config.Mandrill.FromName = "Hanzo"
	config.Mandrill.FromEmail = "noreply@hanzo.ai"

	config.Netlify.BaseUrl = "https://api.netlify.com/api/v1"
	config.Netlify.ClientId = os.Getenv("NETLIFY_CLIENT_ID")
	config.Netlify.Secret = os.Getenv("NETLIFY_SECRET")

	config.Cloudflare.Email = "dev@hanzo.ai"
	config.Cloudflare.Key = os.Getenv("CLOUDFLARE_API_KEY")
	config.Cloudflare.Zone = "hanzo.ai"

	config.SMTPRelay.Endpoint = "https://smtprelay.hanzo.ai"
	config.SMTPRelay.Username = "admin@hanzo.ai"
	config.SMTPRelay.Password = os.Getenv("SMTP_RELAY_PASSWORD")

	return config
}
