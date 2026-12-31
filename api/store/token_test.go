package store

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/models/organization"
	orgs "hanzo.ai/commerce/pkg/org"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/test/ae"
)

// Each application of an org holds its own storefront key: a new one ends only
// its predecessor, and revoking one leaves the others.
func TestStorefrontKey_OnePerApplication(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	cl := newStoreAPI(ctx)
	admin := map[string]string{iammiddleware.HeaderUserIsOrgAdmin: "true", "X-Org-Id": "keys-org", "X-User-Id": "user-keys-owner"}

	org := organization.New(datastore.New(ctx))
	org.Name = "keys-org"
	org.SecretKey = []byte("secret-of-keys-org")
	if err := org.Create(); err != nil {
		t.Fatal(err)
	}

	call := func(method, query string) (int, map[string]any) {
		req := httptest.NewRequest(method, "/store/token"+query, nil)
		for k, v := range admin {
			req.Header.Set(k, v)
		}
		w := cl.Do(req)
		out := map[string]any{}
		body, _ := io.ReadAll(w.Body)
		_ = json.Unmarshal(body, &out)
		return w.Code, out
	}
	mint := func(query string) string {
		t.Helper()
		code, out := call(http.MethodPost, query)
		token, _ := out["token"].(string)
		if code != http.StatusOK || token == "" {
			t.Fatalf("mint %q: %d %v", query, code, out)
		}
		return token
	}
	// works is what the storefront gate does with a key.
	works := func(token string) bool {
		t.Helper()
		got := organization.New(datastore.New(ctx))
		tok, err := got.GetWithAccessToken(token)
		if err != nil {
			return false
		}
		ok, err := tok.Verify(got.SecretKey)
		return err == nil && ok
	}

	first, shop, outlet := mint(""), mint("?application=shop"), mint("?application=outlet")
	for name, token := range map[string]string{"first": first, "shop": shop, "outlet": outlet} {
		if !works(token) {
			t.Fatalf("%s key does not work after the others were minted", name)
		}
	}
	shop2 := mint("?application=shop")
	if works(shop) || !works(shop2) || !works(first) || !works(outlet) {
		t.Fatalf("rotating shop: old %v new %v first %v outlet %v", works(shop), works(shop2), works(first), works(outlet))
	}
	if code, out := call(http.MethodDelete, "?application=outlet"); code != http.StatusOK {
		t.Fatalf("revoke: %d %v", code, out)
	}
	if works(outlet) || !works(shop2) || !works(first) {
		t.Fatalf("after revoking outlet: outlet %v shop %v first %v", works(outlet), works(shop2), works(first))
	}
	if code, _ := call(http.MethodDelete, "?application=outlet"); code != http.StatusNotFound {
		t.Fatalf("revoking what is not held: %d", code)
	}
	code, out := call(http.MethodGet, "")
	names := []string{}
	for _, v := range out["applications"].([]any) {
		names = append(names, v.(string))
	}
	if code != http.StatusOK || !slices.Equal(names, []string{"", "shop"}) {
		t.Fatalf("list: %d %v", code, out)
	}
	if code, _ := call(http.MethodPost, "?application=Not%20A%20Slug"); code != http.StatusBadRequest {
		t.Fatalf("bad name: %d", code)
	}

	// Minted at once, every application keeps its key.
	tokens := make([]string, 8)
	var wg sync.WaitGroup
	for i := range tokens {
		wg.Go(func() {
			_, out := call(http.MethodPost, "?application=app-"+string(rune('a'+i)))
			tokens[i], _ = out["token"].(string)
		})
	}
	wg.Wait()
	for i, token := range tokens {
		if !works(token) {
			t.Errorf("key %d minted beside the others does not work", i)
		}
	}
}

// Saving an org, from a copy read before the change, neither brings a revoked
// key back nor ends a new one: the org record does not hold them.
func TestStorefrontKey_ASavedOrgCannotTouchIt(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	cl := newStoreAPI(ctx)
	org := organization.New(datastore.New(ctx))
	org.Name = "stale-org"
	org.SecretKey = []byte("secret-of-stale-org")
	if err := org.Create(); err != nil {
		t.Fatal(err)
	}
	// A key minted before keys had records of their own.
	legacy := org.AddToken("storefront", permission.Published)
	if err := org.Put(); err != nil {
		t.Fatal(err)
	}
	// Another server's copy, and this one's cache, both read before anything changes.
	stale := organization.New(datastore.New(ctx))
	if err := stale.GetById(org.Id()); err != nil {
		t.Fatal(err)
	}
	cached, err := orgs.Resolve(ctx, "stale-org")
	if err != nil {
		t.Fatal(err)
	}

	works := func(token string) bool {
		got := organization.New(datastore.New(ctx))
		tok, err := got.GetWithAccessToken(token)
		if err != nil {
			return false
		}
		ok, err := tok.Verify(got.SecretKey)
		return err == nil && ok
	}
	call := func(method, query string) map[string]any {
		t.Helper()
		req := httptest.NewRequest(method, "/store/token"+query, nil)
		req.Header.Set(iammiddleware.HeaderUserIsOrgAdmin, "true")
		req.Header.Set("X-Org-Id", "stale-org")
		req.Header.Set("X-User-Id", "owner")
		w := cl.Do(req)
		out := map[string]any{}
		body, _ := io.ReadAll(w.Body)
		_ = json.Unmarshal(body, &out)
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %v", method, query, w.Code, out)
		}
		return out
	}
	save := func() {
		t.Helper()
		for _, o := range []*organization.Organization{stale, cached} {
			o.FullName = "Saved again"
			if err := o.Put(); err != nil {
				t.Fatal(err)
			}
		}
	}

	if !works(legacy) {
		t.Fatal("the key minted before records does not work")
	}
	call(http.MethodDelete, "")
	save()
	if works(legacy) {
		t.Fatal("saving the org brought a revoked key back")
	}
	shop, _ := call(http.MethodPost, "?application=shop")["token"].(string)
	first, _ := call(http.MethodPost, "")["token"].(string)
	save()
	if !works(shop) || !works(first) || works(legacy) {
		t.Fatalf("after a save: shop %v first %v legacy %v", works(shop), works(first), works(legacy))
	}
}
