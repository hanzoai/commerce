package store

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/models/page"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/rest"
	"hanzo.ai/commerce/util/test/identity"
)

// Only an org's own published pages are public.
func TestStorefrontPagesArePublishedOnlyAndPerOrg(t *testing.T) {
	env := setupCartTestEnv(t)
	for _, p := range []struct {
		acme      bool
		handle    string
		published bool
	}{{false, "shipping-policy", true}, {false, "draft", false}, {true, "acme-terms", true}} {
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
	if code != 200 || !strings.Contains(body, "shipping-policy") || strings.Contains(body, "draft") ||
		strings.Contains(body, "acme") || strings.Contains(body, "body of") {
		t.Fatalf("list: %d %s", code, body)
	}
	if code, body = get("/store/pages/shipping-policy"); code != 200 || !strings.Contains(body, "body of shipping-policy") {
		t.Fatalf("published page: %d %s", code, body)
	}
	for _, path := range []string{"/store/pages/draft", "/store/pages/acme-terms"} {
		if code, body = get(path); code != 404 {
			t.Fatalf("%s: %d %s, want 404", path, code, body)
		}
	}
}

// The shop's own admin writes its pages; a publishable key does not.
func TestTheShopsAdminWritesItsPages(t *testing.T) {
	env := setupCartTestEnv(t)
	app := zip.New(zip.Config{DisableStartupMessage: true})
	group := app.Group("")
	group.Use(iammiddleware.IAMTokenRequired())
	rest.New(page.Page{}).Route(group, middleware.TokenRequired(permission.Admin, permission.WriteStore))
	body := `{"handle":"contact","title":"Contact","body":"Write to us.","published":true}`
	for who, c := range map[string]struct {
		headers map[string]string
		want    int
	}{
		"publishable": {map[string]string{"x-publishable-api-key": env.activePubTok}, http.StatusForbidden},
		"admin":       {identity.Headers("carbon", permission.WriteStore), http.StatusCreated},
	} {
		req := httptest.NewRequest(http.MethodPost, "/page", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range c.headers {
			req.Header.Set(k, v)
		}
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != c.want {
			t.Errorf("%s: got %d, want %d", who, resp.StatusCode, c.want)
		}
	}
}
