// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"os"
	"testing"

	"hanzo.ai/commerce/source/hub"
)

// Store credentials are sealed under the deployment's master key.
func TestMain(m *testing.M) {
	_ = os.Setenv("COMMERCE_SECRET", "test-master-key")
	hub.SetPublicURL("https://api.example.test")
	hub.SetPixelKeys(newPixelKeys())
	os.Exit(m.Run())
}
