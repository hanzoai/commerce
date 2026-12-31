// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/authz"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/idempotencykey"
	"hanzo.ai/commerce/secret"
	"hanzo.ai/commerce/source/hub"
)

// Connecting a shop to a Hanzo organization, from the app inside Shopify's
// admin:
//
//	POST /link      (session token) answers IAM's sign-in address. IAM refuses
//	                to be framed, so the app opens it as a top-level window.
//	GET  /callback  IAM's return: the code is redeemed here, with the PKCE
//	                verifier sealed in the state, and a page asks the person
//	                who signed in to confirm the shop and the organization.
//	POST /callback  that confirmation binds them.
//
// The confirmation is what stops a shop's staff sending somebody else's
// administrator a sign-in address that would bind the shop to their
// organization without their knowing which.

const (
	linkTime    = 15 * time.Minute
	confirmTime = 5 * time.Minute
)

// link is what a state or a confirmation ticket carries, sealed.
type link struct {
	Shop, App, Session, Verifier, Nonce string
	// Who signed in, and the organizations they may connect this shop to.
	Person, Email string
	Orgs          []string
	// Export is the data request this sign-in is for, when not a connection.
	Export string
	// Until is when the IAM token the person signed in with runs out.
	Until   int64
	Expires int64
}

var errLink = errors.New("shopify: invalid or expired link")

func linkAEAD(secret, use string) (cipher.AEAD, error) {
	key := sha512.Sum384([]byte("hanzo shopify " + use + "\x00" + secret))
	block, err := aes.NewCipher(key[:32])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func sealLink(l link, secret, use string) (string, error) {
	aead, err := linkAEAD(secret, use)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(l)
	if err != nil {
		return "", err
	}
	return l.App + "." + base64.RawURLEncoding.EncodeToString(aead.Seal(nil, nil, raw, []byte(l.App))), nil
}

// openLink opens a value sealed for use by one of the apps held.
func (s *Service) openLink(ctx context.Context, sealed, use string) (link, error) {
	id, body, _ := strings.Cut(sealed, ".")
	app, ok := s.Config.app(ctx, id)
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if !ok || id == "" || err != nil {
		return link{}, errLink
	}
	for _, sec := range app.Secrets {
		aead, err := linkAEAD(sec, use)
		if err != nil {
			return link{}, err
		}
		plain, err := aead.Open(nil, nil, raw, []byte(id))
		if err != nil {
			continue
		}
		var l link
		if json.Unmarshal(plain, &l) != nil || l.App != id || s.now().Unix() > l.Expires {
			break
		}
		return l, nil
	}
	return link{}, errLink
}

func random() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// issuer is the IAM that signs staff in, when its address can be trusted with a
// code: https, or this machine.
func (cfg Config) issuer() (string, bool) {
	at := cfg.Issuer
	if at == "" {
		at = issuer
	}
	u, err := url.Parse(at)
	if err != nil || u.Host == "" {
		return "", false
	}
	ip := net.ParseIP(u.Hostname())
	return strings.TrimRight(at, "/"), u.Scheme == "https" || u.Scheme == "http" && ip != nil && ip.IsLoopback()
}

var issuer = "https://hanzo.ai"

// SetIssuer names the deployment's IAM, once, at boot. "" leaves Hanzo's own.
func SetIssuer(at string) {
	if at != "" {
		issuer = at
	}
}

func (cfg Config) iamClient() string {
	if cfg.IAMClientID != "" {
		return cfg.IAMClientID
	}
	return "hanzo-shopify"
}

// redirectURI is the callback beside route, wherever the host mounted it.
func (s *Service) redirectURI(c *zip.Ctx, route string) string {
	return hub.PublicURL() + strings.TrimSuffix(c.Path(), route) + "callback"
}

// held reports the connected source of shop, when another app than app holds it.
func heldByAnother(ctx context.Context, shop, app string) bool {
	src, err := hub.LookupByShop(ctx, hub.ProviderShopify, shop)
	return err == nil && src.Status == hub.StatusActive && src.App != "" && src.App != app
}

func (s *Service) handleLink(c *zip.Ctx) error {
	claims, _, err := s.verifyAppSession(c)
	if err != nil {
		return refuseSession(c, err)
	}
	at, ok := s.Config.issuer()
	app, held := s.Config.app(c.Context(), claims.Audience)
	if !ok || !held {
		return c.JSON(http.StatusServiceUnavailable, map[string]any{"message": "Signing in is not configured."})
	}
	address, state, err := s.authorize(link{Shop: claims.Shop, App: app.ID, Session: claims.Subject + "/" + claims.Sid},
		app, at, s.redirectURI(c, "link"))
	if err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]any{"message": "Could not create link state."})
	}
	return c.JSON(http.StatusOK, map[string]any{"url": address, "state": state, "window": "top"})
}

