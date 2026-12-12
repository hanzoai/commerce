// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package middleware

import (
	"context"
	"errors"
	nethttp "net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/models/organization"
	storemodel "hanzo.ai/commerce/models/store"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/util/bit"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/test/ae"
)

type publicStorefrontTestFixture struct {
	ctx         ae.Context
	carbon      *organization.Organization
	privOrg     *organization.Organization
	disabledOrg *organization.Organization
	activePub   string
	stalePub    string
	expiredAdm  string
	readOrder   string
}

func setupPublicStorefrontFixture(t *testing.T) *publicStorefrontTestFixture {
	t.Helper()
	t.Cleanup(func() { SetPublicStorefrontResolver(nil) })

	ctx := ae.NewContext()
	t.Cleanup(func() { ctx.Close() })

	sysDB := datastore.New(ctx)

	carbon := organization.New(sysDB)
	carbon.Name = "carbon"
	carbon.FullName = "Carbon District"
	carbon.Enabled = true
	if err := carbon.Create(); err != nil {
		t.Fatalf("create carbon org: %v", err)
	}
	stalePub := carbon.AddToken("storefront", permission.Published)
	carbon.RemoveToken("storefront")
	activePub := carbon.AddToken("storefront", permission.Published)
	expiredAdm := carbon.AddToken("admin", permission.Admin)
	carbon.RemoveToken("admin")
	readOrder := carbon.AddToken("orders-ro", permission.ReadOrder)
	if err := carbon.Update(); err != nil {
		t.Fatalf("update carbon org: %v", err)
	}

	carbonDB := datastore.NewNamespaced(carbon.Namespaced(ctx))
	carbonStore := storemodel.New(carbonDB)
	if err := carbonStore.GetById(carbon.DefaultStore); err != nil {
		carbonStore = storemodel.New(carbonDB)
		carbonStore.Name = "Carbon District"
		carbonStore.Currency = currency.EUR
		carbonStore.Unpublished = false
		if cerr := carbonStore.Create(); cerr != nil {
			t.Fatalf("create carbon store: %v", cerr)
		}
		carbon.DefaultStore = carbonStore.Id()
		_ = carbon.Update()
	} else {
		carbonStore.Unpublished = false
		if uerr := carbonStore.Update(); uerr != nil {
			t.Fatalf("update carbon store: %v", uerr)
		}
	}

	privOrg := organization.New(sysDB)
	privOrg.Name = "privateorg"
	privOrg.FullName = "Private Unpublished Store"
	privOrg.Enabled = true
	if err := privOrg.Create(); err != nil {
		t.Fatalf("create private org: %v", err)
	}
	privDB := datastore.NewNamespaced(privOrg.Namespaced(ctx))
	privStore := storemodel.New(privDB)
	if err := privStore.GetById(privOrg.DefaultStore); err != nil {
		t.Fatalf("load private store: %v", err)
	}
	privStore.Unpublished = true
	if err := privStore.Update(); err != nil {
		t.Fatalf("unpublish private store: %v", err)
	}

	disabledOrg := organization.New(sysDB)
	disabledOrg.Name = "suspended"
	disabledOrg.FullName = "Suspended Org"
	disabledOrg.Enabled = false
	if err := disabledOrg.Create(); err != nil {
		t.Fatalf("create disabled org: %v", err)
	}
	disabledOrg.Enabled = false
	if err := disabledOrg.Update(); err != nil {
		t.Fatalf("disable org: %v", err)
	}

	SetPublicStorefrontResolver(func(_ context.Context, host string) (*organization.Organization, error) {
		switch host {
		case "carbon.hanzo.app", "carbondistrict.ie", "carbondistrict.co.uk":
			cp := *carbon
			return &cp, nil
		case "private.hanzo.app":
			cp := *privOrg
			return &cp, nil
		case "suspended.hanzo.app":
			cp := *disabledOrg
			return &cp, nil
		default:
			return nil, errors.New("unknown storefront host")
		}
	})

	return &publicStorefrontTestFixture{
		ctx:         ctx,
		carbon:      carbon,
		privOrg:     privOrg,
		disabledOrg: disabledOrg,
		activePub:   activePub,
		stalePub:    stalePub,
		expiredAdm:  expiredAdm,
		readOrder:   readOrder,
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

func TestPublicStorefrontCartOrToken_AllowedMethodsAndLeastPrivilege(t *testing.T) {
	f := setupPublicStorefrontFixture(t)

	var (
		mu         sync.Mutex
		lastOrg    string
		lastLive   bool
		lastPerms  bit.Field
		lastIsCart bool
		lastIsRead bool
	)
	cartApp := newPublicGateApp(
		f.ctx,
		PublicStorefrontCartOrToken(permission.Admin, permission.Published, permission.ReadStore),
		func(c *zip.Ctx) {
			mu.Lock()
			defer mu.Unlock()
			if org := GetOrganization(c); org != nil {
				lastOrg = org.Name
				lastLive = org.Live
			} else {
				lastOrg = ""
				lastLive = false
			}
			lastPerms = GetPermissions(c)
			lastIsCart = IsPublicStorefrontCart(c)
			lastIsRead = IsPublicStorefront(c)
		},
	)

	// Allowed methods: GET, POST, DELETE for anonymous and stale storefront token.
	for _, host := range []string{"carbon.hanzo.app", "carbondistrict.ie", "carbondistrict.co.uk"} {
		for _, method := range []string{nethttp.MethodGet, nethttp.MethodPost, nethttp.MethodDelete} {
			for _, hdrs := range []map[string]string{
				{"X-Org-Id": "evil-tenant"}, // spoofed X-Org-Id must be ignored
				{"x-publishable-api-key": f.stalePub, "Authorization": "Bearer " + f.stalePub, "X-Org-Id": "evil-tenant"},
			} {
				code := doGateReq(t, cartApp, method, host, hdrs)
				if code != nethttp.StatusOK {
					t.Fatalf("%s host=%s: got %d, want 200", method, host, code)
				}
				mu.Lock()
				if lastOrg != "carbon" {
					mu.Unlock()
					t.Fatalf("%s host=%s: resolved org %q, want carbon", method, host, lastOrg)
				}
				if lastLive {
					mu.Unlock()
					t.Fatalf("%s host=%s: sandbox org (Live=false) was silently escalated to Live=true", method, host)
				}
				if lastPerms != bit.Field(permission.Published) {
					mu.Unlock()
					t.Fatalf("%s host=%s: perms=%v, want strictly permission.Published", method, host, lastPerms)
				}
				if lastPerms.Has(permission.WriteStore) || lastPerms.Has(permission.Admin) || lastPerms.Has(permission.ReadStore) {
					mu.Unlock()
					t.Fatalf("%s host=%s: public cart caller unexpectedly gained privileged bits: %v", method, host, lastPerms)
				}
				if !lastIsCart || lastIsRead {
					mu.Unlock()
					t.Fatalf("%s host=%s: flags isCart=%v isRead=%v, want true/false", method, host, lastIsCart, lastIsRead)
				}
				mu.Unlock()
			}
		}
	}

	// Behind-ingress bare Host consults left-most X-Forwarded-Host safely.
	if code := doGateReq(t, cartApp, nethttp.MethodPost, "cloud", map[string]string{
		"X-Forwarded-Host": "carbon.hanzo.app, internal-hop",
	}); code != nethttp.StatusOK {
		t.Fatalf("behind-ingress POST: got %d, want 200", code)
	}

	// Disallowed methods on PublicStorefrontCartOrToken MUST fail closed (401).
	for _, method := range []string{nethttp.MethodPut, nethttp.MethodPatch, nethttp.MethodHead} {
		if code := doGateReq(t, cartApp, method, "carbon.hanzo.app", nil); code != nethttp.StatusUnauthorized {
			t.Fatalf("cart gate %s on verified host: got %d, want 401", method, code)
		}
	}

	// Read-only PublicStorefrontOrToken MUST still reject POST/DELETE/PUT/PATCH.
	readApp := newPublicGateApp(
		f.ctx,
		PublicStorefrontOrToken(permission.Admin, permission.Published, permission.ReadStore),
		nil,
	)
	for _, method := range []string{nethttp.MethodPost, nethttp.MethodDelete, nethttp.MethodPut, nethttp.MethodPatch} {
		if code := doGateReq(t, readApp, method, "carbon.hanzo.app", nil); code != nethttp.StatusUnauthorized {
			t.Fatalf("read gate %s on verified host: got %d, want 401", method, code)
		}
	}
	if code := doGateReq(t, readApp, nethttp.MethodGet, "carbon.hanzo.app", nil); code != nethttp.StatusOK {
		t.Fatalf("read gate GET on verified host: got %d, want 200", code)
	}
}

func TestPublicStorefrontCartOrToken_FailClosedSecurityBoundaries(t *testing.T) {
	f := setupPublicStorefrontFixture(t)

	var isCart bool
	cartApp := newPublicGateApp(
		f.ctx,
		PublicStorefrontCartOrToken(permission.Admin, permission.Published, permission.ReadStore),
		func(c *zip.Ctx) {
			isCart = IsPublicStorefrontCart(c)
		},
	)

	// Unknown / API hosts fail closed even with spoofed X-Org-Id and X-Forwarded-Host.
	for _, host := range []string{"api.hanzo.ai", "evil.example.com", ""} {
		for _, method := range []string{nethttp.MethodGet, nethttp.MethodPost, nethttp.MethodDelete} {
			hdrs := map[string]string{"X-Org-Id": "carbon"}
			if host != "" {
				hdrs["X-Forwarded-Host"] = "carbon.hanzo.app"
			}
			if code := doGateReq(t, cartApp, method, host, hdrs); code != nethttp.StatusUnauthorized {
				t.Fatalf("%s unknown host=%q: got %d, want 401", method, host, code)
			}
		}
	}

	// Unpublished store and disabled org MUST fail closed with 403.
	for _, host := range []string{"private.hanzo.app", "suspended.hanzo.app"} {
		for _, method := range []string{nethttp.MethodGet, nethttp.MethodPost, nethttp.MethodDelete} {
			if code := doGateReq(t, cartApp, method, host, nil); code != nethttp.StatusForbidden {
				t.Fatalf("%s %s: got %d, want 403", method, host, code)
			}
		}
	}

	// Expired Admin token or invalid opaque token MUST NOT fall back to public storefront.
	for _, authVal := range []string{"Bearer " + f.expiredAdm, "Bearer bogus-token-value"} {
		if code := doGateReq(t, cartApp, nethttp.MethodPost, "carbon.hanzo.app", map[string]string{
			"Authorization": authVal,
		}); code != nethttp.StatusUnauthorized {
			t.Fatalf("invalid token %q: got %d, want 401", authVal, code)
		}
	}

	// Valid under-scoped Commerce token MUST fail with 403 (no silent fallback).
	if code := doGateReq(t, cartApp, nethttp.MethodPost, "carbon.hanzo.app", map[string]string{
		"Authorization": "Bearer " + f.readOrder,
	}); code != nethttp.StatusForbidden {
		t.Fatalf("under-scoped token: got %d, want 403", code)
	}

	// Valid active publishable token succeeds on any host without setting public_storefront_cart.
	isCart = true
	if code := doGateReq(t, cartApp, nethttp.MethodPost, "api.hanzo.ai", map[string]string{
		"x-publishable-api-key": f.activePub,
	}); code != nethttp.StatusOK {
		t.Fatalf("active publishable token: got %d, want 200", code)
	}
	if isCart {
		t.Fatalf("active publishable token should not set public_storefront_cart=true")
	}

	// IAM principal lacking scope MUST fail with 403 (never widens to public fallback).
	if code := doGateReq(t, cartApp, nethttp.MethodPost, "carbon.hanzo.app", map[string]string{
		"X-Org-Id":  "carbon",
		"X-User-Id": "plain-member",
	}); code != nethttp.StatusForbidden {
		t.Fatalf("under-scoped IAM caller: got %d, want 403", code)
	}

	// IAM org admin holds ReadStore so cart route succeeds with IAM path.
	isCart = true
	if code := doGateReq(t, cartApp, nethttp.MethodPost, "api.hanzo.ai", map[string]string{
		"X-Org-Id":                         "carbon",
		"X-User-Id":                        "carbon-admin",
		iammiddleware.HeaderUserIsOrgAdmin: "true",
	}); code != nethttp.StatusOK {
		t.Fatalf("org-admin IAM caller: got %d, want 200", code)
	}
	if isCart {
		t.Fatalf("IAM caller should not set public_storefront_cart=true")
	}

	// Nil resolver fails closed.
	SetPublicStorefrontResolver(nil)
	if code := doGateReq(t, cartApp, nethttp.MethodPost, "carbon.hanzo.app", nil); code != nethttp.StatusUnauthorized {
		t.Fatalf("nil resolver: got %d, want 401", code)
	}
}

func TestPublicStorefrontResolver_ConcurrentSafety(t *testing.T) {
	f := setupPublicStorefrontFixture(t)
	cartApp := newPublicGateApp(
		f.ctx,
		PublicStorefrontCartOrToken(permission.Admin, permission.Published, permission.ReadStore),
		nil,
	)

	resolver := func(_ context.Context, host string) (*organization.Organization, error) {
		if host == "carbon.hanzo.app" {
			cp := *f.carbon
			return &cp, nil
		}
		return nil, errors.New("unknown")
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				if id%2 == 0 {
					SetPublicStorefrontResolver(resolver)
				} else {
					_ = doGateReq(t, cartApp, nethttp.MethodPost, "carbon.hanzo.app", nil)
				}
			}
		}(i)
	}
	wg.Wait()
}
