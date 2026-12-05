// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package promo

import (
	"os"
	"strings"
)

// TestModeCoupon is the internal QA real-money checkout verification code.
// Allowlisted Hanzo QA accounts may apply it across Card, Google Pay, Cash App
// Pay, PayPal, Venmo, and Crypto to exercise real payment rails at $1.00 (or
// the minimum crypto deposit) without activating a real subscription or
// crediting more than $1.00 (TestModeMaxCreditCents) into the AI balance ledger.
const (
	TestModeCoupon         = "ILOVEHANZO"
	TestModePriceCents     = int64(100)
	TestModeMaxCreditCents = int64(100)
)

var defaultTestModeIdentities = map[string]struct{}{
	"marymaryjane318":           {},
	"marymaryjane318@gmail.com": {},
	"antje":                     {},
	"antje@hanzo.ai":            {},
	"a@hanzo.ai":                {},
	"zeekay":                    {},
	"zach":                      {},
	"z@hanzo.ai":                {},
	"zach@hanzo.ai":             {},
}

// IsTestModeCoupon reports whether raw is the internal QA test-mode discount code.
func IsTestModeCoupon(raw string) bool {
	return CouponCode(raw) == TestModeCoupon
}

// TestModeAllowed reports whether any of the caller identities (subject,
// user ID, or email) is allowlisted to redeem TestModeCoupon. Bare org names
// like "hanzo" are never matched on their own.
func TestModeAllowed(identities ...string) bool {
	extra := parseExtraAllowlist(os.Getenv("COMMERCE_TEST_COUPON_ALLOWLIST"))
	for _, raw := range identities {
		if matchTestIdentity(raw, extra) {
			return true
		}
	}
	return false
}

func matchTestIdentity(raw string, extra map[string]struct{}) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" || s == "hanzo" {
		return false
	}
	candidates := []string{s}
	// Subjects arrive as "<org>/<user>" (e.g. "hanzo/marymaryjane318"); check
	// the trailing user segment as well while never authorizing the org prefix.
	if i := strings.LastIndexByte(s, '/'); i >= 0 && i+1 < len(s) {
		candidates = append(candidates, s[i+1:])
	}
	for _, c := range candidates {
		if c == "" || c == "hanzo" {
			continue
		}
		if _, ok := defaultTestModeIdentities[c]; ok {
			return true
		}
		if _, ok := extra[c]; ok {
			return true
		}
		if strings.HasSuffix(c, "@hanzo.ai") && len(c) > len("@hanzo.ai") {
			return true
		}
	}
	return false
}

func parseExtraAllowlist(raw string) map[string]struct{} {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	out := make(map[string]struct{})
	for _, part := range strings.Split(raw, ",") {
		if p := strings.ToLower(strings.TrimSpace(part)); p != "" && p != "hanzo" {
			out[p] = struct{}{}
		}
	}
	return out
}
