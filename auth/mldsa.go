// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package auth

import (
	"errors"

	"github.com/golang-jwt/jwt"

	"hanzo.ai/authz"
)

// retiredAlg is the `alg` IAM signed ML-DSA-65 tokens under before the registered
// JOSE name. Tokens carrying it are live for up to their lifetime after IAM
// switches, so they are read, verification only, until then. The signature is the
// same ML-DSA-65 over the same signing input; only the labels differ.
const retiredAlg = "MLDSA65"

// This module reads tokens with golang-jwt v3, which refuses to parse a header
// naming an algorithm it has no method for. authz registers ML-DSA-65 with
// golang-jwt v5 only, so the method is stated here for v3: the signature travels
// as base64url, and the signature check and the signing are authz's.
type mldsa65 struct{ alg string }

func init() {
	for _, alg := range []string{authz.AlgMLDSA65, retiredAlg} {
		jwt.RegisterSigningMethod(alg, func() jwt.SigningMethod { return mldsa65{alg} })
	}
}

func (m mldsa65) Alg() string { return m.alg }

func (mldsa65) Verify(signingString, signature string, key interface{}) error {
	sig, err := jwt.DecodeSegment(signature)
	if err != nil {
		return err
	}
	return authz.SigningMethodMLDSA65.Verify(signingString, sig, key)
}

func (m mldsa65) Sign(signingString string, key interface{}) (string, error) {
	if m.alg == retiredAlg {
		return "", errors.New("auth: the retired alg is verified, never signed")
	}
	sig, err := authz.SigningMethodMLDSA65.Sign(signingString, key)
	if err != nil {
		return "", err
	}
	return jwt.EncodeSegment(sig), nil
}
