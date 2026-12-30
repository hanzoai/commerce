package commerce

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"hanzo.ai/commerce/source/hub"
)

// Through the server as it is booted, with no token: Shopify's webhooks and the
// app's own routes reach their handlers, which authenticate the delivery
// themselves; a checkout session and the merchant's store routes do not open.
func TestShopifyRoutesAndWhoReachesThem(t *testing.T) {
	app := bootTestCommerce(t)
	for _, c := range []struct {
		method, path string
		status       int
		says         string
	}{
		{http.MethodPost, "/v1/commerce/source/shopify/webhook", http.StatusUnauthorized, "invalid webhook hmac"},
		{http.MethodPost, "/v1/commerce/source/shopify/flow", http.StatusUnauthorized, "invalid flow hmac"},
		{http.MethodPost, "/v1/commerce/source/shopify/session", http.StatusUnauthorized, "Shopify session token"},
		{http.MethodGet, "/v1/commerce/source/shopify/app", http.StatusOK, "Hanzo"},
		{http.MethodPost, "/v1/commerce/checkout/sessions", http.StatusUnauthorized, ""},
		{http.MethodGet, "/v1/commerce/source/sources", http.StatusUnauthorized, ""},
		{http.MethodPost, "/v1/commerce/source/publish/refund", http.StatusUnauthorized, ""},
	} {
		resp := probe(t, app, c.method, c.path, "", []byte(`{}`))
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != c.status || !strings.Contains(string(body), c.says) {
			t.Errorf("%s %s = %d %s; want %d %q", c.method, c.path, resp.StatusCode, body, c.status, c.says)
		}
	}
}

// A host that names no public address gets routes that say so, and no address.
func TestShopifyRefusesWithoutAPublicAddress(t *testing.T) {
	app := bootTestCommerce(t)
	before := hub.PublicURL()
	hub.SetPublicURL("")
	t.Cleanup(func() { hub.SetPublicURL(before) })
	resp := probe(t, app, http.MethodPost, "/v1/commerce/source/shopify/link", "", []byte(`{}`))
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "EmbedConfig.PublicURL") {
		t.Fatalf("= %d %s", resp.StatusCode, body)
	}
}
