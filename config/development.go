package config

import "os"

// Development settings
func Development() *Config {
	config := Defaults()

	config.IsDevelopment = true

	config.AutoCompileAssets = false
	config.AutoLoadFixtures = false
	config.DatastoreWarn = true

	config.Protocol = "/"

	config.Prefixes["analytics"] = "/analytics/"
	config.Prefixes["api"] = "/v1/"
	config.Prefixes["cdn"] = "/cdn/"
	config.Prefixes["dash"] = "/dash/"
	config.Prefixes["default"] = "/"

	config.Hosts["analytics"] = ""
	config.Hosts["api"] = ""
	config.Hosts["cdn"] = ""
	config.Hosts["dash"] = ""
	config.Hosts["default"] = ""

	config.StaticUrl = "/static"

	config.Facebook.AppId = os.Getenv("FACEBOOK_APP_ID")
	config.Facebook.AppSecret = os.Getenv("FACEBOOK_APP_SECRET")
	config.Facebook.GraphVersion = "v2.2"

	config.Google.APIKey = os.Getenv("GOOGLE_API_KEY")

	config.Salesforce.ConsumerKey = os.Getenv("SALESFORCE_CONSUMER_KEY")
	config.Salesforce.ConsumerSecret = os.Getenv("SALESFORCE_CONSUMER_SECRET")
	config.Salesforce.CallbackURL = "http://localhost:8080" + config.UrlFor("dash", "/salesforce/callback")

	return config
}
