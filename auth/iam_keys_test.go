// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// A token that names no issuer, or the right host under another scheme, is not the
// configured issuer's: the comparison is exact and an absent claim matches nothing.
func TestOnlyTheConfiguredIssuerIsTrusted(t *testing.T) {
	key := newKey(t)
	c := publishing(t, akp("k1", key.PublicKey()))
	for name, iss := range map[string]any{"no iss": nil, "an empty iss": "", "another scheme": "http://hanzo.ai", "a trailing slash": "https://hanzo.ai/"} {
		claims := claimsFor(time.Now().Add(time.Hour))
		delete(claims, "iss")
		if iss != nil {
			claims["iss"] = iss
		}
		if _, err := c.ValidateToken(context.Background(), signedMLDSA(t, key, "k1", claims)); !errors.Is(err, ErrInvalidIssuer) {
			t.Errorf("%s: %v, want ErrInvalidIssuer", name, err)
		}
	}
}

// IAM publishes a key before it signs with it, so a token naming a kid the cached
// set lacks asks IAM again. It asks at most once per floor, so a token naming a
// kid IAM never publishes cannot make a request per call.
func TestAKeyPublishedAfterTheFirstReadIsReadOncePastTheFloor(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out the ten second refetch floor")
	}
	first, second := newKey(t), newKey(t)
	var (
		hits atomic.Int32
		set  atomic.Pointer[[]map[string]any]
	)
	published := []map[string]any{akp("k1", first.PublicKey())}
	set.Store(&published)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": *set.Load()})
	}))
	t.Cleanup(srv.Close)
	c, err := NewIAMClient(&IAMConfig{Issuer: testIssuer, ClientID: "hanzo-commerce", JwksURI: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tok := signedMLDSA(t, second, "k2", claimsFor(time.Now().Add(time.Hour)))

	if _, err := c.ValidateToken(ctx, signedMLDSA(t, first, "k1", claimsFor(time.Now().Add(time.Hour)))); err != nil {
		t.Fatalf("a token under a published key: %v", err)
	}
	both := []map[string]any{akp("k1", first.PublicKey()), akp("k2", second.PublicKey())}
	set.Store(&both)

	for range 5 {
		if _, err := c.ValidateToken(ctx, tok); err == nil {
			t.Fatal("a key published after the read verified inside the floor")
		}
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("IAM was asked %d times inside the floor, want 1", n)
	}

	time.Sleep(10500 * time.Millisecond)
	if _, err := c.ValidateToken(ctx, tok); err != nil {
		t.Fatalf("a key IAM published was not read once the floor passed: %v", err)
	}
	if n := hits.Load(); n != 2 {
		t.Fatalf("IAM was asked %d times, want 2", n)
	}
}
