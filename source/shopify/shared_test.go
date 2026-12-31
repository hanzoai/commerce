// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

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
