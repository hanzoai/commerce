// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package woocommerce_test

import (
	"os"
	"testing"
)

// Store credentials are sealed under the deployment's master key.
func TestMain(m *testing.M) {
	_ = os.Setenv("COMMERCE_SECRET", "test-master-key")
	os.Exit(m.Run())
}
