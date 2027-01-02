package middleware

import (
	"context"
	nethttp "net/http"
	"testing"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/util/bit"
	"hanzo.ai/commerce/util/permission"
)

// A publishable key opens shopper routes of its own organization and nothing
// else. The resolver stands for IAM: it stops answering for a revoked key.
func TestPublishableKey(t *testing.T) {
	f := setupPublicStorefrontFixture(t)
	other := organization.New(datastore.New(f.ctx))
	other.Name = "pk-other"
	other.Enabled = true
	if err := other.Create(); err != nil {
		t.Fatal(err)
	}
	if err := other.Update(); err != nil {
		t.Fatal(err)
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
	}
	shop := newPublicGateApp(f.ctx, PublicStorefrontCartOrToken(permission.Admin, permission.Published), seen)
	catalog := newPublicGateApp(f.ctx, TokenRequired(permission.Admin, permission.Published), seen)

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
		app := newPublicGateApp(f.ctx, gate, nil)
		if code := doGateReq(t, app, nethttp.MethodPost, "api.hanzo.ai", map[string]string{"x-publishable-api-key": "pk-carbon"}); code != nethttp.StatusForbidden {
			t.Fatalf("merchant route %s: %d", name, code)
		}
	}

	// A revoked key is refused, with no fallback to the host it is sent to.
	delete(keys, "pk-carbon")
	for name, app := range map[string]*zip.App{"gate": shop, "token": catalog} {
		if code := doGateReq(t, app, nethttp.MethodGet, "carbon.hanzo.app", map[string]string{"x-publishable-api-key": "pk-carbon"}); code != nethttp.StatusUnauthorized {
			t.Fatalf("revoked key, %s: %d", name, code)
		}
	}
}
