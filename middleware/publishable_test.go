package middleware

import (
	"context"
	nethttp "net/http"
	"net/http/httptest"
	"testing"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/util/bit"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/test/ae"
)

// A publishable key opens shopper routes of its own organization and nothing
// else. The resolver stands for IAM: it stops answering for a revoked key.
func TestPublishableKey(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	for _, name := range []string{"carbon", "pk-other"} {
		o := organization.New(datastore.New(ctx))
		o.Name, o.Enabled = name, true
		if err := o.Create(); err != nil {
			t.Fatal(err)
		}
	}
	keys := map[string]string{"pk-carbon": "carbon", "pk-other": "pk-other"}
	SetPublishableKeyResolver(func(_ context.Context, key string) (string, bool) {
		org, ok := keys[key]
		return org, ok
	})
	t.Cleanup(func() { SetPublishableKeyResolver(nil) })

	var org string
	var perms bit.Field
	seen := func(c *zip.Ctx) {
		org = GetOrganization(c).Name
		perms, _ = c.Locals("permissions").(bit.Field)
		if !IsPublicStorefront(c) {
			perms = 0
		}
	}
	shop := newPublicGateApp(ctx, PublicStorefrontOrToken(permission.Admin, permission.Published), seen)
	catalog := newPublicGateApp(ctx, TokenRequired(permission.Admin, permission.Published), seen)

	for name, app := range map[string]*zip.App{"gate": shop, "token": catalog} {
		for _, header := range []string{"x-publishable-api-key", "Authorization"} {
			key := "pk-carbon"
			if header == "Authorization" {
				key = "Bearer " + key
			}
			org, perms = "", 0
			if code := doGateReq(t, app, nethttp.MethodGet, "api.hanzo.ai", map[string]string{header: key}); code != nethttp.StatusOK {
				t.Fatalf("%s %s: %d", name, header, code)
			}
			if org != "carbon" || perms != bit.Field(permission.Published) {
				t.Fatalf("%s %s: org %q permissions %d", name, header, org, perms)
			}
		}
	}

	// Another organization's key stays in its own, whatever the host or header claims.
	org = ""
	claim := map[string]string{"x-publishable-api-key": "pk-other", "X-Org-Id": "carbon"}
	if code := doGateReq(t, shop, nethttp.MethodGet, "carbon.hanzo.app", claim); code != nethttp.StatusOK || org != "pk-other" {
		t.Fatalf("wrong organization: %d acted in %q", code, org)
	}

	// Merchant routes refuse it.
	for name, gate := range map[string]zip.Handler{
		"default":   TokenRequired(),
		"admin":     TokenRequired(permission.Admin),
		"principal": Principal(),
		"signed in": SignedIn(),
	} {
		app := newPublicGateApp(ctx, gate, nil)
		if code := doGateReq(t, app, nethttp.MethodPost, "api.hanzo.ai", map[string]string{"x-publishable-api-key": "pk-carbon"}); code != nethttp.StatusForbidden {
			t.Fatalf("merchant route %s: %d", name, code)
		}
	}

	// An old token, and no credential at all, are refused on a live shop's host.
	for name, app := range map[string]*zip.App{"gate": shop, "token": catalog} {
		for _, headers := range []map[string]string{nil, {"Authorization": "Bearer old-token"}} {
			if code := doGateReq(t, app, nethttp.MethodGet, "carbon.hanzo.app", headers); code != nethttp.StatusUnauthorized {
				t.Fatalf("%s %v: %d", name, headers, code)
			}
		}
	}

	// A revoked key is refused.
	delete(keys, "pk-carbon")
	for name, app := range map[string]*zip.App{"gate": shop, "token": catalog} {
		if code := doGateReq(t, app, nethttp.MethodGet, "carbon.hanzo.app", map[string]string{"x-publishable-api-key": "pk-carbon"}); code != nethttp.StatusUnauthorized {
			t.Fatalf("revoked key, %s: %d", name, code)
		}
	}
}

func newPublicGateApp(ctx context.Context, gate zip.Handler, check func(c *zip.Ctx)) *zip.App {
	app := zip.New(zip.Config{DisableStartupMessage: true})
	app.Use(zip.H(func(c *zip.Ctx) error {
		c.SetContext(ctx)
		return c.Next()
	}))
	app.Use(iammiddleware.IAMTokenRequired())
	handler := func(c *zip.Ctx) error {
		if check != nil {
			check(c)
		}
		return c.String(nethttp.StatusOK, "ok")
	}
	for _, m := range []string{
		nethttp.MethodGet,
		nethttp.MethodHead,
		nethttp.MethodPost,
		nethttp.MethodPut,
		nethttp.MethodPatch,
		nethttp.MethodDelete,
	} {
		app.Raw(m, "/probe", gate, handler)
	}
	return app
}

func doGateReq(t *testing.T, app *zip.App, method, host string, headers map[string]string) int {
	t.Helper()
	req := httptest.NewRequest(method, "/probe", nil)
	req.Host = host
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("%s /probe host=%q: %v", method, host, err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}
