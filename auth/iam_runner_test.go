// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt"
)

// iamFor stands up a JWKS for one RSA key and an IAM client that verifies against
// it, and returns the client with a function that signs claims as IAM would.
func iamFor(t *testing.T, clientID string, accepted ...string) (*IAMClient, func(jwt.MapClaims) string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	jwks := map[string]any{"keys": []map[string]string{{
		"kty": "RSA", "kid": "k", "use": "sig", "alg": "RS256",
		"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
	}}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jwks)
	}))
	t.Cleanup(srv.Close)
	c, err := NewIAMClient(&IAMConfig{Issuer: "https://hanzo.ai", ClientID: clientID, AcceptedAudiences: accepted, JwksURI: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return c, func(m jwt.MapClaims) string {
		m["iss"] = "https://hanzo.ai"
		m["exp"] = time.Now().Add(time.Hour).Unix()
		tok := jwt.NewWithClaims(jwt.SigningMethodRS256, m)
		tok.Header["kid"] = "k"
		s, err := tok.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
}

// runnerToken is the claim set IAM signs for acme's runner, field for field: the
// org alone in `orgs` with the role admin, no `type`, and the signed marker.
func runnerToken(aud string) jwt.MapClaims {
	return jwt.MapClaims{
		"sub": "acme/acme-runner", "aud": aud, "scope": "runner", "tokenType": "access-token",
		"orgs":         []map[string]string{{"org": "acme", "role": "admin"}},
		"hanzo_runner": map[string]string{"for": "acme", "kind": "org", "id": "reg_x"},
	}
}

// The runner's token names its org with the role admin, which is also a person who
// administers the org; the marker alone tells them apart, so the marker is what
// refuses it, whatever else the token says.
func TestValidateTokenRefusesARunnerToken(t *testing.T) {
	c, sign := iamFor(t, "hanzo-commerce")

	if _, err := c.ValidateToken(context.Background(), sign(runnerToken("hanzo-commerce"))); !errors.Is(err, ErrRunnerToken) {
		t.Fatalf("ValidateToken = %v, want ErrRunnerToken", err)
	}

	// The control: the same claims without the marker are the person who administers
	// acme, and are served as that person. The refusal above is the marker's alone.
	person := runnerToken("hanzo-commerce")
	delete(person, "hanzo_runner")
	claims, err := c.ValidateToken(context.Background(), sign(person))
	if err != nil {
		t.Fatalf("control: the person with the runner's claims is refused: %v", err)
	}
	if !claims.Authz().OrgAdmin("acme") {
		t.Fatalf("control: the person is not acme's admin")
	}
}

// Authz carries the marker, so no reader of OrgAdmin takes a runner for the org's
// administrator even when something other than ValidateToken built the claims.
func TestAuthzCarriesTheRunnerMarker(t *testing.T) {
	raw, err := json.Marshal(runnerToken("hanzo-commerce"))
	if err != nil {
		t.Fatal(err)
	}
	var claims IAMClaims
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatal(err)
	}
	if claims.Runner == nil || claims.Authz().Runner == nil {
		t.Fatalf("the marker was dropped: claims %v, authz %v", claims.Runner, claims.Authz().Runner)
	}
	if claims.Authz().OrgAdmin("acme") {
		t.Fatal("a runner administers acme")
	}
	if !claims.Authz().Machine() {
		t.Fatal("a runner is a person")
	}

	claims.Runner = nil
	if !claims.Authz().OrgAdmin("acme") {
		t.Fatal("control: the same claims without the marker do not administer acme")
	}
}

// A token is for this API when its audience is this API's client id, or one the
// deployment named. Prefixes are not names: "hanzo-git" begins with "hanzo".
func TestValidateTokenAudienceIsExact(t *testing.T) {
	for _, tc := range []struct {
		name      string
		clientID  string
		accepted  []string
		aud       string
		wantValid bool
	}{
		{"the client id", "hanzo-commerce", nil, "hanzo-commerce", true},
		{"a name that extends the client id", "hanzo-commerce", nil, "hanzo-commerce-git", false},
		{"a client id that begins another's name", "hanzo", nil, "hanzo-git", false},
		{"an audience the deployment named", "hanzo-commerce", []string{"hanzo-billing"}, "hanzo-billing", true},
		{"a name that extends a named audience", "hanzo-commerce", []string{"hanzo-billing"}, "hanzo-billing-git", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, sign := iamFor(t, tc.clientID, tc.accepted...)
			_, err := c.ValidateToken(context.Background(), sign(jwt.MapClaims{"sub": "u-1", "aud": tc.aud}))
			if tc.wantValid && err != nil {
				t.Fatalf("aud %q refused: %v", tc.aud, err)
			}
			if !tc.wantValid && !errors.Is(err, ErrInvalidAudience) {
				t.Fatalf("aud %q: %v, want ErrInvalidAudience", tc.aud, err)
			}
		})
	}
}
