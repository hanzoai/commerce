// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/util/test/ae"
)

// A selected store is looked up inside the caller's own org only.
func TestCurrentStore_ASelectedStoreOfAnotherOrgIsNotFound(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	cl := newStoreAPI(ctx)
	admin := func(org string) map[string]string {
		return map[string]string{iammiddleware.HeaderUserIsOrgAdmin: "true", "X-Org-Id": org, "X-User-Id": "admin-" + org}
	}
	made := func(org string) string {
		w := postStoreBody(cl, `{"name":"`+org+`","slug":"`+org+`-shop","currency":"eur"}`, admin(org))
		var s struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil || w.Code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", org, w.Code, w.Body.String())
		}
		return s.ID
	}
	ours, theirs := made("carbon"), made("acme")
	current := func(id string) int {
		req := httptest.NewRequest(http.MethodGet, "/store/current", nil)
		for k, v := range admin("carbon") {
			req.Header.Set(k, v)
		}
		req.Header.Set("X-Store-Id", id)
		return cl.Do(req).Code
	}
	if code := current(ours); code != http.StatusOK {
		t.Fatalf("our own store = %d", code)
	}
	if code := current(theirs); code != http.StatusNotFound {
		t.Fatalf("another org's store = %d", code)
	}
}