// authorize is IAM's sign-in address for l, whose state carries it and the PKCE
// verifier back to the callback.
func (s *Service) authorize(l link, app App, at, redirect string) (string, string, error) {
	verifier := random()
	l.Verifier, l.Nonce, l.Expires = verifier, random(), s.now().Add(linkTime).Unix()
	state, err := sealLink(l, app.Secrets[0], "state")
	if err != nil {
		return "", "", err
	}
	challenge := sha256.Sum256([]byte(verifier)) // PKCE S256, as OAuth fixes it
	q := url.Values{
		"client_id":             {s.Config.iamClient()},
		"response_type":         {"code"},
		"scope":                 {"openid profile email"},
		"redirect_uri":          {redirect},
		"state":                 {state},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
	}
	return at + "/v1/iam/oauth/authorize?" + q.Encode(), state, nil

}

// signer is who signed in and the organizations they administer, with the
// names IAM gives them.
type signer struct {
	Person, Email string
	Orgs          []string
	Names         map[string]string
	Until         time.Time
}

// choice is an organization as the page offers it: the name IAM gives it, when
// it gives one, always with the id, since a name can be made to look like
// another.
type choice struct{ ID, Name string }

func choices(orgs []string, names map[string]string) []choice {
	out := make([]choice, len(orgs))
	for i, id := range orgs {
		out[i] = choice{ID: id, Name: names[id]}
	}
	return out
}

// names asks IAM, as the person who signed in, what each organization is called.
// One it does not name keeps its id.
func names(ctx context.Context, at, token string, orgs []string) map[string]string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out := map[string]string{}
	client := &http.Client{CheckRedirect: noRedirect}
	for _, org := range orgs {
		// IAM files every organization under its own reserved one.
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, at+"/v1/iam/organizations/"+authz.AdminOrg+"/"+url.PathEscape(org), nil)
		if err != nil {
			continue
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		var got struct {
			DisplayName string `json:"displayName"`
		}
		if resp.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&got) == nil {
			out[org] = strings.TrimSpace(got.DisplayName)
		}
		_ = resp.Body.Close()
	}
	return out
}

// administered are the organizations of claims a shop can be connected to: each
// one `orgs` says its holder owns or administers.
func administered(ctx context.Context, claims *authz.Claims) []string {
	out := []string{}
	for _, org := range hub.Administers(claims) {
		if _, err := hub.OrgDB(ctx, org); err == nil && !secret.Like(org) {
			out = append(out, org)
		}
	}
	return out
}

// signedIn redeems code at IAM and answers who signed in.
func (s *Service) signedIn(ctx context.Context, code, verifier, redirect string) (signer, error) {
	at, ok := s.Config.issuer()
	if !ok {
		return signer{}, errLink
	}
	form := url.Values{"grant_type": {"authorization_code"}, "client_id": {s.Config.iamClient()},
		"code": {code}, "code_verifier": {verifier}, "redirect_uri": {redirect}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, at+"/v1/iam/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return signer{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := (&http.Client{Timeout: 15 * time.Second, CheckRedirect: noRedirect}).Do(req)
	if err != nil {
		return signer{}, err
	}
	defer resp.Body.Close()
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out) != nil {
		return signer{}, errors.New("shopify: IAM refused the sign-in")
	}
	// The token came straight from IAM over this request, which is what proves
	// it (OpenID Connect Core 3.1.3.7); what it says is still checked.
	parts := strings.Split(out.AccessToken, ".")
	if len(parts) != 3 {
		return signer{}, errLink
	}
	body, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return signer{}, errLink
	}
	claims := &authz.Claims{}
	if json.Unmarshal(body, claims) != nil || strings.TrimRight(claims.Issuer, "/") != at ||
		!slices.Contains([]string(claims.Audience), s.Config.iamClient()) ||
		claims.ExpiresAt == nil || s.now().After(claims.ExpiresAt.Time) {
		return signer{}, errLink
	}
	who := signer{Person: claims.Subject, Email: claims.Email, Orgs: administered(ctx, claims), Until: claims.ExpiresAt.Time}
	if claims.Subject == "" || len(who.Orgs) == 0 {
		return signer{}, errNotAdmin
	}
	who.Names = names(ctx, at, out.AccessToken, who.Orgs)
	return who, nil
}

