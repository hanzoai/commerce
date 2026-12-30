// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package app_test

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"

	"hanzo.ai/commerce/source/shopify"
	"hanzo.ai/commerce/source/shopify/app"
)

// The app's definition says what the code does: the API version, the addresses
// served, every scope the package names and the flow handles.
func TestTheAppDefinitionMatchesTheServer(t *testing.T) {
	read := func(name string) string {
		b, err := fs.ReadFile(app.Files, name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	def := read("shopify.app.toml")
	for _, want := range []string{
		`api_version = "` + shopify.APIVersion + `"`,
		`application_url = "https://api.hanzo.ai/v1/commerce/source/shopify/app"`,
		`uri = "https://api.hanzo.ai/v1/commerce/source/shopify/webhook"`,
		`compliance_topics = ["customers/data_request", "customers/redact", "shop/redact"]`,
		`embedded = true`,
	} {
		if !strings.Contains(def, want) {
			t.Errorf("shopify.app.toml lacks %s", want)
		}
	}
	required := regexp.MustCompile(`(?m)^scopes = "([^"]*)"`).FindStringSubmatch(def)[1]
	for _, sc := range strings.Split(required, ",") {
		if !strings.HasPrefix(sc, "read_") {
			t.Errorf("installing asks for %s", sc)
		}
	}
	for _, handle := range []string{"hanzo-send-customer", "hanzo-campaign-sent"} {
		if !strings.Contains(read("extensions/"+handle+"/shopify.extension.toml"), `handle = "`+handle+`"`) {
			t.Errorf("no extension %s", handle)
		}
	}
	if !strings.Contains(read("extensions/hanzo-pixel/shopify.extension.toml"), "[settings.fields.key]") {
		t.Error("the pixel does not declare the setting the server writes")
	}
}
