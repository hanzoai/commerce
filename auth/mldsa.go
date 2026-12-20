// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package auth

import (
	"github.com/golang-jwt/jwt"

	"hanzo.ai/authz"
)

// This module reads tokens with golang-jwt v3, which refuses to parse a header
// naming an algorithm it has no method for. authz registers ML-DSA-65 with
// golang-jwt v5 only, so the method is stated here for v3: the signature travels
// as base64url, and the signature check and the signing are authz's.
type mldsa65 struct{}

func init() {
	jwt.RegisterSigningMethod(authz.AlgMLDSA65, func() jwt.SigningMethod { return mldsa65{} })
}

func (mldsa65) Alg() string { return authz.AlgMLDSA65 }

func (mldsa65) Verify(signingString, signature string, key interface{}) error {
	sig, err := jwt.DecodeSegment(signature)
	if err != nil {
		return err
	}
	return authz.SigningMethodMLDSA65.Verify(signingString, sig, key)
}

func (mldsa65) Sign(signingString string, key interface{}) (string, error) {
	sig, err := authz.SigningMethodMLDSA65.Sign(signingString, key)
	if err != nil {
		return "", err
	}
	return jwt.EncodeSegment(sig), nil
}