var errNotAdmin = errors.New("shopify: only an administrator of the organization connects a shop")

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// The wording of these pages is proposed, not approved.
var linkPage = template.Must(template.New("link").Parse(`<!doctype html><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Hanzo</title>
<style>` + linkStyle + `</style>
{{if .Ticket}}<form method="post"><input type="hidden" name="ticket" value="{{.Ticket}}">
{{if gt (len .Orgs) 1}}<fieldset><legend>Connect <strong>{{.Shop}}</strong> to which Hanzo organization?</legend>
{{range .Orgs}}<label><input type="radio" name="org" value="{{.ID}}" required> {{if .Name}}{{.Name}} {{end}}<small>{{.ID}}</small></label>
{{end}}</fieldset>
{{else}}{{with index .Orgs 0}}<p>Connect <strong>{{$.Shop}}</strong> to the Hanzo organization <strong>{{if .Name}}{{.Name}} {{end}}<small>{{.ID}}</small></strong>?</p>
<input type="hidden" name="org" value="{{.ID}}">{{end}}
{{end}}<button>Connect</button></form>
{{else}}<p>{{.Message}}</p>{{end}}`))

// linkStyle keeps long names inside a narrow screen and each choice a line a
// finger can hit. The policy admits this style and no other.
const linkStyle = `body{overflow-wrap:anywhere;margin:1rem}fieldset{min-width:0}label{display:block;padding:.75rem 0}small{opacity:.75}button{padding:.75rem 1.5rem}`

var linkStyleHash = func() string {
	sum := sha256.Sum256([]byte(linkStyle)) // as CSP fixes it
	return base64.StdEncoding.EncodeToString(sum[:])
}()

func page(c *zip.Ctx, status int, v map[string]any) error {
	c.SetHeader("Content-Type", "text/html; charset=utf-8")
	c.SetHeader("Content-Security-Policy", "default-src 'none'; style-src 'sha256-"+linkStyleHash+"'; frame-ancestors 'none'")
	c.SetHeader("X-Frame-Options", "DENY")
	c.SetHeader("Referrer-Policy", "no-referrer")
	c.SetHeader("Cache-Control", "no-store")
	var b strings.Builder
	if err := linkPage.Execute(&b, v); err != nil {
		return err
	}
	return c.Bytes(status, []byte(b.String()))
}

const notAdmin = "Only an administrator of the organization can connect a store."

const taken = "This Shopify store is already connected to another Hanzo organization."

func (s *Service) handleCallback(c *zip.Ctx) error {
	ctx := c.Context()
	l, err := s.openLink(ctx, c.Query("state"), "state")
	if err != nil {
		return page(c, http.StatusUnauthorized, map[string]any{"Message": "This link has expired. Start again from the app."})
	}
	who, err := s.signedIn(ctx, c.Query("code"), l.Verifier, hub.PublicURL()+c.Path())
	switch {
	case errors.Is(err, errNotAdmin):
		return page(c, http.StatusForbidden, map[string]any{"Message": notAdmin})
	case err != nil:
		log.Warn("shopify: linking %s: %v", l.Shop, err)
		return page(c, http.StatusUnauthorized, map[string]any{"Message": "Signing in failed. Start again from the app."})
	}
	if l.Export != "" {
		return s.export(c, l.Export, who)
	}
	// A connected shop stays with its organization: that one is the only
	// choice, for somebody who administers it.
	if prior, err := hub.LookupByShop(ctx, hub.ProviderShopify, l.Shop); err == nil && prior.Status == hub.StatusActive {
		if !slices.Contains(who.Orgs, prior.OrgId) {
			return page(c, http.StatusConflict, map[string]any{"Message": taken})
		}
		who.Orgs = []string{prior.OrgId}
	}
	l.Person, l.Email, l.Orgs, l.Until, l.Verifier, l.Expires = who.Person, who.Email, who.Orgs, who.Until.Unix(), "", s.now().Add(confirmTime).Unix()
	app, _ := s.Config.app(ctx, l.App)
	ticket, err := sealLink(l, app.Secrets[0], "confirm")
	if err != nil {
		return err
	}
	return page(c, http.StatusOK, map[string]any{"Shop": l.Shop, "Orgs": choices(l.Orgs, who.Names), "Ticket": ticket})
}

