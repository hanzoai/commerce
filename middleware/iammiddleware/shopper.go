// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package iammiddleware

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"

	"hanzo.ai/authz"
	"zap-proto.io/zip"

	pkgAuth "hanzo.ai/commerce/pkg/auth"
)

// storeAudienceSuffix ends the client id of a storefront's IAM application,
// <org>-store. A token issued to such an application is a shopper's.
const storeAudienceSuffix = "-store"

const localShopper = "shopper"

// shopperIssuer is the one issuer a shopper signs in with: the host's IAM.
var shopperIssuer = "https://hanzo.ai"

// SetShopperIssuer names it, once, at boot. "" leaves Hanzo's own.
func SetShopperIssuer(issuer string) {
	if issuer != "" {
		shopperIssuer = issuer
	}
}

// ShopperIssuer is that issuer.
func ShopperIssuer() string { return shopperIssuer }

// Shopper returns the signed-in shopper's verified claims, or nil.
//
// A shopper is not a member of the merchant: IAMTokenRequired never marks one
// as an authenticated principal, so every merchant route refuses the token, and
// only the storefront's customer routes read it.
func Shopper(c *zip.Ctx) *authz.Claims {
	claims, _ := c.Locals(localShopper).(*authz.Claims)
	return claims
}

// Application is the client id an audience of claims names. IAM mints
// <client>-org-<org> for an application shared between orgs, <org> being the
// signed-in person's own.
func Application(claims *authz.Claims, audience string) string {
	return strings.TrimSuffix(audience, "-org-"+claims.Home())
}

// shopperClaims reads the claims of the request's bearer when it was issued to a
// storefront application.
//
// It verifies nothing. The identity edge (cloud, the gateway or EdgeAuth) has
// already verified the signature of the token it minted X-User-Id from, so the
// claims are read only when the token's subject is that user.
func shopperClaims(c *zip.Ctx) *authz.Claims {
	user := c.Header(pkgAuth.HeaderUserID)
	tok, ok := strings.CutPrefix(c.Header("Authorization"), "Bearer ")
	parts := strings.Split(strings.TrimSpace(tok), ".")
	if user == "" || !ok || len(parts) != 3 {
		return nil
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil
	}
	claims := &authz.Claims{}
	if json.Unmarshal(payload, claims) != nil || claims.Subject != user {
		return nil
	}
	if !slices.ContainsFunc(claims.Audience, func(a string) bool { return strings.HasSuffix(Application(claims, a), storeAudienceSuffix) }) {
		return nil
	}
	return claims
}
