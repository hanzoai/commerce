package store

import (
	"net/http"
	"strings"
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/page"
)

// Only an org's own published pages are public.
func TestStorefrontPagesArePublishedOnlyAndPerOrg(t *testing.T) {
	env := setupCartTestEnv(t)
	for _, p := range []struct {
		acme      bool
		handle    string
		published bool
	}{{false, "privacy-policy", true}, {false, "draft", false}, {true, "acme-terms", true}} {
		org := env.carbon
		if p.acme {
			org = env.acme
		}
		row := page.New(datastore.NewNamespaced(org.Namespaced(env.ctx)))
		row.Handle, row.Title, row.Body, row.Published = p.handle, "T "+p.handle, "body of "+p.handle, p.published
		if err := row.Create(); err != nil {
			t.Fatalf("create page: %v", err)
		}
	}

	cl := newCartClient(env.ctx, false)
	get := func(path string) (int, string) {
		w := doJSONReq(cl, http.MethodGet, path, "carbon.hanzo.app", "", nil)
		return w.Code, w.Body.String()
	}
	code, body := get("/store/pages")
	if code != 200 || !strings.Contains(body, "privacy-policy") || strings.Contains(body, "draft") ||
		strings.Contains(body, "acme") || strings.Contains(body, "body of") {
		t.Fatalf("list: %d %s", code, body)
	}
	if code, body = get("/store/pages/privacy-policy"); code != 200 || !strings.Contains(body, "body of privacy-policy") {
		t.Fatalf("published page: %d %s", code, body)
	}
	for _, path := range []string{"/store/pages/draft", "/store/pages/acme-terms"} {
		if code, body = get(path); code != 404 {
			t.Fatalf("%s: %d %s, want 404", path, code, body)
		}
	}
}
