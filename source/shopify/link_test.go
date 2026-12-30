// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
)

func TestAShopIsConnectedByAnAdminWhoConfirms(t *testing.T) {
	h := newReadOnlyHarness(t, []string{"read_products"})
	ctx := context.Background()
	code, page := h.link()
	if code != http.StatusOK || !strings.Contains(page, roShop) || !strings.Contains(page, roOrg) {
		t.Fatalf("callback = %d %s", code, page)
	}
	if _, err := hub.LookupByShop(ctx, hub.ProviderShopify, roShop); err == nil {
		t.Fatal("signing in connected the shop before anybody confirmed")
	}
	if code, body := h.confirm(page); code != http.StatusSeeOther {
		t.Fatalf("confirm = %d %s", code, body)
	}
	src, err := hub.LookupByShop(ctx, hub.ProviderShopify, roShop)
	if err != nil || src.OrgId != roOrg || src.App != roClientID || src.SyncMode != hub.SyncIngestOnly || len(src.Writes) != 0 {
		t.Fatalf("source = %+v %v", src, err)
	}
	if code, _ := h.confirm(page); code != http.StatusConflict {
		t.Fatalf("a confirmation used twice = %d", code)
	}
}

func TestWhatDoesNotConnectAShop(t *testing.T) {
	h := newReadOnlyHarness(t, []string{"read_products"})
	get := func(q url.Values) int {
		code, _ := h.do(httptest.NewRequest(http.MethodGet, "/v1/source/shopify/callback?"+q.Encode(), nil))
		return code
	}
	_, body := h.do(h.appRequest("/v1/source/shopify/link", `{}`))
	var out struct{ URL, State string }
	_ = json.Unmarshal([]byte(body), &out)
	code, state := h.iam.approve(t, out.URL)
	if got := get(url.Values{"code": {"guessed"}, "state": {state}}); got != http.StatusUnauthorized {
		t.Fatalf("a code IAM never issued = %d", got)
	}
	if got := get(url.Values{"code": {code}, "state": {state[:len(state)-4] + "AAAA"}}); got != http.StatusUnauthorized {
		t.Fatalf("an altered state = %d", got)
	}
	// A state is no confirmation ticket.
	req := httptest.NewRequest(http.MethodPost, "/v1/source/shopify/callback", strings.NewReader("ticket="+url.QueryEscape(state)))
	if got, _ := h.do(req); got != http.StatusUnauthorized {
		t.Fatalf("a state used as a ticket = %d", got)
	}
	h.iam.admin = false
	if got, page := h.link(); got != http.StatusForbidden || strings.Contains(page, "ticket") {
		t.Fatalf("a member = %d %s", got, page)
	}
	h.iam.admin = true

	// An expired state.
	_, body = h.do(h.appRequest("/v1/source/shopify/link", `{}`))
	_ = json.Unmarshal([]byte(body), &out)
	code, state = h.iam.approve(t, out.URL)
	later := h.at.Add(16 * time.Minute)
	h.svc.Now = func() time.Time { return later }
	if got := get(url.Values{"code": {code}, "state": {state}}); got != http.StatusUnauthorized {
		t.Fatalf("an expired state = %d", got)
	}
}

// A shop another organization holds stays there, whoever signs in.
func TestAShopStaysWithItsOrganization(t *testing.T) {
	h := newReadOnlyHarness(t, []string{"read_products"})
	_, page := h.link()
	h.confirm(page)
	h.iam.org = "intruder"
	if code, out := h.link(); code != http.StatusConflict || strings.Contains(out, "ticket") {
		t.Fatalf("another organization = %d %s", code, out)
	}
	src, _ := hub.LookupByShop(context.Background(), hub.ProviderShopify, roShop)
	if src.OrgId != roOrg {
		t.Fatalf("shop moved to %s", src.OrgId)
	}
}

// Two apps on one server: neither's session token or webhook passes as the
// other's, and a connected shop is heard through one app only.
func TestOneAppIsNeverAnother(t *testing.T) {
	const other, otherSecret = "custom-app", "custom-secret"
	h := newReadOnlyHarness(t, []string{"read_products"})
	h.svc.Config.Apps = append(h.svc.Config.Apps, shopify.App{ID: other, Secrets: []string{otherSecret}})
	token := func(aud, secret string) string {
		tok, err := shopify.SignSessionToken(shopify.SessionClaims{Issuer: "https://" + roShop + "/admin", Dest: "https://" + roShop,
			Audience: aud, Subject: "1", Exp: h.at.Unix() + 60, Nbf: h.at.Unix()}, secret)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	session := func(tok string) int {
		req := httptest.NewRequest(http.MethodPost, "/v1/source/shopify/link", strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+tok)
		code, _ := h.do(req)
		return code
	}
	hook := func(secret string) int {
		body := `{"shop_domain":"` + roShop + `"}`
		req := httptest.NewRequest(http.MethodPost, "/v1/source/shopify/webhook", strings.NewReader(body))
		req.Header.Set("X-Shopify-Shop-Domain", roShop)
		req.Header.Set("X-Shopify-Topic", "products/delete")
		req.Header.Set("X-Shopify-Hmac-Sha256", shopify.ComputeWebhookHMAC(secret, []byte(body)))
		code, _ := h.do(req)
		return code
	}
	for name, tok := range map[string]string{
		"first's secret, other's name": token(other, roClientSecret),
		"other's secret, first's name": token(roClientID, otherSecret),
		"an app not held":              token("stranger", otherSecret),
		"no app named":                 token("", roClientSecret),
	} {
		if got := session(tok); got != http.StatusUnauthorized {
			t.Fatalf("%s = %d", name, got)
		}
	}
	if session(token(roClientID, roClientSecret)) != 200 || session(token(other, otherSecret)) != 200 {
		t.Fatal("an app's own token is refused")
	}
	if hook(roClientSecret) != 200 || hook(otherSecret) != 200 || hook("stranger") != http.StatusUnauthorized {
		t.Fatal("an unconnected shop is heard from the apps held only")
	}
	_, page := h.link() // through the first app
	h.confirm(page)
	if got := session(token(other, otherSecret)); got != http.StatusConflict {
		t.Fatalf("the other app on a connected shop = %d", got)
	}
	if hook(roClientSecret) != 200 || hook(otherSecret) != http.StatusUnauthorized {
		t.Fatal("a connected shop is heard through its own app only")
	}
}
