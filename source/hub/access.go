// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package hub

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/authz"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/mixin"
	pkgAuth "hanzo.ai/commerce/pkg/auth"
)

// Who may act on a connected shop is decided by the person's role in the shop's
// organization, as the signed `orgs` claim states it. The token's `owner` says
// nothing: with one application for every organization it is the application's.

// Administers are the organizations of claims the person owns or administers.
func Administers(claims *authz.Claims) []string {
	out := []string{}
	for _, m := range claims.Orgs {
		if m.Org != "" && m.Org != authz.AdminOrg && !authz.IsDirectory(m.Org) && m.Role.Admits(authz.Write) && !slices.Contains(out, m.Org) {
			out = append(out, m.Org)
		}
	}
	return out
}

// AppClient is the IAM application the Shopify app signs its staff in with.
var AppClient = "hanzo-shopify"

// appStaff holds a request made with the app's own token to the role its bearer
// has in the organization being acted on. The token was verified at the edge,
// which minted X-User-Id from it; its claims are read only when they are that
// user's.
func appStaff() zip.Handler {
	return zip.Handler(func(c *zip.Ctx) error {
		claims := bearer(c)
		if claims == nil || !slices.Contains(claims.Audience, AppClient) {
			return c.Next()
		}
		if claims.Subject != c.Header(pkgAuth.HeaderUserID) || !slices.Contains(Administers(claims), ResolveRequestOrg(c)) {
			return c.JSON(http.StatusForbidden, map[string]any{"message": "Forbidden"})
		}
		return c.Next()
	})
}

func bearer(c *zip.Ctx) *authz.Claims {
	tok, ok := strings.CutPrefix(c.Header("Authorization"), "Bearer ")
	parts := strings.Split(strings.TrimSpace(tok), ".")
	if !ok || len(parts) != 3 {
		return nil
	}
	body, err := base64.RawURLEncoding.DecodeString(parts[1])
	claims := &authz.Claims{}
	if err != nil || json.Unmarshal(body, claims) != nil {
		return nil
	}
	return claims
}

// StaffTime is the longest one Hanzo sign-in lets a Shopify user act; the IAM
// token's own expiry ends it sooner.
const StaffTime = 24 * time.Hour

// StaffSignIn is a Shopify user of a shop, signed in to Hanzo as somebody who
// administers an organization: what a request with only their Shopify session
// token is allowed by. It is a copy of what `orgs` said at sign-in, so a role
// removed in IAM ends access when it runs out.
type StaffSignIn struct {
	mixin.Model[StaffSignIn]

	Shop   string    `json:"shop"`
	App    string    `json:"app"`
	Staff  string    `json:"staff"` // Shopify's user
	OrgId  string    `json:"orgId"`
	Person string    `json:"person"` // IAM's subject
	Until  time.Time `json:"until"`
}

func (s *StaffSignIn) Load(ps []datastore.Property) error  { return datastore.LoadStruct(s, ps) }
func (s *StaffSignIn) Save() ([]datastore.Property, error) { return datastore.SaveStruct(s) }

func staffSignIn(ctx context.Context, shop, app, staff string) (*StaffSignIn, datastore.Key, string) {
	db := SystemDB(ctx)
	s := new(StaffSignIn)
	s.Init(db)
	s.UseStringKey = true
	sum := sha256.Sum256([]byte(shop + "\x00" + app + "\x00" + staff))
	id := "ssi_" + hex.EncodeToString(sum[:16])
	return s, db.NewKey(s.Kind(), id, 0, nil), id
}

// SignInStaff records that staff of shop signed in as person for org, until
// until or StaffTime from now, whichever is sooner.
func SignInStaff(ctx context.Context, shop, app, staff, org, person string, now, until time.Time) error {
	if staff == "" {
		return errors.New("source: no shop user to sign in")
	}
	s, _, id := staffSignIn(ctx, shop, app, staff)
	s.SetId(id)
	if limit := now.Add(StaffTime); until.IsZero() || until.After(limit) {
		until = limit
	}
	s.Shop, s.App, s.Staff, s.OrgId, s.Person, s.Until = shop, app, staff, org, person, until.UTC()
	return s.Put()
}

// StaffMay reports whether staff of shop is signed in for org now.
func StaffMay(ctx context.Context, shop, app, staff, org string, now time.Time) (bool, error) {
	s, key, _ := staffSignIn(ctx, shop, app, staff)
	if err := s.Get(key); err != nil {
		if errors.Is(err, datastore.ErrNoSuchEntity) {
			return false, nil
		}
		return false, err
	}
	return s.OrgId == org && org != "" && now.Before(s.Until), nil
}
