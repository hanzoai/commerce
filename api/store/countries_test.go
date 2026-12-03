// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/hanzoai/commerce/util/test/ae"
)

func storeCountries(t *testing.T, raw []byte) []string {
	t.Helper()
	var out struct {
		Countries []string `json:"countries"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	return out.Countries
}

// A store names the countries it sells to; every write keeps them as lower-case
// ISO 3166-1 alpha-2 codes, once each, and refuses anything else: a reserved
// code (uk, zz) is not a country either.
func TestStoreCountries(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	cl := newStoreAPI(ctx)

	w := sendStore(cl, http.MethodPost, "/store", `{"name":"s","currency":"eur","countries":["IE"," gb ","ie"]}`, "marketshop")
	if w.Code != http.StatusCreated {
		t.Fatalf("create: got %d\nbody: %s", w.Code, w.Body.String())
	}
	if got := storeCountries(t, w.Body.Bytes()); !same(got, []string{"ie", "gb"}) {
		t.Fatalf("created countries %v, want [ie gb]", got)
	}
	id := createdID(t, w.Body.Bytes())

	w = sendStore(cl, http.MethodPatch, "/store/"+id, `{"countries":["ie","DE"]}`, "marketshop")
	if w.Code != http.StatusOK {
		t.Fatalf("patch: got %d\nbody: %s", w.Code, w.Body.String())
	}
	if got := storeCountries(t, w.Body.Bytes()); !same(got, []string{"ie", "de"}) {
		t.Fatalf("patched countries %v, want [ie de]", got)
	}

	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/store", `{"name":"s","currency":"eur","countries":["IRL"]}`},
		{http.MethodPut, "/store/" + id, `{"name":"s","currency":"eur","countries":["i1"]}`},
		{http.MethodPatch, "/store/" + id, `{"countries":[""]}`},
		{http.MethodPatch, "/store/" + id, `{"countries":["uk"]}`},
		{http.MethodPatch, "/store/" + id, `{"countries":["zz"]}`},
	} {
		if w := sendStore(cl, tc.method, tc.path, tc.body, "marketshop"); w.Code != http.StatusBadRequest {
			t.Errorf("%s %s: got %d, want 400\nbody: %s", tc.method, tc.body, w.Code, w.Body.String())
		}
	}
}
