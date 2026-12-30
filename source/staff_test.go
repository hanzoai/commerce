// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package source_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/db"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/source"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
	"hanzo.ai/commerce/source/shopify/shopifytest"
)

// A member of the org without the store's staff right changes nothing: not the
// connection, not where it points, not whether it is connected.
func TestOnlyStaffManageAStore(t *testing.T) {
	cfg := db.DefaultConfig()
	cfg.DataDir = filepath.Join(t.TempDir(), "orgs")
	cfg.UserDataDir = filepath.Join(t.TempDir(), "users")
	mgr, err := db.NewManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	sysDB, err := mgr.Org("system")
	if err != nil {
		t.Fatal(err)
	}
	datastore.SetDefaultDB(sysDB)
	datastore.SetOrgDBResolver(mgr.Org)
	t.Cleanup(func() { datastore.SetOrgDBResolver(nil); _ = mgr.Close() })
	_ = iammiddleware.Init(nil)

	const org, shop = "carbon-district", "carbondistrict.myshopify.com"
	double := shopifytest.New(shopifytest.Data{Shop: shop, Scopes: []string{"read_products"}}, "s")
	srv := httptest.NewServer(double)
	defer srv.Close()
	bundle := source.NewBundle(shopify.Config{Apps: []shopify.App{{ID: "id", Secrets: []string{"s"}}}}, hub.NewEngine(),
		(&shopifytest.Network{Shops: map[string]string{shop: srv.URL}}).Client())
	app := zip.New(zip.Config{DisableStartupMessage: true})
	bundle.Mount(app.Group("/v1"))

	as := func(admin bool, method, path, body string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Org-Id", org)
		req.Header.Set("X-User-Id", "usr_1")
		req.Header.Set("X-User-Owner", org)
		if admin {
			req.Header.Set("X-User-IsOrgAdmin", "true")
		}
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode
	}
	connect := `{"sourceId":"main","provider":"shopify","shop":"` + shop + `","syncMode":"ingest_only","accessToken":"shpat_1"}`
	if code := as(false, http.MethodPost, "/v1/source/sources", connect); code != http.StatusForbidden {
		t.Fatalf("a member connects: %d", code)
	}
	if code := as(true, http.MethodPost, "/v1/source/sources", connect); code != http.StatusCreated {
		t.Fatalf("staff connect: %d", code)
	}
	for _, r := range [][3]string{
		{http.MethodPatch, "/v1/source/sources/main", `{"accessToken":"shpat_2"}`},
		{http.MethodPatch, "/v1/source/sources/main", `{"checkout":"native"}`},
		{http.MethodDelete, "/v1/source/sources/main", ``},
		{http.MethodPost, "/v1/source/sources/main/reconcile", ``},
		{http.MethodPost, "/v1/source/publish/refund", `{"orderExternalId":"1","amountCents":1}`},
		{http.MethodPost, "/v1/source/woocommerce/connect", `{"shop":"w"}`},
	} {
		if code := as(false, r[0], r[1], r[2]); code != http.StatusForbidden {
			t.Errorf("a member: %s %s = %d", r[0], r[1], code)
		}
	}
	src, err := hub.GetSource(context.Background(), org, "main")
	if err != nil || src.Status != hub.StatusActive {
		t.Fatalf("source = %+v %v", src, err)
	}
	if code := as(true, http.MethodDelete, "/v1/source/sources/main", ""); code != http.StatusOK {
		t.Fatalf("staff disconnect: %d", code)
	}
}
