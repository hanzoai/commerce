package resources

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/models/organization"
)

// A wallet's stored keys are in no request, so no request writes a wallet.
func TestWalletIsReadOnly(t *testing.T) {
	app := zip.New(zip.Config{DisableStartupMessage: true})
	pass := func(c *zip.Ctx) error { return c.Next() }
	admin := func(c *zip.Ctx) error {
		c.Locals("organization", &organization.Organization{Name: "acme"})
		return c.Next()
	}
	Route(app.Group("/v1"), pass, admin, pass, nil)

	for _, r := range [][2]string{
		{http.MethodPost, "/v1/wallet"},
		{http.MethodPut, "/v1/wallet/one"},
		{http.MethodPatch, "/v1/wallet/one"},
		{http.MethodDelete, "/v1/wallet/one"},
	} {
		req := httptest.NewRequest(r[0], r[1], strings.NewReader(`{"accounts":[]}`))
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s %s = %d, want 405", r[0], r[1], resp.StatusCode)
		}
	}
}
