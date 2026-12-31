package store

import (
	"errors"
	"slices"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/mixin"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/util/json/http"
	"hanzo.ai/commerce/util/permission"
)

// A storefront key is an access token carrying ONLY permission.Published, the
// least-privilege key a logged-out shopper's storefront uses to read the org's
// published catalog. It is org-bound (signed by the org's own SecretKey, subject
// = org id), so unlike the shared service token it can NEVER act on another
// tenant and carries no write/admin scope.
//
// Each application of an org that serves a storefront holds its own
// (?application=<slug>; none is the org's first): minting replaces that
// application's key and no other, and revoking ends that one. A key is not
// bound to a store: the catalogue is the org's, and its stores share it.
//
// Admin-gated (middleware.TokenRequired on the route, RequireAdmin here): only an
// org admin — or the platform service token scoped to this org via X-Org-Id — may
// manage its own org's keys. The caller stores a minted key in KMS and injects it
// as HANZO_COMMERCE_STOREFRONT_TOKEN on the storefront deployment.

var errNoStorefrontKey = errors.New("no storefront key for this application")

// storefrontKeys admits an org admin and names the application asked about.
func storefrontKeys(c *zip.Ctx) (org *organization.Organization, application, name string, ok bool) {
	// Authoritative admin gate. The route's TokenRequired(Admin) NO-OPS on the
	// IAM path (EdgeAuth/gateway-minted identity), so enforce admin here the same
	// way the money handlers do — IAM-aware, fail-closed. RequireAdmin renders
	// the rejection itself.
	if !middleware.RequireAdmin(c) {
		return nil, "", "", false
	}
	org, found := middleware.GetOrganizationOK(c)
	if !found || org == nil {
		_ = http.Fail(c, 400, "organization required", errors.New("no organization in context"))
		return nil, "", "", false
	}
	application = c.Query("application")
	name, valid := organization.StorefrontKeyName(application)
	if !valid {
		_ = http.Fail(c, 400, "application must be a lower-case slug", errors.New("bad application name"))
		return nil, "", "", false
	}
	return org, application, name, true
}

// changeKeys applies change to the stored org and writes it only while it is
// still the one read, so two applications' keys minted at once are both kept.
func changeKeys(org *organization.Organization, change func(*organization.Organization) error) error {
	for range mixin.Rounds() {
		stored := organization.New(org.Datastore())
		if err := stored.GetById(org.Id()); errors.Is(err, datastore.ErrNoSuchEntity) {
			if err := change(org); err != nil {
				return err
			}
			return org.Put()
		} else if err != nil {
			return err
		}
		if err := change(stored); err != nil {
			return err
		}
		if ok, err := stored.Swap(); err != nil || ok {
			return err
		}
	}
	return errors.New("storefront keys changed under too many writers, try again")
}

func mintStorefrontToken(c *zip.Ctx) error {
	org, application, name, ok := storefrontKeys(c)
	if !ok {
		return nil
	}
	var token string
	if err := changeKeys(org, func(o *organization.Organization) error {
		o.RemoveToken(name)
		token = o.AddToken(name, permission.Published)
		return nil
	}); err != nil {
		return http.Fail(c, 500, "failed to persist storefront token", err)
	}
	return http.Render(c, 200, map[string]any{"status": "ok", "org": org.Name, "application": application, "token": token})
}

// listStorefrontTokens: the applications holding a key. A key is shown only
// when it is minted.
func listStorefrontTokens(c *zip.Ctx) error {
	if !middleware.RequireAdmin(c) {
		return nil
	}
	org, found := middleware.GetOrganizationOK(c)
	if !found || org == nil {
		return http.Fail(c, 400, "organization required", errors.New("no organization in context"))
	}
	stored := organization.New(org.Datastore())
	if err := stored.GetById(org.Id()); errors.Is(err, datastore.ErrNoSuchEntity) {
		stored = org
	} else if err != nil {
		return http.Fail(c, 500, "failed to read storefront tokens", err)
	}
	return http.Render(c, 200, map[string]any{"org": org.Name, "applications": stored.StorefrontApplications()})
}

func revokeStorefrontToken(c *zip.Ctx) error {
	org, application, name, ok := storefrontKeys(c)
	if !ok {
		return nil
	}
	err := changeKeys(org, func(o *organization.Organization) error {
		if !slices.Contains(o.StorefrontApplications(), application) {
			return errNoStorefrontKey
		}
		o.RemoveToken(name)
		return nil
	})
	if errors.Is(err, errNoStorefrontKey) {
		return http.Fail(c, 404, err.Error(), err)
	}
	if err != nil {
		return http.Fail(c, 500, "failed to revoke storefront token", err)
	}
	return http.Render(c, 200, map[string]any{"status": "ok", "org": org.Name, "application": application})
}
