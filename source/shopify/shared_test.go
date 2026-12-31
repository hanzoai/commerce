// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
)

// With one application for every organization the token's owner is the
// application's: who may act is what `orgs` says of the shop's organization.
func TestASharedApplicationAuthorizesByMembership(t *testing.T) {
	h := newReadOnlyHarness(t, []string{"read_products"})
	h.iam.appOrg, h.iam.also = "hanzo", [][2]string{{secondOrg, "owner"}}
	code, page := h.link()
	if code != http.StatusOK || !slices.Equal(offered(page), []string{roOrg, secondOrg}) {
		t.Fatalf("= %d, offered %v", code, offered(page))
	}
	h.confirm(page)

	as := func(staff, method, path string) (int, string) {
		tok, err := shopify.SignSessionToken(shopify.SessionClaims{Issuer: "https://" + roShop + "/admin", Dest: "https://" + roShop,
			Audience: roClientID, Subject: staff, Exp: h.at.Unix() + 60, Nbf: h.at.Unix()}, roClientSecret)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, "/v1/source/shopify"+path, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+tok)
		return h.do(req)
	}
	// The person who connected it, as their Shopify user.
	if code, body := as("42", http.MethodGet, "/app/overview"); code != http.StatusOK {
		t.Fatalf("the administrator = %d %s", code, body)
	}
	// Another staff member of the shop, who has not signed in to Hanzo.
	for _, route := range [][2]string{{http.MethodGet, "/app/overview"}, {http.MethodPost, "/pixel"}, {http.MethodDelete, "/pixel"}} {
		if code, body := as("77", route[0], route[1]); code != http.StatusForbidden || strings.Contains(body, roOrg) {
			t.Fatalf("%v by a stranger = %d %s", route, code, body)
		}
	}
	if code, body := as("77", http.MethodPost, "/session"); code != http.StatusOK || strings.Contains(body, roOrg) || !strings.Contains(body, `"signIn":true`) {
		t.Fatalf("session = %d %s", code, body)
	}
	// The sign-in ends with its time.
	later := h.at.Add(25 * time.Hour)
	h.svc.Now = func() time.Time { return later }
	h.at = later
	if code, _ := as("42", http.MethodGet, "/app/overview"); code != http.StatusForbidden {
		t.Fatalf("a day later = %d", code)
	}
}

// The staff routes called with the app's own token go by the role in the
// organization asked for, whatever the edge's headers say.
func TestStaffRoutesGoByTheRoleInTheOrganization(t *testing.T) {
	e := newShopEnv(t, hub.SyncIngestOnly)
	staff := e.app.Group("/staff")
	staff.Use(middleware.RequestContext())
	hub.MountRoutes(staff, hub.NewEngine())
	bearer := func(orgs ...map[string]any) string {
		claims, _ := json.Marshal(map[string]any{"aud": "hanzo-shopify", "sub": "usr_1", "owner": "hanzo", "orgs": orgs})
		enc := base64.RawURLEncoding.EncodeToString
		return enc([]byte(`{"alg":"ML-DSA-65"}`)) + "." + enc(claims) + ".sig"
	}
	ask := func(token string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, "/staff/sources", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		for k, v := range map[string]string{"X-Org-Id": roOrg, "X-User-Id": "usr_1", "X-User-Owner": "hanzo", "X-User-IsOrgAdmin": "true"} {
			req.Header.Set(k, v)
		}
		res, err := e.app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	org := func(name, role string) map[string]any { return map[string]any{"org": name, "role": role} }
	for name, token := range map[string]string{
		"not a member": bearer(org("hanzo", "member"), org(secondOrg, "owner")),
		"a member":     bearer(org(secondOrg, "owner"), org(roOrg, "member")),
	} {
		if code, body := ask(token); code != http.StatusForbidden || strings.Contains(body, roShop) {
			t.Fatalf("%s = %d %s", name, code, body)
		}
	}
	for _, role := range []string{"admin", "owner"} {
		if code, body := ask(bearer(org("hanzo", "member"), org(roOrg, role))); code != http.StatusOK {
			t.Fatalf("%s = %d %s", role, code, body)
		}
	}
}
