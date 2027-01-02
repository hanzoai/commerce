package store

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/models/organization"
	orgs "hanzo.ai/commerce/pkg/org"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/test/ae"
)

// heldKey stores a storefront key on org, as one minted before keys had records.
func heldKey(t *testing.T, org *organization.Organization, name string) string {
	t.Helper()
	key := org.AddToken(name, permission.Published)
	if err := org.Put(); err != nil {
		t.Fatal(err)
	}
	return key
}

// works is what the storefront gate does with a key.
func works(ctx context.Context, key string) bool {
	got := organization.New(datastore.New(ctx))
	tok, err := got.GetWithAccessToken(key)
	if err != nil {
		return false
	}
	ok, err := tok.Verify(got.SecretKey)
	return err == nil && ok
}

// An org's admin lists the applications holding a key and revokes one without
// ending the others. No route issues a key.
func TestStorefrontKey_ListAndRevoke(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	cl := newStoreAPI(ctx)
	org := organization.New(datastore.New(ctx))
	org.Name = "keys-org"
	org.SecretKey = []byte("secret-of-keys-org")
	if err := org.Create(); err != nil {
		t.Fatal(err)
	}
	first := heldKey(t, org, "storefront")
	shop := heldKey(t, org, "storefront/shop")
	// Another server's copy, and this one's cache, both read before anything changes.
	stale := organization.New(datastore.New(ctx))
	if err := stale.GetById(org.Id()); err != nil {
		t.Fatal(err)
	}
	cached, err := orgs.Resolve(ctx, "keys-org")
	if err != nil {
		t.Fatal(err)
	}

	call := func(method, query string) (int, map[string]any) {
		req := httptest.NewRequest(method, "/store/token"+query, nil)
		req.Header.Set(iammiddleware.HeaderUserIsOrgAdmin, "true")
		req.Header.Set("X-Org-Id", "keys-org")
		req.Header.Set("X-User-Id", "user-keys-owner")
		w := cl.Do(req)
		out := map[string]any{}
		body, _ := io.ReadAll(w.Body)
		_ = json.Unmarshal(body, &out)
		return w.Code, out
	}
	listed := func() []string {
		t.Helper()
		code, out := call(http.MethodGet, "")
		if code != http.StatusOK {
			t.Fatalf("list: %d %v", code, out)
		}
		names := []string{}
		for _, v := range out["applications"].([]any) {
			names = append(names, v.(string))
		}
		return names
	}

	if _, out := call(http.MethodPost, ""); out["token"] != nil {
		t.Fatalf("a key was issued: %v", out)
	}
	if got := listed(); !slices.Equal(got, []string{"", "shop"}) {
		t.Fatalf("list: %v", got)
	}
	if !works(ctx, first) || !works(ctx, shop) {
		t.Fatal("a held key does not work")
	}
	if code, out := call(http.MethodDelete, ""); code != http.StatusOK {
		t.Fatalf("revoke: %d %v", code, out)
	}
	if code, _ := call(http.MethodDelete, ""); code != http.StatusNotFound {
		t.Fatalf("revoking what is not held: %d", code)
	}
	// Saving the org from a copy read earlier brings no revoked key back.
	for _, o := range []*organization.Organization{stale, cached} {
		o.FullName = "Saved again"
		if err := o.Put(); err != nil {
			t.Fatal(err)
		}
	}
	if works(ctx, first) || !works(ctx, shop) {
		t.Fatalf("after revoking: first %v shop %v", works(ctx, first), works(ctx, shop))
	}
	if got := listed(); !slices.Equal(got, []string{"shop"}) {
		t.Fatalf("list after revoking: %v", got)
	}
}
