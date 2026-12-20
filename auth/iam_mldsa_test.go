// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt"

	"hanzo.ai/commerce/util/test/authtest"
)

const testIssuer = "https://hanzo.ai"

var b64 = base64.RawURLEncoding

// publishing stands up the JWKS an IAM publishes and a client that validates
// against it as a resource server for hanzo-commerce.
func publishing(t *testing.T, keys ...map[string]any) *IAMClient {
	t.Helper()
	c, err := NewIAMClient(&IAMConfig{Issuer: testIssuer, ClientID: "hanzo-commerce", JwksURI: authtest.Publish(t, keys...)})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func claimsFor(exp time.Time) jwt.MapClaims {
	return jwt.MapClaims{
		"iss": testIssuer, "aud": "hanzo-commerce", "sub": "u-1", "owner": "acme",
		"orgs": []map[string]string{{"org": "acme", "role": "owner"}},
		"exp":  exp.Unix(),
	}
}

func TestMLDSAAcceptedThroughAPublishedAKPKey(t *testing.T) {
	key := authtest.Key(t)
	c := publishing(t, authtest.AKP("k1", key))
	got, err := c.ValidateToken(context.Background(), authtest.Sign(t, key, "k1", claimsFor(time.Now().Add(time.Hour))))
	if err != nil {
		t.Fatalf("a token IAM signed was refused: %v", err)
	}
	if got.Owner != "acme" || len(got.Orgs) != 1 || got.Orgs[0].Org != "acme" {
		t.Fatalf("claims came back as %+v", got)
	}
}

func TestMLDSARefusals(t *testing.T) {
	ours, theirs := authtest.Key(t), authtest.Key(t)
	c := publishing(t, authtest.AKP("k1", ours))
	fresh := func() jwt.MapClaims { return claimsFor(time.Now().Add(time.Hour)) }
	good := authtest.Sign(t, ours, "k1", fresh())
	parts := strings.Split(good, ".")
	sig, _ := b64.DecodeString(parts[2])
	if len(sig) != mldsa.MLDSA65SignatureSize {
		t.Fatalf("signature is %d bytes", len(sig))
	}
	forged := b64.EncodeToString([]byte(`{"iss":"https://hanzo.ai","aud":"hanzo-commerce","owner":"admin","exp":99999999999}`))
	retired := b64.EncodeToString([]byte(`{"alg":"MLDSA65","kid":"k1","typ":"JWT"}`))
	none := b64.EncodeToString([]byte(`{"alg":"none","kid":"k1","typ":"JWT"}`))

	cases := map[string]string{
		"a key IAM does not publish": authtest.Sign(t, theirs, "k1", fresh()),
		"a kid IAM does not publish": authtest.Sign(t, ours, "nobody", fresh()),
		"no kid":                     authtest.Sign(t, ours, "", fresh()),
		"a swapped payload":          parts[0] + "." + forged + "." + parts[2],
		"a short signature":          parts[0] + "." + parts[1] + "." + b64.EncodeToString(sig[:len(sig)-1]),
		"a long signature":           parts[0] + "." + parts[1] + "." + b64.EncodeToString(append(append([]byte{}, sig...), 0)),
		"an empty signature":         parts[0] + "." + parts[1] + ".",
		"the retired alg name":       retired + "." + parts[1] + "." + parts[2],
		"alg none":                   none + "." + parts[1] + ".",
		"an expired token":           authtest.Sign(t, ours, "k1", claimsFor(time.Now().Add(-time.Hour))),
		"a token for another client": authtest.Sign(t, ours, "k1", jwt.MapClaims{"iss": testIssuer, "aud": "other-app", "exp": time.Now().Add(time.Hour).Unix()}),
		"an issuer that is not ours": authtest.Sign(t, ours, "k1", jwt.MapClaims{"iss": "https://evil.example", "aud": "hanzo-commerce", "exp": time.Now().Add(time.Hour).Unix()}),
	}
	for name, tok := range cases {
		if _, err := c.ValidateToken(context.Background(), tok); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// A JWK that is not the contract's AKP form resolves to no key: the retired
// MLDSA names and a wrong parameter set never verify.
func TestMLDSAKeysOutsideTheContractResolveToNoKey(t *testing.T) {
	key := authtest.Key(t)
	good := authtest.AKP("k1", key)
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
		if _, err := c.ValidateToken(context.Background(), authtest.Sign(t, key, "k1", claimsFor(time.Now().Add(time.Hour)))); err == nil {
			t.Errorf("a key with %s verified a token", name)
		}
	}
}

// A malformed entry does not take the set down: the token's own kid resolves to a
// usable key or it does not verify.
func TestMLDSAOneBadEntryDoesNotDenyTheSet(t *testing.T) {
	key := authtest.Key(t)
	c := publishing(t, map[string]any{"kty": "AKP", "alg": "ML-DSA-65", "kid": "bad", "pub": "!!"}, authtest.AKP("k1", key))
	if _, err := c.ValidateToken(context.Background(), authtest.Sign(t, key, "k1", claimsFor(time.Now().Add(time.Hour)))); err != nil {
		t.Fatalf("a good key beside a bad one was refused: %v", err)
	}
}

// A classical signature verifies nothing, whichever key IAM's set holds and
// whichever kid the token names. The set carries a valid RSA, EC and OKP key
// beside the AKP key, so a refusal is the verifier's, not the set's.
func TestClassicalSignaturesAreRefused(t *testing.T) {
	pq := authtest.Key(t)
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	edPub, edKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	set := []map[string]any{
		authtest.AKP("pq", pq),
		{"kty": "RSA", "kid": "rsa", "use": "sig", "alg": "RS256",
			"n": b64.EncodeToString(rsaKey.N.Bytes()),
			"e": b64.EncodeToString(big.NewInt(int64(rsaKey.E)).Bytes())},
		{"kty": "EC", "kid": "ec", "use": "sig", "alg": "ES256", "crv": "P-256",
			"x": b64.EncodeToString(ecKey.X.Bytes()), "y": b64.EncodeToString(ecKey.Y.Bytes())},
		{"kty": "OKP", "kid": "ed", "use": "sig", "alg": "EdDSA", "crv": "Ed25519",
			"x": b64.EncodeToString(edPub)},
	}
	c := publishing(t, set...)
	claims := func() jwt.MapClaims { return claimsFor(time.Now().Add(time.Hour)) }
	jws := func(m jwt.SigningMethod, kid string, key any) string {
		tok := jwt.NewWithClaims(m, claims())
		tok.Header["kid"] = kid
		s, err := tok.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	eddsa := func(kid string) string {
		return authtest.Compact(t, map[string]any{"alg": "EdDSA", "kid": kid, "typ": "JWT"}, claims(),
			func(in []byte) []byte { return ed25519.Sign(edKey, in) })
	}

	for kid, byAlg := range map[string]map[string]string{
		"its own kid": {
			"RS256": jws(jwt.SigningMethodRS256, "rsa", rsaKey),
			"RS512": jws(jwt.SigningMethodRS512, "rsa", rsaKey),
			"PS256": jws(jwt.SigningMethodPS256, "rsa", rsaKey),
			"ES256": jws(jwt.SigningMethodES256, "ec", ecKey),
			"EdDSA": eddsa("ed"),
		},
		"the AKP kid": {
			"RS256": jws(jwt.SigningMethodRS256, "pq", rsaKey),
			"ES256": jws(jwt.SigningMethodES256, "pq", ecKey),
			"EdDSA": eddsa("pq"),
			"HS256": jws(jwt.SigningMethodHS256, "pq", pq.PublicKey().Bytes()),
		},
	} {
		for alg, tok := range byAlg {
			if _, err := c.ValidateToken(context.Background(), tok); err == nil {
				t.Errorf("%s naming %s was accepted", alg, kid)
			}
		}
	}

	if _, err := c.ValidateToken(context.Background(), authtest.Sign(t, pq, "pq", claims())); err != nil {
		t.Fatalf("an ML-DSA-65 token beside classical keys was refused: %v", err)
	}
}

// A set holding only classical keys verifies nothing, so an IAM that still
// publishes them cannot make a classical signature good.
func TestAClassicalOnlySetVerifiesNothing(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	c := publishing(t, map[string]any{
		"kty": "RSA", "kid": "rsa", "use": "sig", "alg": "RS256",
		"n": b64.EncodeToString(rsaKey.N.Bytes()),
		"e": b64.EncodeToString(big.NewInt(int64(rsaKey.E)).Bytes()),
	})
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claimsFor(time.Now().Add(time.Hour)))
	tok.Header["kid"] = "rsa"
	signed, err := tok.SignedString(rsaKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ValidateToken(context.Background(), signed); err == nil {
		t.Fatal("an RS256 token verified against an RSA key")
	}
	if _, err := c.ValidateToken(context.Background(), authtest.Sign(t, authtest.Key(t), "rsa", claimsFor(time.Now().Add(time.Hour)))); err == nil {
		t.Fatal("an ML-DSA-65 token verified against an RSA entry")
	}
}

// The runner marker IAM signs reaches the one predicate: a runner names its org
// with the role admin, so without the marker it reads as the org's administrator
// and, in the admin org, as a SuperAdmin.
func TestARunnerMarkReachesTheOnePredicate(t *testing.T) {
	key := authtest.Key(t)
	c := publishing(t, authtest.AKP("k1", key))
	claims := func(withMark bool) jwt.MapClaims {
		m := claimsFor(time.Now().Add(time.Hour))
		m["orgs"] = []map[string]string{{"org": "admin", "role": "owner"}}
		if withMark {
			m["hanzo_runner"] = map[string]string{"for": "acme", "kind": "org", "id": "r-1"}
		}
		return m
	}

	person, err := c.ValidateToken(context.Background(), authtest.Sign(t, key, "k1", claims(false)))
	if err != nil {
		t.Fatal(err)
	}
	if person.Runner != nil || person.Authz().Machine() || !person.Authz().Sudo() {
		t.Fatalf("a person of the admin org reads as runner=%v machine=%v sudo=%v", person.Runner, person.Authz().Machine(), person.Authz().Sudo())
	}

	runner, err := c.ValidateToken(context.Background(), authtest.Sign(t, key, "k1", claims(true)))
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
