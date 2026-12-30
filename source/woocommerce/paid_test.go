// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package woocommerce_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/db"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/woocommerce"
)

// What is recorded as paid on a WooCommerce order is what the store's signed
// body said, and nothing a caller adds: an unsigned or altered body records
// nothing, and a later edit of the order does not raise what was paid.
func TestAWooOrderIsPaidOnlyWhatTheStoreSigned(t *testing.T) {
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

	ctx := context.Background()
	const org, shop, secret = "acme", "shop-1", "woo-secret"
	if _, err := hub.RegisterSource(ctx, hub.RegisterInput{OrgId: org, Provider: hub.ProviderWooCommerce, Shop: shop,
		SyncMode: hub.SyncIngestOnly, Credentials: &hub.SourceCredentials{HMACSecret: secret}}); err != nil {
		t.Fatal(err)
	}
	app := zip.New(zip.Config{DisableStartupMessage: true})
	woocommerce.NewService(hub.NewEngine(), nil).MountRoutes(app.Group("/v1").Group("/source"))

	deliveries := 0
	send := func(topic, signed, sent string) int {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(signed))
		req := httptest.NewRequest(http.MethodPost, "/v1/source/woocommerce/webhook", strings.NewReader(sent))
		req.Header.Set("X-Hanzo-Shop", shop)
		req.Header.Set("X-WC-Webhook-Topic", topic)
		deliveries++
		req.Header.Set("X-WC-Webhook-Delivery-ID", strings.Repeat("d", deliveries))
		req.Header.Set("X-WC-Webhook-Signature", base64.StdEncoding.EncodeToString(mac.Sum(nil)))
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode
	}
	held := func() []*order.Order {
		orgDB, _ := hub.OrgDB(ctx, org)
		rows := []*order.Order{}
		_, _ = order.Query(orgDB).GetAll(&rows)
		return rows
	}

	paid := `{"id":7,"status":"processing","currency":"EUR","total":"50.00","line_items":[]}`
	if code := send("order.created", paid, strings.Replace(paid, "50.00", "1.00", 1)); code != http.StatusUnauthorized || len(held()) != 0 {
		t.Fatalf("an altered body = %d, %d orders", code, len(held()))
	}
	if code := send("order.created", paid, paid); code != http.StatusOK {
		t.Fatalf("paid order = %d", code)
	}
	raised := `{"id":7,"status":"pending","currency":"EUR","total":"90.00","line_items":[]}`
	if code := send("order.updated", raised, raised); code != http.StatusOK {
		t.Fatalf("edit = %d", code)
	}
	rows := held()
	if len(rows) != 1 || rows[0].Total != 9000 || rows[0].Paid != 5000 {
		t.Fatalf("orders = %d, total %d, paid %d", len(rows), rows[0].Total, rows[0].Paid)
	}
	// The topic is not signed: a signed order body erases and deletes nothing.
	for _, topic := range []string{"shop.removed", "customer.erased", "order.deleted"} {
		if code := send(topic, paid, paid); code != http.StatusBadRequest {
			t.Fatalf("%s from an order body = %d", topic, code)
		}
	}
}
