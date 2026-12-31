// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopifytest

import (
	"encoding/json"
	"html/template"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"hanzo.ai/commerce/source/shopify"
	"hanzo.ai/commerce/source/shopify/app"
)

// The double as the shop's admin:
//
//	GET      /admin/apps/hanzo   the app, framed
//	GET      /admin/app-bridge.js  shopify.idToken(), for the framed app
//	GET      /admin/token        a session token, to the app's origin only
//	GET      /admin/visit        a storefront visit running the web pixel
//	GET/POST /admin/events       what the pixel sent

// SessionToken is a token as Shopify signs one for the framed app.
func (s *Shop) SessionToken(now time.Time) (string, error) {
	s.mu.Lock()
	s.seq++
	id := strconv.Itoa(s.seq)
	s.mu.Unlock()
	origin, secret := "https://"+s.data.Shop, s.ClientSecret
	if secret == "" {
		secret = s.Secret
	}
	return shopify.SignSessionToken(shopify.SessionClaims{
		Issuer: origin + "/admin", Dest: origin, Audience: s.ClientID, Subject: "1",
		Exp: now.Add(time.Minute).Unix(), Nbf: now.Unix(), Iat: now.Unix(), Jti: "jti-" + id, Sid: "sid-" + id,
	}, secret)
}

var framed = template.Must(template.New("framed").Parse(`<!doctype html><meta charset="utf-8">
<title>Shopify test double</title>
<h1>TEST DOUBLE: the admin of {{.Shop}}</h1>
<p><a href="{{.At}}/admin/visit">Visit the shop</a> <a href="{{.At}}/admin/events">Events received</a></p>
<iframe title="app" src="{{.App}}" style="width:100%;height:70vh"></iframe>`))

const bridge = `(() => {
  const at = document.currentScript.src.replace(/\/admin\/app-bridge\.js.*$/, '');
  window.shopify = {idToken: () => fetch(at + '/admin/token').then((r) => r.text())};
})();
`

var visit = template.Must(template.New("visit").Parse(`<!doctype html><meta charset="utf-8">
<title>Shopify test double</title>
<h1>TEST DOUBLE: a visit to {{.Shop}}</h1>
<script type="importmap">{"imports":{"@shopify/web-pixels-extension":"{{.At}}/admin/pixel/register.js"}}</script>
<p id="state">{{if .Settings}}The pixel is installed.{{else}}No pixel is installed.{{end}}</p>
<button data-event="product_viewed">view a product</button>
<button data-event="product_added_to_cart">add to cart</button>
<button data-event="checkout_completed">complete a checkout</button>
{{if .Settings}}<script>
  // What Shopify's sandbox would hand the pixel, and where its events land.
  window.pixel = {settings: {{.Settings}}, shop: {{.Shop}}, heard: {}};
  const send = window.fetch;
  window.fetch = (url, o) => String(url).includes('/v1/event') ? send({{.Events}}, o) : send(url, o);
  document.querySelectorAll('button').forEach((b) => b.addEventListener('click', () => {
    const name = b.dataset.event;
    (window.pixel.heard[name] || []).forEach((hear) => hear({
      id: crypto.randomUUID(), name, timestamp: new Date().toISOString(), clientId: 'visitor-1',
      context: {document: {location: {href: location.href}}},
      data: name === 'checkout_completed'
        ? {checkout: {totalPrice: {amount: 50, currencyCode: {{.Currency}}}}}
        : {productVariant: {id: '1', product: {id: '1'}}, cartLine: {quantity: 1, merchandise: {id: '1', product: {id: '1'}}}},
    }));
  }));
</script>
<script type="module" src="{{.At}}/admin/pixel/index.js"></script>{{end}}`))

const registerShim = `export function register(start) {
  const p = window.pixel;
  start({
    settings: p.settings,
    init: {data: {shop: {myshopifyDomain: p.shop}}},
    analytics: {subscribe: (name, hear) => (p.heard[name] ||= []).push(hear)},
  });
}
`

func (s *Shop) adminPages(w http.ResponseWriter, r *http.Request) {
	script := func(body string) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		_, _ = io.WriteString(w, body)
	}
	html := func(t *template.Template, v any) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = t.Execute(w, v)
	}
	s.mu.Lock()
	shop, currency, settings, appURL := s.data.Shop, s.data.Currency, s.pixel, s.App
	s.mu.Unlock()
	switch path := r.URL.Path; {
	case path == "/admin/apps/hanzo" && appURL != "":
		html(framed, map[string]any{"At": s.At, "Shop": shop, "App": appURL + "?shop=" + url.QueryEscape(shop) + "&embedded=1"})
	case path == "/admin/app-bridge.js":
		script(bridge)
	case path == "/admin/token" && appURL != "":
		// Only the framed app may read it from a browser.
		if at, err := url.Parse(appURL); err == nil {
			own := at.Scheme + "://" + at.Host
			if from := r.Header.Get("Origin"); from != "" && from != own {
				http.Error(w, "not the app", http.StatusForbidden)
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", own)
		}
		token, err := s.SessionToken(time.Now())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, token)
	case path == "/admin/visit":
		var parsed map[string]any
		_ = json.Unmarshal([]byte(settings), &parsed)
		html(visit, map[string]any{"At": s.At, "Events": s.At + "/admin/events", "Shop": shop, "Currency": currency, "Settings": parsed})
	case path == "/admin/pixel/register.js":
		script(registerShim)
	case strings.HasPrefix(path, "/admin/pixel/"):
		body, err := fs.ReadFile(app.Files, "extensions/hanzo-pixel/src/"+strings.TrimPrefix(path, "/admin/pixel/"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		script(string(body))
	case path == "/admin/events" && r.Method == http.MethodPost:
		body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
		if !json.Valid(body) {
			http.Error(w, "not JSON", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		// With no pixel installed Shopify runs none: nothing is heard.
		if s.pixel != "" {
			s.captured = append(s.captured, body)
		}
		s.mu.Unlock()
	case path == "/admin/events":
		reply(w, s.Captured())
	default:
		http.NotFound(w, r)
	}
}

// Captured are the batches the pixel sent.
func (s *Shop) Captured() []json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]json.RawMessage{}, s.captured...)
}
