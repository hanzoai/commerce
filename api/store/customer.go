// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"crypto/sha256"
	"encoding/binary"
	"slices"
	"strings"
	"time"

	"hanzo.ai/authz"
	"zap-proto.io/zip"

	"hanzo.ai/commerce/auth"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/util/json/http"
)

// StoreCustomerDTO is the signed-in shopper as @hanzo/commerce-sdk reads it.
type StoreCustomerDTO struct {
	ID        string `json:"id"`
	Email     string `json:"email"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Phone     string `json:"phone"`
}

// getStoreCustomer handles GET /store/customers/me: the customer of the IAM
// subject in this storefront's org, created on the first visit.
func getStoreCustomer(c *zip.Ctx) error {
	setCartNoStoreHeaders(c)
	org := middleware.GetOrganization(c)
	claims := iammiddleware.Shopper(c)
	if claims == nil || !isShopperOf(claims, org.Name) {
		return http.Fail(c, 401, "Sign in to this store", nil)
	}
	email := strings.ToLower(strings.TrimSpace(claims.Email))
	if email == "" {
		return http.Fail(c, 403, "This sign-in carries no email address", nil)
	}
	usr, err := findOrCreateCustomer(orgNamespacedDB(c), claims.Subject, email, claims.EmailVerified)
	if err != nil {
		return http.Fail(c, 500, "Could not load your account", err)
	}
	return http.Render(c, 200, map[string]any{"customer": StoreCustomerDTO{
		ID:        usr.Id(),
		Email:     usr.Email,
		FirstName: usr.FirstName,
		LastName:  usr.LastName,
		Phone:     usr.Phone,
	}})
}

// isShopperOf reports whether claims are a current token of org's storefront.
//
// A shopper's account lives outside the store's own org: an account inside it is a
// member of the shop's staff to every other service that reads its token. Such a
// token means the application was registered in the wrong org, and signs in nobody.
func isShopperOf(claims *authz.Claims, org string) bool {
	return claims.Issuer == auth.Issuer() &&
		claims.ExpiresAt != nil && claims.ExpiresAt.After(time.Now()) &&
		slices.ContainsFunc(claims.Audience, func(a string) bool {
			return iammiddleware.Application(claims, a) == org+"-store"
		}) &&
		claims.Home() != org
}

// requestShopper is the subject of the signed-in shopper of this storefront, "" for
// anyone else.
func requestShopper(c *zip.Ctx) string {
	claims := iammiddleware.Shopper(c)
	org, ok := middleware.GetOrganizationOK(c)
	if claims == nil || !ok || org == nil || !isShopperOf(claims, org.Name) {
		return ""
	}
	return claims.Subject
}

// findOrCreateCustomer is the one customer of an IAM subject in db's org.
//
// A record the shop already holds for the address is claimed only when IAM has
// verified the address and no other subject holds it. A new record's key is the
// subject's, so two first visits at once write one record.
func findOrCreateCustomer(db *datastore.Datastore, subject, email string, verified bool) (*user.User, error) {
	usr := user.New(db)
	if ok, err := usr.Query().Filter("Subject=", subject).Get(); err != nil || ok {
		return usr, err
	}
	if verified {
		known := user.New(db)
		ok, err := known.Query().Filter("Email=", email).Get()
		if err != nil {
			return nil, err
		}
		if ok && known.Subject == "" {
			known.Subject = subject
			return known, known.Put()
		}
	}
	sum := sha256.Sum256([]byte(subject))
	id := int64(binary.BigEndian.Uint64(sum[:8]) >> 1)
	usr = user.New(db)
	usr.SetKey(db.NewKey(usr.Kind(), "", id, nil))
	usr.Subject = subject
	usr.Email = email
	usr.Enabled = true
	return usr, usr.Put()
}
