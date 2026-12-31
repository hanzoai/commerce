// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// iamDouble is IAM's token endpoint: a code is good once, for the client, the
// redirect and the PKCE challenge it was issued to.
type iamDouble struct {
	url string
	now func() time.Time

	mu    sync.Mutex
	codes map[string]url.Values // the authorize request
	// Who signs in next.
	org   string
	admin bool
	// also are the other organizations they belong to, org to role.
	also [][2]string
	// appOrg owns a shared application: every token's owner is it.
	appOrg string
	// names are the organizations' display names; one absent is not answered.
	names map[string]string
	token string
}

func newIAM(t *testing.T, now func() time.Time) *iamDouble {
	d := &iamDouble{now: now, codes: map[string]url.Values{}, org: roOrg, admin: true}
	srv := httptest.NewServer(d)
	t.Cleanup(srv.Close)
	d.url = srv.URL
	return d
}

// approve is the person signing in at the authorize address: it answers the
// code and state IAM would send the browser back with.
func (d *iamDouble) approve(t *testing.T, authorize string) (code, state string) {
	t.Helper()
	u, err := url.Parse(authorize)
	if err != nil || !strings.HasPrefix(authorize, d.url+"/v1/iam/oauth/authorize?") {
		t.Fatalf("authorize address %q", authorize)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	code = "code-" + u.Query().Get("state")[:8] + u.Query().Get("code_challenge")[:8]
	d.codes[code] = u.Query()
	return code, u.Query().Get("state")
}

func (d *iamDouble) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	// An organization, to whoever holds the token just issued.
	if org, ok := strings.CutPrefix(r.URL.Path, "/v1/iam/organizations/admin/"); ok && r.Method == http.MethodGet {
		name, known := d.names[org]
		if !known || r.Header.Get("Authorization") != "Bearer "+d.token {
			http.Error(w, "{}", http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"name": org, "displayName": name})
		return
	}
	_ = r.ParseForm()
	asked, ok := d.codes[r.Form.Get("code")]
	delete(d.codes, r.Form.Get("code"))
	sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
	if r.URL.Path != "/v1/iam/oauth/token" || !ok || asked.Get("code_challenge") != base64.RawURLEncoding.EncodeToString(sum[:]) ||
		asked.Get("redirect_uri") != r.Form.Get("redirect_uri") || asked.Get("client_id") != r.Form.Get("client_id") {
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
		return
	}
	role := "member"
	if d.admin {
		role = "admin"
	}
	orgs := []map[string]any{{"org": d.org, "role": role}}
	for _, m := range d.also {
		orgs = append(orgs, map[string]any{"org": m[0], "role": m[1]})
	}
	owner := d.org
	if d.appOrg != "" {
		owner = d.appOrg
	}
	claims, _ := json.Marshal(map[string]any{"iss": d.url, "aud": r.Form.Get("client_id"), "sub": "usr_1", "email": "ada@example.com",
		"exp": d.now().Add(time.Hour).Unix(), "owner": owner, "type": "access", "orgs": orgs})
	enc := base64.RawURLEncoding.EncodeToString
	d.token = enc([]byte(`{"alg":"ML-DSA-65"}`)) + "." + enc(claims) + ".sig"
	_ = json.NewEncoder(w).Encode(map[string]string{"access_token": d.token})
}

var ticketRe = regexp.MustCompile(`name="ticket" value="([^"]+)"`)

// link asks the app for the sign-in address and follows it to IAM and back,
// answering the callback's page.
func (h *readOnlyHarness) link() (int, string) {
	h.t.Helper()
	code, body := h.do(h.appRequest("/v1/source/shopify/link", `{}`))
	var out struct{ URL, Window string }
	if code != http.StatusOK || json.Unmarshal([]byte(body), &out) != nil || out.Window != "top" {
		h.t.Fatalf("/link = %d: %s", code, body)
	}
	got, state := h.iam.approve(h.t, out.URL)
	return h.do(httptest.NewRequest(http.MethodGet, "/v1/source/shopify/callback?"+url.Values{"code": {got}, "state": {state}}.Encode(), nil))
}

var orgRe = regexp.MustCompile(`name="org" value="([^"]+)"`)

// offered are the organizations the callback's page offers.
func offered(page string) []string {
	out := []string{}
	for _, m := range orgRe.FindAllStringSubmatch(page, -1) {
		out = append(out, m[1])
	}
	return out
}

// confirm is the person pressing the button on the callback's page, with the
// organization it offers first.
func (h *readOnlyHarness) confirm(page string) (int, string) {
	h.t.Helper()
	org := ""
	if o := offered(page); len(o) > 0 {
		org = o[0]
	}
	return h.confirmAs(page, org)
}

// confirmAs posts the page's ticket with org, offered or not.
func (h *readOnlyHarness) confirmAs(page, org string) (int, string) {
	h.t.Helper()
	m := ticketRe.FindStringSubmatch(page)
	if m == nil {
		h.t.Fatalf("no confirmation in %s", page)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/source/shopify/callback", strings.NewReader(url.Values{"ticket": {m[1]}, "org": {org}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := h.app.Test(req)
	if err != nil {
		h.t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}
