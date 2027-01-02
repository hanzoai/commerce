// Package identity gives a test the identity the IAM edge writes for a verified
// principal, and publishable keys that name their organization.
package identity

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"hanzo.ai/commerce/util/bit"
	"hanzo.ai/commerce/util/permission"
)

// Headers are those of a principal of org holding perms. permission.Test asks
// for test mode.
func Headers(org string, perms bit.Mask) map[string]string {
	h := map[string]string{
		"X-Org-Id":           org,
		"X-User-Id":          "user-" + org,
		"X-User-Permissions": strconv.FormatInt(int64(perms), 10),
	}
	if perms&permission.Test != 0 {
		h["X-Hanzo-Test"] = "true"
	}
	return h
}

// Set writes Headers on r.
func Set(r *http.Request, org string, perms bit.Mask) {
	for k, v := range Headers(org, perms) {
		r.Header.Set(k, v)
	}
}

// Key is org's publishable key.
func Key(org string) string { return "pk-" + org }

// Org resolves a Key, standing for IAM as a middleware.PublishableKeyResolver.
func Org(_ context.Context, key string) (string, bool) { return strings.CutPrefix(key, "pk-") }