func (s *Service) handleConfirm(c *zip.Ctx) error {
	ctx := c.Context()
	form, _ := url.ParseQuery(string(c.Body()))
	l, err := s.openLink(ctx, form.Get("ticket"), "confirm")
	if err != nil {
		return page(c, http.StatusUnauthorized, map[string]any{"Message": "This link has expired. Start again from the app."})
	}
	// The choice is checked against what was sealed at sign-in, never taken
	// from the page.
	org := form.Get("org")
	if !slices.Contains(l.Orgs, org) {
		return page(c, http.StatusForbidden, map[string]any{"Message": notAdmin})
	}
	once := sha256.Sum256([]byte(l.Nonce))
	rec, used, err := idempotencykey.Begin(hub.SystemDB(ctx), "shopify-link", base64.RawURLEncoding.EncodeToString(once[:]))
	if err != nil {
		return page(c, http.StatusServiceUnavailable, map[string]any{"Message": "Try again in a moment."})
	}
	if used {
		return page(c, http.StatusConflict, map[string]any{"Message": "This link was already used."})
	}
	// A shop connected to this organization keeps its source and mode; a new
	// one is read, never written, until staff switch writes on.
	mode, sourceID, from := hub.SyncIngestOnly, "", ""
	if prior, err := hub.LookupByShop(ctx, hub.ProviderShopify, l.Shop); err == nil {
		if prior.OrgId != org {
			from = prior.OrgId
		} else {
			sourceID = prior.SourceId
			if prior.Status == hub.StatusActive && hub.ValidSyncMode(prior.SyncMode) {
				mode = prior.SyncMode
			}
		}
	}
	record, err := hub.RecordShopConnection(ctx, hub.ShopConnection{Shop: l.Shop, Person: l.Person, Email: l.Email, OrgId: org, FromOrgId: from})
	if err != nil {
		log.Warn("shopify: recording the connection of %s: %v", l.Shop, err, ctx)
		return page(c, http.StatusServiceUnavailable, map[string]any{"Message": "Try again in a moment."})
	}
	_, err = hub.RegisterSource(ctx, hub.RegisterInput{OrgId: org, SourceId: sourceID, Provider: hub.ProviderShopify,
		Shop: l.Shop, App: l.App, SyncMode: mode, Proven: true}) // the state came from Shopify's session token
	if errors.Is(err, hub.ErrKeyStillLive) {
		_ = rec.Delete() // the same page works once the key is ended
		log.Warn("shopify: handing over %s: %v", l.Shop, err, ctx)
		return page(c, http.StatusServiceUnavailable, map[string]any{"Message": "Try again in a moment."})
	}
	_ = idempotencykey.Complete(rec, "ok")
	switch {
	case errors.Is(err, hub.ErrSourceConflict):
		return page(c, http.StatusConflict, map[string]any{"Message": taken})
	case err != nil:
		log.Warn("shopify: connecting %s: %v", l.Shop, err)
		return page(c, http.StatusBadRequest, map[string]any{"Message": "The store could not be connected."})
	}
	// This Shopify user may now act on the shop, for this organization.
	staff, _, _ := strings.Cut(l.Session, "/")
	if err := hub.SignInStaff(ctx, l.Shop, l.App, staff, org, l.Person, s.now(), time.Unix(l.Until, 0)); err != nil {
		log.Warn("shopify: signing staff of %s in: %v", l.Shop, err, ctx)
		return page(c, http.StatusServiceUnavailable, map[string]any{"Message": "Try again in a moment."})
	}
	record.Done = true
	if err := record.Put(); err != nil {
		log.Warn("shopify: recording the connection of %s: %v", l.Shop, err, ctx)
	}
	log.Info("audit: %s (%s) connected %s to %s, held before by %q", l.Person, l.Email, l.Shop, org, from, ctx)
	back := "https://admin.shopify.com/store/" + url.PathEscape(strings.TrimSuffix(l.Shop, ".myshopify.com")) + "/apps/hanzo"
	if s.Driver.Origin != "" {
		back = s.Driver.base(l.Shop) + "/admin/apps/hanzo"
	}
	return c.Redirect(http.StatusSeeOther, back)
}
