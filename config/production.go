package config

import "os"

// Production Settings
func Production() *Config {
	config := Defaults()

	config.IsProduction = true

	config.Prefixes["analytics"] = "/"
	config.Prefixes["api"] = "/v1/"
	config.Prefixes["dash"] = "/"
	config.Prefixes["default"] = "/"

	config.Hosts["analytics"] = "a.hanzo.ai"
	config.Hosts["api"] = "api.hanzo.ai"
	config.Hosts["dash"] = "dash.hanzo.ai"
	config.Hosts["default"] = "static.hanzo.ai"

	config.StaticUrl = "//static.hanzo.ai"

	config.DemoMode = false

	config.Paypal.Email = "dev@hanzo.ai"
	config.Paypal.Api = "https://svcs.paypal.com"
	config.Paypal.IpnUrl = "https://api.hanzo.ai/paypal/ipn/"
	config.Paypal.PaypalIpnUrl = "https://www.paypal.com/cgi-bin/webscr"

	config.Facebook.AppId = os.Getenv("FACEBOOK_APP_ID")
	config.Facebook.AppSecret = os.Getenv("FACEBOOK_APP_SECRET")
	config.Facebook.GraphVersion = "v2.2"

	config.Email.Provider.Mandrill.APIKey = os.Getenv("MANDRILL_API_KEY")

	config.Salesforce.ConsumerKey = os.Getenv("SALESFORCE_CONSUMER_KEY")
	config.Salesforce.ConsumerSecret = os.Getenv("SALESFORCE_CONSUMER_SECRET")
	config.Salesforce.CallbackURL = "https:" + config.UrlFor("dash", "/salesforce/callback")
	config.Netlify.AccessToken = os.Getenv("NETLIFY_ACCESS_TOKEN")

	return config
}
