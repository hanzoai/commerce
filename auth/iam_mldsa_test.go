// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package auth

import (
	"context"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt"
	"hanzo.ai/authz"
)

const testIssuer = "https://hanzo.ai"

var b64 = base64.RawURLEncoding

// publishing stands up the JWKS an IAM publishes and a client that validates
// against it as a resource server for hanzo-commerce.
func publishing(t *testing.T, keys ...map[string]any) *IAMClient {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
	}))
	t.Cleanup(srv.Close)
	c, err := NewIAMClient(&IAMConfig{Issuer: testIssuer, ClientID: "hanzo-commerce", JwksURI: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func akp(kid string, pk *mldsa.PublicKey) map[string]any {
	j := authz.PublicJWK(kid, pk)
	return map[string]any{"kty": j.Kty, "alg": j.Alg, "use": j.Use, "kid": j.Kid, "pub": j.Pub}
}

func claimsFor(exp time.Time) jwt.MapClaims {
	return jwt.MapClaims{
		"iss": testIssuer, "aud": "hanzo-commerce", "sub": "u-1", "owner": "acme",
		"orgs": []map[string]string{{"org": "acme", "role": "owner"}},
		"exp":  exp.Unix(),
	}
}

// signedMLDSA signs claims the way IAM does: alg ML-DSA-65, the key named by kid.
func signedMLDSA(t *testing.T, key *mldsa.PrivateKey, kid string, c jwt.MapClaims) string {
	t.Helper()
	// authz registers ML-DSA-65 with golang-jwt/v5, not this module's v3, so the
	// compact serialization is assembled by hand: header, payload, signature over both.
	hdr := map[string]any{"alg": authz.AlgMLDSA65, "typ": "JWT"}
	if kid != "" {
		hdr["kid"] = kid
	}
	h, _ := json.Marshal(hdr)
	p, _ := json.Marshal(c)
	in := b64.EncodeToString(h) + "." + b64.EncodeToString(p)
	sig, err := key.Sign(nil, []byte(in), nil)
	if err != nil {
		t.Fatal(err)
	}
	return in + "." + b64.EncodeToString(sig)
}

func newKey(t *testing.T) *mldsa.PrivateKey {
	t.Helper()
	k, err := authz.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestMLDSAAcceptedThroughAPublishedAKPKey(t *testing.T) {
	key := newKey(t)
	c := publishing(t, akp("k1", key.PublicKey()))
	got, err := c.ValidateToken(context.Background(), signedMLDSA(t, key, "k1", claimsFor(time.Now().Add(time.Hour))))
	if err != nil {
		t.Fatalf("a token IAM signed was refused: %v", err)
	}
	if got.Owner != "acme" || len(got.Orgs) != 1 || got.Orgs[0].Org != "acme" {
		t.Fatalf("claims came back as %+v", got)
	}
}

func TestMLDSARefusals(t *testing.T) {
	ours, theirs := newKey(t), newKey(t)
	c := publishing(t, akp("k1", ours.PublicKey()))
	fresh := func() jwt.MapClaims { return claimsFor(time.Now().Add(time.Hour)) }
	good := signedMLDSA(t, ours, "k1", fresh())
	parts := strings.Split(good, ".")
	sig, _ := b64.DecodeString(parts[2])
	if len(sig) != mldsa.MLDSA65SignatureSize {
		t.Fatalf("signature is %d bytes", len(sig))
	}
	forged := b64.EncodeToString([]byte(`{"iss":"https://hanzo.ai","aud":"hanzo-commerce","owner":"admin","exp":99999999999}`))
	retired := b64.EncodeToString([]byte(`{"alg":"MLDSA65","kid":"k1","typ":"JWT"}`))
	none := b64.EncodeToString([]byte(`{"alg":"none","kid":"k1","typ":"JWT"}`))
	hs := b64.EncodeToString([]byte(`{"alg":"HS256","kid":"k1","typ":"JWT"}`))

	cases := map[string]string{
		"a key IAM does not publish": signedMLDSA(t, theirs, "k1", fresh()),
		"a kid IAM does not publish": signedMLDSA(t, ours, "nobody", fresh()),
		"no kid":                     signedMLDSA(t, ours, "", fresh()),
		"a swapped payload":          parts[0] + "." + forged + "." + parts[2],
		"a short signature":          parts[0] + "." + parts[1] + "." + b64.EncodeToString(sig[:len(sig)-1]),
		"a long signature":           parts[0] + "." + parts[1] + "." + b64.EncodeToString(append(append([]byte{}, sig...), 0)),
		"an empty signature":         parts[0] + "." + parts[1] + ".",
		"the retired alg name":       retired + "." + parts[1] + "." + parts[2],
		"alg none":                   none + "." + parts[1] + ".",
		"alg HS256 keyed by the pub": hs + "." + parts[1] + "." + b64.EncodeToString([]byte("x")),
		"an expired token":           signedMLDSA(t, ours, "k1", claimsFor(time.Now().Add(-time.Hour))),
		"a token for another client": signedMLDSA(t, ours, "k1", jwt.MapClaims{"iss": testIssuer, "aud": "other-app", "exp": time.Now().Add(time.Hour).Unix()}),
		"an issuer that is not ours": signedMLDSA(t, ours, "k1", jwt.MapClaims{"iss": "https://evil.example", "aud": "hanzo-commerce", "exp": time.Now().Add(time.Hour).Unix()}),
	}
	for name, tok := range cases {
		if _, err := c.ValidateToken(context.Background(), tok); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// A JWK that is neither the contract's AKP form nor the first spelling whole (kty
// MLDSA, alg MLDSA65, the key in x) resolves to no key: a half-converted entry and
// a wrong parameter set never verify.
func TestMLDSAKeysOutsideTheContractResolveToNoKey(t *testing.T) {
	key := newKey(t)
	good := akp("k1", key.PublicKey())
	for name, mutate := range map[string]func(map[string]any){
		"kty MLDSA":       func(j map[string]any) { j["kty"] = "MLDSA" },
		"alg MLDSA65":     func(j map[string]any) { j["alg"] = "MLDSA65" },
		"no alg":          func(j map[string]any) { delete(j, "alg") },
		"use enc":         func(j map[string]any) { j["use"] = "enc" },
		"field x not pub": func(j map[string]any) { j["x"] = j["pub"]; delete(j, "pub") },
		"short pub":       func(j map[string]any) { j["pub"] = b64.EncodeToString(make([]byte, 1951)) },
	} {
		j := map[string]any{}
		for k, v := range good {
			j[k] = v
		}
		mutate(j)
		c := publishing(t, j)
		if _, err := c.ValidateToken(context.Background(), signedMLDSA(t, key, "k1", claimsFor(time.Now().Add(time.Hour)))); err == nil {
			t.Errorf("a key with %s verified a token", name)
		}
	}
}

// A malformed entry does not take the set down: the token's own kid resolves to a
// usable key or it does not verify.
func TestMLDSAOneBadEntryDoesNotDenyTheSet(t *testing.T) {
	key := newKey(t)
	c := publishing(t, map[string]any{"kty": "AKP", "alg": "ML-DSA-65", "kid": "bad", "pub": "!!"}, akp("k1", key.PublicKey()))
	if _, err := c.ValidateToken(context.Background(), signedMLDSA(t, key, "k1", claimsFor(time.Now().Add(time.Hour)))); err != nil {
		t.Fatalf("a good key beside a bad one was refused: %v", err)
	}
}

// Classical RS256 stays accepted at this stage, through the RSA key IAM still publishes.
func TestRS256StillAccepted(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	c := publishing(t, map[string]any{
		"kty": "RSA", "kid": "r1", "use": "sig", "alg": "RS256",
		"n": b64.EncodeToString(key.N.Bytes()),
		"e": b64.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
	})
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claimsFor(time.Now().Add(time.Hour)))
	tok.Header["kid"] = "r1"
	signed, err := tok.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ValidateToken(context.Background(), signed); err != nil {
		t.Fatalf("an RS256 token was refused at stage 1: %v", err)
	}
}

// RS256 is the one classical algorithm read at this stage: the RSA key signs
// RS384 and RS512 too, and neither is accepted.
func TestOnlyRS256IsClassical(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	c := publishing(t, map[string]any{
		"kty": "RSA", "kid": "r1", "use": "sig", "alg": "RS256",
		"n": b64.EncodeToString(key.N.Bytes()),
		"e": b64.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
	})
	for _, m := range []jwt.SigningMethod{jwt.SigningMethodRS384, jwt.SigningMethodRS512, jwt.SigningMethodPS256} {
		tok := jwt.NewWithClaims(m, claimsFor(time.Now().Add(time.Hour)))
		tok.Header["kid"] = "r1"
		signed, err := tok.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.ValidateToken(context.Background(), signed); err == nil {
			t.Fatalf("a %s token was accepted", m.Alg())
		}
	}
}

// retiredJWK is the entry IAM first published a key as: kty MLDSA, alg MLDSA65, the
// raw public key in x.
func retiredJWK(kid string, pk *mldsa.PublicKey) map[string]any {
	return map[string]any{"kty": "MLDSA", "alg": "MLDSA65", "kid": kid, "x": b64.EncodeToString(pk.Bytes())}
}

// signedRetired signs the first way: header alg MLDSA65, the same ML-DSA-65 over
// the same signing input.
func signedRetired(t *testing.T, key *mldsa.PrivateKey, kid string, c jwt.MapClaims) string {
	t.Helper()
	hdr := map[string]any{"alg": "MLDSA65", "typ": "JWT"}
	if kid != "" {
		hdr["kid"] = kid
	}
	h, _ := json.Marshal(hdr)
	p, _ := json.Marshal(c)
	in := b64.EncodeToString(h) + "." + b64.EncodeToString(p)
	sig, err := key.Sign(nil, []byte(in), nil)
	if err != nil {
		t.Fatal(err)
	}
	return in + "." + b64.EncodeToString(sig)
}

// A token IAM signed under the first spelling stays good for its lifetime, so it
// is read against a key published the first way.
func TestTheRetiredSpellingIsStillRead(t *testing.T) {
	ours, theirs := newKey(t), newKey(t)
	c := publishing(t, retiredJWK("k1", ours.PublicKey()))
	fresh := func() jwt.MapClaims { return claimsFor(time.Now().Add(time.Hour)) }
	got, err := c.ValidateToken(context.Background(), signedRetired(t, ours, "k1", fresh()))
	if err != nil {
		t.Fatalf("a retired-spelling token IAM signed was refused: %v", err)
	}
	if got.Owner != "acme" || len(got.Orgs) != 1 {
		t.Fatalf("claims came back as %+v", got)
	}

	good := signedRetired(t, ours, "k1", fresh())
	parts := strings.Split(good, ".")
	sig, _ := b64.DecodeString(parts[2])
	forged := b64.EncodeToString([]byte(`{"iss":"https://hanzo.ai","aud":"hanzo-commerce","owner":"admin","exp":99999999999}`))
	relabelled := b64.EncodeToString([]byte(`{"alg":"MLDSA65","kid":"k1","typ":"JWT"}`))
	// The registered token's own claims differ from good's, so the payload the
	// relabelled token carries is not the one good's signature covers.
	elsewhere := fresh()
	elsewhere["sub"] = "mallory"
	cases := map[string]string{
		"another key":                   signedRetired(t, theirs, "k1", fresh()),
		"an unpublished kid":            signedRetired(t, ours, "nobody", fresh()),
		"no kid":                        signedRetired(t, ours, "", fresh()),
		"a swapped payload":             parts[0] + "." + forged + "." + parts[2],
		"a short signature":             parts[0] + "." + parts[1] + "." + b64.EncodeToString(sig[:len(sig)-1]),
		"an empty signature":            parts[0] + "." + parts[1] + ".",
		"an expired token":              signedRetired(t, ours, "k1", claimsFor(time.Now().Add(-time.Hour))),
		"a registered token relabelled": relabelled + "." + strings.Split(signedMLDSA(t, ours, "k1", elsewhere), ".")[1] + "." + parts[2],
		"another client's token":        signedRetired(t, ours, "k1", jwt.MapClaims{"iss": testIssuer, "aud": "other-app", "exp": time.Now().Add(time.Hour).Unix()}),
		"an issuer that is not ours":    signedRetired(t, ours, "k1", jwt.MapClaims{"iss": "https://evil.example", "aud": "hanzo-commerce", "exp": time.Now().Add(time.Hour).Unix()}),
	}
	for name, tok := range cases {
		if _, err := c.ValidateToken(context.Background(), tok); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// The runner marker IAM signs reaches the one predicate: a runner names its org
// with the role admin, so without the marker it reads as the org's administrator
// and, in the admin org, as a SuperAdmin.
func TestARunnerMarkReachesTheOnePredicate(t *testing.T) {
	key := newKey(t)
	c := publishing(t, akp("k1", key.PublicKey()))
	claims := func(withMark bool) jwt.MapClaims {
		m := claimsFor(time.Now().Add(time.Hour))
		m["orgs"] = []map[string]string{{"org": "admin", "role": "owner"}}
		if withMark {
			m["hanzo_runner"] = map[string]string{"for": "acme", "kind": "org", "id": "r-1"}
		}
		return m
	}

	person, err := c.ValidateToken(context.Background(), signedMLDSA(t, key, "k1", claims(false)))
	if err != nil {
		t.Fatal(err)
	}
	if person.Runner != nil || person.Authz().Machine() || !person.Authz().Sudo() {
		t.Fatalf("a person of the admin org reads as runner=%v machine=%v sudo=%v", person.Runner, person.Authz().Machine(), person.Authz().Sudo())
	}

	runner, err := c.ValidateToken(context.Background(), signedMLDSA(t, key, "k1", claims(true)))
	if err != nil {
		t.Fatal(err)
	}
	if got := runner.Authz().Runner; got == nil || got.For != "acme" || got.Kind != "org" || got.ID != "r-1" {
		t.Fatalf("the marker reached the predicate as %+v", got)
	}
	if !runner.Authz().Machine() || runner.Authz().Sudo() {
		t.Fatalf("a runner reads as machine=%v sudo=%v", runner.Authz().Machine(), runner.Authz().Sudo())
	}
}
