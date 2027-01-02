package config

import "os"

// Sandbox Settings
func Sandbox() *Config {
	config := Production()

	config.IsProduction = false
	config.IsStaging = false
	config.IsSandbox = true

	// Only modules active in sandbox
	config.Hosts["default"] = "sandbox.hanzo.ai"
	config.Hosts["api"] = "api.sandbox.hanzo.ai"
	config.Hosts["dash"] = "dash.sandbox.hanzo.ai"

	config.StaticUrl = "//static.sandbox.hanzo.ai"

	config.Google.APIKey = os.Getenv("GOOGLE_API_KEY")

	config.Email.Provider.Mandrill.APIKey = os.Getenv("MANDRILL_API_KEY")

	config.Salesforce.ConsumerKey = os.Getenv("SALESFORCE_CONSUMER_KEY")
	config.Salesforce.ConsumerSecret = os.Getenv("SALESFORCE_CONSUMER_SECRET")
	config.Salesforce.CallbackURL = "https:" + config.UrlFor("dash", "/salesforce/callback")

	return config
}
