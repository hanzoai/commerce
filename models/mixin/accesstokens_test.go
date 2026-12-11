// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package mixin

import (
	"testing"

	"hanzo.ai/commerce/types/accesstoken"
	"hanzo.ai/commerce/util/permission"
)

type stubEntity struct {
	Entity
	id string
}

func (s *stubEntity) Id() string           { return s.id }
func (s *stubEntity) Kind() string         { return "organization" }
func (s *stubEntity) GetById(string) error { return nil }

func TestAccessTokensGetTokenMatchesAnyActiveSameNameEntry(t *testing.T) {
	at := &AccessTokens{
		SecretKey: []byte("test-secret-key"),
	}
	at.Init(&stubEntity{id: "org_1"})

	first := at.AddToken("storefront", permission.Published)
	second := at.AddToken("storefront", permission.Published)

	// Both entries exist in Tokens; the newer second token must match rather than
	// failing early on the first entry's JTI mismatch.
	if _, err := at.GetToken(second); err != nil {
		t.Fatalf("GetToken(second) returned %v, want nil", err)
	}
	if _, err := at.GetToken(first); err != nil {
		t.Fatalf("GetToken(first) returned %v, want nil", err)
	}

	// After rotating out old entries and adding a fresh token, the revoked token
	// must fail with ErrorExpiredToken while the current token succeeds.
	at.RemoveToken("storefront")
	current := at.AddToken("storefront", permission.Published)
	if _, err := at.GetToken(current); err != nil {
		t.Fatalf("GetToken(current) returned %v, want nil", err)
	}
	if _, err := at.GetToken(first); err != ErrorExpiredToken {
		t.Fatalf("GetToken(revoked) = %v, want ErrorExpiredToken", err)
	}
	if _, err := at.GetToken(accesstoken.New("unknown", "org_1", permission.Published).Encode(at.SecretKey)); err != TokenNotFound {
		t.Fatalf("GetToken(unknown) = %v, want TokenNotFound", err)
	}
}
