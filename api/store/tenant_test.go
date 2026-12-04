// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/test/ae"
	"hanzo.ai/commerce/util/test/zipclient"
)

// The callers a store meets, as the identity edge describes them: the org's owner
// (carbon is their home org), an admin of carbon whose home is their own personal
// org, a plain member of carbon, carbon's storefront, and the admin of an
// unrelated org.
var (
	carbonOwner = map[string]string{
		iammiddleware.HeaderUserIsOrgAdmin: "true",
		iammiddleware.HeaderUserOwner:      "carbon",
		"X-Org-Id":                         "carbon",
		"X-User-Id":                        "user-carbon-owner",
	}
	carbonAdmin = map[string]string{
		iammiddleware.HeaderUserIsOrgAdmin: "true",
		iammiddleware.HeaderUserOwner:      "personal",
		"X-Org-Id":                         "carbon",
		"X-User-Id":                        "user-carbon-admin",
	}
	carbonMember = map[string]string{
		iammiddleware.HeaderUserOwner: "personal",
		"X-Org-Id":                    "carbon",
		"X-User-Id":                   "user-carbon-member",
	}
	// carbon's storefront: it holds the Published bit and reads what it sells.
	carbonStorefront = map[string]string{
		iammiddleware.HeaderUserPermissions: strconv.FormatInt(int64(permission.Published), 10),
		"X-Org-Id":                          "carbon",
		"X-User-Id":                         "carbon-storefront",
	}
	acmeAdmin = map[string]string{
		iammiddleware.HeaderUserIsOrgAdmin: "true",
		iammiddleware.HeaderUserOwner:      "acme",
		"X-Org-Id":                         "acme",
		"X-User-Id":                        "user-acme-owner",
	}
)

func serveAs(cl *zipclient.Client, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return cl.Do(req)
}

func expectStatus(t *testing.T, who, what string, w *httptest.ResponseRecorder, want int) {
	t.Helper()
	if w.Code != want {
		t.Fatalf("%s %s: got %d, want %d\nbody: %s", who, what, w.Code, want, w.Body.String())
	}
}

