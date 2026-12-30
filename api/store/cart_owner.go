// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"strings"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/models/cart"
	"hanzo.ai/commerce/models/organization"
)

// A cart holds an email and addresses, so the cart id alone is not a credential.
// At creation the cart is bound to its owner: the signed-in customer, or the
// holder of a 256-bit guest secret issued once, in the X-Cart-Token response
// header and in an HttpOnly cookie. Only the secret's SHA-256 is stored. Every
// read and write of a cart presents the owner credential; anyone else, and
// every cart that has no owner, gets 404, the answer for a cart that is not
// there.
const (
	cartTokenHeader = "X-Cart-Token"
	cartTokenCookie = "cart_token"

	cartMetaOwnerHash = "_owner_hash"
	cartMetaOwnerUser = "_owner_user"
)

func hashCartToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

func newCartToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// requestCartToken is the guest secret the caller presents: the header, else the cookie.
func requestCartToken(c *zip.Ctx) string {
	if t := strings.TrimSpace(c.Header(cartTokenHeader)); t != "" {
		return t
	}
	for _, part := range strings.Split(c.Header("Cookie"), ";") {
		if k, v, ok := strings.Cut(strings.TrimSpace(part), "="); ok && k == cartTokenCookie {
			return v
		}
	}
	return ""
}

// requestCartUser is the signed-in customer, "" for a guest.
func requestCartUser(c *zip.Ctx) string {
	if !iammiddleware.IsIAMAuthenticated(c) {
		return ""
	}
	return strings.TrimSpace(iammiddleware.GetIAMClaims(c).Subject)
}

// bindCartOwner records who owns car and, for a guest, returns the secret to hand
// back. A signed-in customer gets no secret: their identity is the credential.
func bindCartOwner(c *zip.Ctx, car *cart.Cart) (token string, err error) {
	ensureCartMeta(car)
	if u := requestCartUser(c); u != "" {
		car.Metadata[cartMetaOwnerUser] = u
		return "", nil
	}
	token, err = newCartToken()
	if err != nil {
		return "", err
	}
	car.Metadata[cartMetaOwnerHash] = hashCartToken(token)
	return token, nil
}

func issueCartToken(c *zip.Ctx, token string) {
	if token == "" {
		return
	}
	c.SetHeader(cartTokenHeader, token)
	c.SetHeader("Set-Cookie", cartTokenCookie+"="+token+"; Path=/; Max-Age=2592000; HttpOnly; Secure; SameSite=Lax")
}

// ownsCart reports whether the caller holds car's credential.
func ownsCart(c *zip.Ctx, car *cart.Cart) bool {
	if u, _ := car.Metadata[cartMetaOwnerUser].(string); u != "" {
		return requestCartUser(c) == u
	}
	want, _ := car.Metadata[cartMetaOwnerHash].(string)
	if want == "" {
		return false
	}
	got := requestCartToken(c)
	if got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(hashCartToken(got)), []byte(want)) == 1
}

// findOwnedCart is findOrgCart for a request: the cart is found in the caller's
// org and the caller owns it, or it is not found.
func findOwnedCart(c *zip.Ctx, org *organization.Organization, cartID string) (*cart.Cart, *datastore.Datastore, bool) {
	car, db, ok := findOrgCart(c.Context(), org, cartID)
	if !ok || !ownsCart(c, car) {
		return nil, db, false
	}
	settleCart(c.Context(), db, car)
	return car, db, true
}

// OwnsCart is the org's cart of that id, if the caller holds its credential.
func OwnsCart(c *zip.Ctx, org *organization.Organization, cartID string) (*cart.Cart, bool) {
	car, _, ok := findOwnedCart(c, org, cartID)
	return car, ok
}
