// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package seller

import "testing"

// The host a Resolver is asked about is lower case with no port; anything that is no
// host is empty.
func TestCanonical(t *testing.T) {
	for in, want := range map[string]string{
		"Shop.Example.COM": "shop.example.com", "shop.example.com:8443": "shop.example.com", "shop.example.com": "shop.example.com",
		"": "", " shop.example.com": "", "a b": "", "shop\x00.example.com": "",
	} {
		if got := Canonical(in); got != want {
			t.Errorf("Canonical(%q) = %q; want %q", in, got, want)
		}
	}
}
