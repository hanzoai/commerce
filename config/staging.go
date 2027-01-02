package config

import "os"

// Staging Settings
func Staging() *Config {
	config := Production()

	config.IsStaging = true

	config.Prefixes["analytics"] = "/"
	config.Prefixes["api"] = "/v1/"
	config.Prefixes["dash"] = "/"
	config.Prefixes["default"] = "/"

	config.Hosts["analytics"] = "analytics-staging.hanzo.ai"
	config.Hosts["api"] = "api-staging.hanzo.ai"
	config.Hosts["dash"] = "dash-staging.hanzo.ai"
	config.Hosts["default"] = "default-staging.hanzo.ai"

	config.StaticUrl = "//static-staging.hanzo.ai"

	config.Paypal.Email = "dev@hanzo.ai"
	config.Paypal.Api = "https://svcs.sandbox.paypal.com"
	config.Paypal.IpnUrl = "https://api-staging.hanzo.ai/paypal/ipn/"
	config.Paypal.PaypalIpnUrl = "https://www.sandbox.paypal.com/cgi-bin/webscr"

	config.Facebook.AppId = os.Getenv("FACEBOOK_APP_ID")
	config.Facebook.AppSecret = os.Getenv("FACEBOOK_APP_SECRET")
	config.Facebook.GraphVersion = "v2.2"

	config.Email.Provider.Mandrill.APIKey = os.Getenv("MANDRILL_API_KEY")

	config.Google.APIKey = os.Getenv("GOOGLE_API_KEY")

	config.Salesforce.ConsumerKey = os.Getenv("SALESFORCE_CONSUMER_KEY")
	config.Salesforce.ConsumerSecret = os.Getenv("SALESFORCE_CONSUMER_SECRET")
	config.Salesforce.CallbackURL = "https:" + config.UrlFor("dash", "/salesforce/callback")

	config.Netlify.AccessToken = os.Getenv("NETLIFY_ACCESS_TOKEN")

	return config
}