// TestStoreTenantMatrix runs carbon's callers and an unrelated org through the real
// store routes: carbon's owner and admin manage carbon's store and its
// listings, carbon's member and storefront write nothing, and an unrelated org
// finds nothing of carbon's.
//
// Before the listing gates took the store bits, carbon's owner and admin got 403
// on their own listings (the org-admin grant holds ReadStore/WriteStore, never
// Admin), and an unrelated org's PUT on carbon's store id answered 500.
func TestStoreTenantMatrix(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	defer withResolver(t)()
	cl := newStoreAPI(ctx)

	w := serveAs(cl, http.MethodPost, "/store", `{"name":"Carbon District","currency":"eur"}`, carbonOwner)
	expectStatus(t, "owner", "creates carbon's store", w, http.StatusCreated)
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("owner create store: no id in %s (%v)", w.Body.String(), err)
	}
	id := created.ID
	listing := "/store/" + id + "/listing"

	// Owner and admin: the store and its listings are theirs.
	expectStatus(t, "owner", "reads the store", serveAs(cl, http.MethodGet, "/store/"+id, "", carbonOwner), http.StatusOK)
	expectStatus(t, "admin", "reads the store", serveAs(cl, http.MethodGet, "/store/"+id, "", carbonAdmin), http.StatusOK)
	expectStatus(t, "owner", "sets a listing", serveAs(cl, http.MethodPut, listing+"/brake-pad", `{"name":"Brake pad"}`, carbonOwner), http.StatusCreated)
	expectStatus(t, "admin", "updates the listing", serveAs(cl, http.MethodPut, listing+"/brake-pad", `{"headline":"Front axle"}`, carbonAdmin), http.StatusOK)
	expectStatus(t, "admin", "adds a listing", serveAs(cl, http.MethodPost, listing+"/rotor", `{"name":"Rotor"}`, carbonAdmin), http.StatusCreated)
	expectStatus(t, "owner", "patches a listing", serveAs(cl, http.MethodPatch, listing+"/rotor", `{"headline":"Vented"}`, carbonOwner), http.StatusOK)
	expectStatus(t, "admin", "reads one listing", serveAs(cl, http.MethodGet, listing+"/brake-pad", "", carbonAdmin), http.StatusOK)

	// Member: belongs to carbon but administers nothing in it.
	expectStatus(t, "member", "reads listings", serveAs(cl, http.MethodGet, listing, "", carbonMember), http.StatusForbidden)
	expectStatus(t, "member", "sets a listing", serveAs(cl, http.MethodPut, listing+"/brake-pad", `{"name":"Mine"}`, carbonMember), http.StatusForbidden)
	expectStatus(t, "member", "deletes a listing", serveAs(cl, http.MethodDelete, listing+"/rotor", "", carbonMember), http.StatusForbidden)

	// Storefront: reads carbon's listings, writes none of them.
	expectStatus(t, "storefront", "reads listings", serveAs(cl, http.MethodGet, listing, "", carbonStorefront), http.StatusOK)
	expectStatus(t, "storefront", "sets a listing", serveAs(cl, http.MethodPut, listing+"/brake-pad", `{"name":"Mine"}`, carbonStorefront), http.StatusForbidden)
	expectStatus(t, "storefront", "adds a listing", serveAs(cl, http.MethodPost, listing+"/caliper", `{"name":"Mine"}`, carbonStorefront), http.StatusForbidden)
	expectStatus(t, "storefront", "patches a listing", serveAs(cl, http.MethodPatch, listing+"/rotor", `{"name":"Mine"}`, carbonStorefront), http.StatusForbidden)
	expectStatus(t, "storefront", "deletes a listing", serveAs(cl, http.MethodDelete, listing+"/rotor", "", carbonStorefront), http.StatusForbidden)

	// Unrelated org: carbon's store id names nothing in acme.
	expectStatus(t, "unrelated", "reads carbon's store", serveAs(cl, http.MethodGet, "/store/"+id, "", acmeAdmin), http.StatusNotFound)
	expectStatus(t, "unrelated", "selects carbon's store", serveAs(cl, http.MethodGet, "/store/current", "", withHeader(acmeAdmin, "X-Store-Id", id)), http.StatusNotFound)
	expectStatus(t, "unrelated", "reads carbon's listings", serveAs(cl, http.MethodGet, listing, "", acmeAdmin), http.StatusNotFound)
	expectStatus(t, "unrelated", "sets a listing on carbon's store", serveAs(cl, http.MethodPut, listing+"/brake-pad", `{"name":"Hijacked"}`, acmeAdmin), http.StatusNotFound)
	expectStatus(t, "unrelated", "creates a listing on carbon's store", serveAs(cl, http.MethodPost, listing+"/hijack", `{"name":"Hijacked"}`, acmeAdmin), http.StatusNotFound)
	expectStatus(t, "unrelated", "patches a listing on carbon's store", serveAs(cl, http.MethodPatch, listing+"/brake-pad", `{"name":"Hijacked"}`, acmeAdmin), http.StatusNotFound)
	expectStatus(t, "unrelated", "deletes a listing on carbon's store", serveAs(cl, http.MethodDelete, listing+"/brake-pad", "", acmeAdmin), http.StatusNotFound)

	// What carbon holds is exactly what its owner and admin wrote.
	w = serveAs(cl, http.MethodGet, listing, "", carbonOwner)
	expectStatus(t, "owner", "reads listings", w, http.StatusOK)
	var got map[string]struct {
		Name     *string `json:"name"`
		Headline *string `json:"headline"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode listings %s: %v", w.Body.String(), err)
	}
	pad, ok := got["brake-pad"]
	if !ok || pad.Name == nil || *pad.Name != "Brake pad" || pad.Headline == nil || *pad.Headline != "Front axle" {
		t.Fatalf("carbon's brake-pad listing = %s, want name \"Brake pad\" and headline \"Front axle\"", w.Body.String())
	}
	if _, ok := got["rotor"]; !ok {
		t.Fatalf("carbon's rotor listing is gone after a member's delete: %s", w.Body.String())
	}

	expectStatus(t, "admin", "deletes a listing", serveAs(cl, http.MethodDelete, listing+"/rotor", "", carbonAdmin), http.StatusNoContent)
}

func withHeader(h map[string]string, k, v string) map[string]string {
	out := make(map[string]string, len(h)+1)
	for hk, hv := range h {
		out[hk] = hv
	}
	out[k] = v
	return out
}
