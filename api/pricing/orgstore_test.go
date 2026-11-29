// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package pricing

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/zap-proto/zip"

	"github.com/hanzoai/commerce/datastore"
	commercedb "github.com/hanzoai/commerce/db"
	"github.com/hanzoai/commerce/models/price"
	"github.com/hanzoai/commerce/util/nscontext"
	"github.com/hanzoai/commerce/util/test/ae"
)

// With the org-store resolver installed, as in production, an organization's
// prices live in ITS store, and Calculate must read them there: a handler that
// opens the shared default store sees no price and answers zero.
func TestCalculate_ReadsTheOrgsOwnStore(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()

	cfg := commercedb.DefaultConfig()
	cfg.DataDir = filepath.Join(t.TempDir(), "orgs")
	cfg.UserDataDir = filepath.Join(t.TempDir(), "users")
	mgr, err := commercedb.NewManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	datastore.SetOrgDBResolver(mgr.Org)
	t.Cleanup(func() {
		datastore.SetOrgDBResolver(nil)
		_ = mgr.Close()
	})

	const ns = "acme-orgstore"
	orgDB := datastore.NewNamespaced(nscontext.WithNamespace(context.Background(), ns))
	p := price.New(orgDB)
	p.PriceSetId, p.CurrencyCode, p.Amount = "ps-1", "usd", 4200
	if err := p.Create(); err != nil {
		t.Fatal(err)
	}

	app := zip.New(zip.Config{DisableStartupMessage: true})
	app.Raw(http.MethodPost, "/pricing/calculate", func(c *zip.Ctx) error {
		c.SetContext(nscontext.WithNamespace(context.Background(), ns))
		return c.Next()
	}, Calculate)
	raw, _ := json.Marshal(calcRequest{CurrencyCode: "usd", Items: []calcItem{{PriceSetId: "ps-1", Quantity: 1}}})
	req := httptest.NewRequest(http.MethodPost, "/pricing/calculate", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, body=%s", resp.StatusCode, b)
	}
	var out calcResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 1 || out.Items[0].Amount != 4200 {
		t.Fatalf("items = %+v, want amount 4200 from the org's own store", out.Items)
	}
}
