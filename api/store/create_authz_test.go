// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/util/bit"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/test/ae"
	"hanzo.ai/commerce/util/test/zipclient"
)

// newStoreAPI wires the store CRUD exactly as the /v1 bundle does — the
// gateway-trust IAMTokenRequired group middleware (which turns the minted
// X-Org-Id / X-User-IsAdmin headers into the request's org + permissions) in
// front of storeApi.Route(api, tokenRequired). This is the real gate POST
// /v1/store passes through.
func newStoreAPI(ctx ae.Context) *zipclient.Client {
	cl := zipclient.New(ctx)
	cl.Use(iammiddleware.IAMTokenRequired())
	Route(cl.Router, middleware.TokenRequired())
	return cl
}

func postStore(cl *zipclient.Client, headers map[string]string) *httptest.ResponseRecorder {
	return postStoreBody(cl, `{"name":"onboarding-store","currency":"eur"}`, headers)
}

func postStoreBody(cl *zipclient.Client, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/store", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return cl.Do(req)
}

// TestCreateStore_OrgAdminOwnOrg is onboarding step 1: an edge-verified ORG
// admin (X-User-IsOrgAdmin=="true") creating a store in ITS OWN org (X-Org-Id) must
// succeed. Before the fix the org owner's permissions carried no WriteStore bit,
// so rest.CheckPermissions("create") 403'd and self-serve onboarding died here.
func TestCreateStore_OrgAdminOwnOrg(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	cl := newStoreAPI(ctx)

	w := postStore(cl, map[string]string{
		iammiddleware.HeaderUserIsOrgAdmin: "true",
		iammiddleware.HeaderUserOwner:      "acme", // HOME org
		"X-Org-Id":                         "acme", // the org acted in, which the edge says they administer
		"X-User-Id":                        "user-acme-owner",
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("org admin create store in own org: got %d, want 201\nbody: %s", w.Code, w.Body.String())
	}
}

// TestCreateStore_NonAdminRefused: an authenticated principal that is NOT an org
// admin (no X-User-IsAdmin) holds no WriteStore bit, so it cannot create a store
// even in its own org.
func TestCreateStore_NonAdminRefused(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	cl := newStoreAPI(ctx)

	w := postStore(cl, map[string]string{
		"X-Org-Id":  "acme",
		"X-User-Id": "user-acme-member",
	})
	if w.Code != http.StatusForbidden {
		t.Fatalf("non-admin create store: got %d, want 403\nbody: %s", w.Code, w.Body.String())
	}
}

// The org-admin bit is the edge's verdict on the org the request ACTS in: both
// edges (middleware.EdgeAuth here, authz/edge behind cloud) strip
// X-User-IsOrgAdmin from every request and write it back only when the signed
// membership set makes the caller an admin of that effective org
// (authz.Claims.OrgAdmin(effective)). So it is honoured in any org it names, home
// or not. Commerce used to also require home == effective, which refused every
// org admin of an org that is not their first one — Carbon District's admin, whose
// home is their personal org, got 403 on their own store list.

func getStores(cl *zipclient.Client, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/store", nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return cl.Do(req)
}

// An admin of carbon, whose home org is their personal org, lists carbon's stores.
func TestListStores_OrgAdminOfANonHomeOrg(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	cl := newStoreAPI(ctx)

	w := getStores(cl, map[string]string{
		iammiddleware.HeaderUserIsOrgAdmin: "true",
		iammiddleware.HeaderUserOwner:      "personal", // HOME org
		"X-Org-Id":                         "carbon",   // the org acted in, where they are admin
		"X-User-Id":                        "user-carbon-admin",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("org admin of a non-home org lists its stores: got %d, want 200\nbody: %s", w.Code, w.Body.String())
	}
}

// The same caller without the edge's org-admin verdict for carbon (a plain member
// of it) is refused: the selection alone confers nothing.
func TestListStores_MemberOfANonHomeOrgRefused(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	cl := newStoreAPI(ctx)

	w := getStores(cl, map[string]string{
		iammiddleware.HeaderUserOwner: "personal",
		"X-Org-Id":                    "carbon",
		"X-User-Id":                   "user-carbon-member",
	})
	if w.Code != http.StatusForbidden {
		t.Fatalf("member of a non-home org lists its stores: got %d, want 403\nbody: %s", w.Code, w.Body.String())
	}
}

// The org-admin verdict grants the org-scoped merchant bits and never
// permission.Admin, the money/platform authority, in a home or a non-home org.
func TestOrgAdminVerdictNeverGrantsAdmin(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	cl := zipclient.New(ctx)
	cl.Use(iammiddleware.IAMTokenRequired())
	cl.Router.Raw(http.MethodGet, "/perms", func(c *zip.Ctx) error {
		p, _ := c.Locals("permissions").(bit.Field)
		if p.Has(permission.Admin) {
			return c.String(http.StatusOK, "admin")
		}
		if !p.Has(permission.ReadStore) {
			return c.String(http.StatusOK, "no-store")
		}
		return c.String(http.StatusOK, "merchant")
	})

	for _, home := range []string{"carbon", "personal"} {
		req := httptest.NewRequest(http.MethodGet, "/perms", nil)
		req.Header.Set(iammiddleware.HeaderUserIsOrgAdmin, "true")
		req.Header.Set(iammiddleware.HeaderUserOwner, home)
		req.Header.Set("X-Org-Id", "carbon")
		req.Header.Set("X-User-Id", "user-carbon-admin")
		w := cl.Do(req)
		if got := w.Body.String(); got != "merchant" {
			t.Fatalf("org admin of carbon (home %q): permissions read %q, want merchant bits without Admin", home, got)
		}
	}
}

// The storefront's read key is minted by the shop's own admin, and by nobody
// else in the shop: the storefront cannot show a catalogue without it.
func TestStorefrontKey_TheShopsAdminMintsIt(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	cl := newStoreAPI(ctx)
	mint := func(headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/store/token", nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		return cl.Do(req)
	}
	member := map[string]string{"X-Org-Id": "acme", "X-User-Id": "user-acme-member"}
	if w := mint(member); w.Code != http.StatusForbidden {
		t.Fatalf("a member mints the key: %d %s", w.Code, w.Body.String())
	}
	admin := map[string]string{iammiddleware.HeaderUserIsOrgAdmin: "true", "X-Org-Id": "acme", "X-User-Id": "user-acme-owner"}
	if w := mint(admin); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"token"`) {
		t.Fatalf("the shop's admin mints the key: %d %s", w.Code, w.Body.String())
	}
}
