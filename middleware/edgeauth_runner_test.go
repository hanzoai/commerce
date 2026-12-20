// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/golang-jwt/jwt"
	"zap-proto.io/zip"

	"hanzo.ai/commerce/auth"
)

// edgeRunnerClaims is the claim set IAM signs for acme's runner, field for field:
// the org alone in `orgs` with the role admin, no `type`, and the signed marker.
func edgeRunnerClaims(aud string) jwt.MapClaims {
	return jwt.MapClaims{
		"sub": "acme/acme-runner", "aud": aud, "scope": "runner", "tokenType": "access-token",
		"orgs":         []map[string]string{{"org": "acme", "role": "admin"}},
		"hanzo_runner": map[string]string{"for": "acme", "kind": "org", "id": "reg_x"},
	}
}

// edgeStatus runs req through EdgeAuth and reports the status it was answered with,
// whether the handler behind it ran, and the headers it saw.
func edgeStatus(t *testing.T, req *http.Request) (status int, reached bool, headers map[string]string) {
	t.Helper()
	headers = map[string]string{}
	app := zip.New(zip.Config{DisableStartupMessage: true, ReadBufferSize: auth.ReadBufferSize})
	app.Use(EdgeAuth())
	app.Raw(zip.MethodAll, "/*", func(c *zip.Ctx) error {
		reached = true
		for _, k := range tenancyHeaders {
			headers[k] = c.Header(k)
		}
		return c.NoContent(http.StatusOK)
	})
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("edgeauth request: %v", err)
	}
	return resp.StatusCode, reached, headers
}

// The runner's token names acme with the role admin, the shape of the person who
// administers it. At a standalone edge it is refused outright: continuing without
// identity would carry it on, signed, in Authorization.
func TestEdgeAuth_RefusesARunnerToken(t *testing.T) {
	t.Setenv("COMMERCE_EDGE_AUTH", "true")
	sign := signer(t)

	req := httptest.NewRequest("GET", "/v1/billing/balance?user=acme&currency=usd", nil)
	req.Header.Set("Authorization", "Bearer "+sign(edgeRunnerClaims("hanzo-commerce")))
	status, reached, h := edgeStatus(t, req)
	if status != http.StatusUnauthorized || reached {
		t.Fatalf("a runner token: status %d, handler reached %v (headers %v); want 401 and not reached", status, reached, h)
	}

	// The control: the same claims without the marker are the person who administers
	// acme, served as that person. The refusal above is the marker's alone.
	person := edgeRunnerClaims("hanzo-commerce")
	delete(person, "hanzo_runner")
	req = httptest.NewRequest("GET", "/v1/billing/balance?user=acme&currency=usd", nil)
	req.Header.Set("Authorization", "Bearer "+sign(person))
	status, reached, h = edgeStatus(t, req)
	if status != http.StatusOK || !reached || h["X-Org-Id"] != "acme" || h["X-User-IsOrgAdmin"] != "true" {
		t.Fatalf("control: the person is not acme's admin through the edge: status %d, reached %v, headers %v", status, reached, h)
	}
}

// IAM addresses the runner's token to the Factory's client, not to this API: it
// mints no identity here, whatever its marker says.
func TestEdgeAuth_ARunnerTokenForAnotherClientMintsNothing(t *testing.T) {
	t.Setenv("COMMERCE_EDGE_AUTH", "true")
	sign := signer(t)

	req := httptest.NewRequest("GET", "/v1/billing/balance?user=acme&currency=usd", nil)
	req.Header.Set("Authorization", "Bearer "+sign(edgeRunnerClaims("hanzo-git")))
	_, _, h := edgeStatus(t, req)
	for _, k := range tenancyHeaders {
		if h[k] != "" {
			t.Fatalf("%s = %q: a token addressed to hanzo-git minted identity at this edge", k, h[k])
		}
	}
}
