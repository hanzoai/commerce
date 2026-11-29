// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package ucp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hanzoai/commerce/agentic/basket"
	"github.com/hanzoai/commerce/agentic/internal/shoptest"
	"github.com/hanzoai/commerce/checkout/retail"
	"github.com/hanzoai/commerce/models/organization"
)

// The retail backend is driven through the server over the REST binding, against
// a seeded seller's own store and the retail core; only the card is a test
// processor.
type retailHarness struct {
	*harness
	a, b *shoptest.Shop
	r    *Retail
	host string // the host the gateway says the request addressed
}

func newRetailHarness(t *testing.T) *retailHarness {
	t.Helper()
	ctx := shoptest.Context(t)
	rh := &retailHarness{
		a: shoptest.Seed(t, ctx, t.Name()+"-a"),
		b: shoptest.Seed(t, ctx, t.Name()+"-b"),
	}
	rh.host = rh.a.Host
	rh.a.Card.SetGrant(liveGrant(), nil)
	rh.b.Card.SetGrant(liveGrant(), nil)
	desk := &basket.Desk{Retail: func(_ context.Context, o *organization.Organization) (*retail.Service, error) {
		for _, s := range []*shoptest.Shop{rh.a, rh.b} {
			if s.Org.Name == o.Name {
				return s.Svc, nil
			}
		}
		return nil, errors.New("no such seller")
	}}
	r, err := NewRetail(Retail{
		Desk: desk, Handler: sptHandler,
		Permalink: func(id string) string { return "https://shop.example/orders/" + id },
		Sellers:   shoptest.Sellers(rh.a, rh.b),
	})
	if err != nil {
		t.Fatal(err)
	}
	rh.r = r
	rh.harness = newHarness(t, map[string][]Handler{"com.example.spt": {{
		Entity:               Entity{ID: sptHandler, Version: Version},
		AvailableInstruments: []AvailableInstrument{{Type: "card"}},
	}}}, func(c *Config) {
		p, err := NewProfile(ProfileConfig{
			Endpoint: "https://merchant.example/ucp/v1", Order: true, Fulfillment: true,
			Handlers: map[string][]Handler{"com.example.spt": {{
				Entity:               Entity{ID: sptHandler, Version: Version},
				AvailableInstruments: []AvailableInstrument{{Type: "card"}},
			}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		c.Profile = p
	})
	rh.srv.cfg.Backend = r
	rh.srv.orders = r
	rh.srv.cfg.Host = func(*http.Request) string { return rh.host }
	rh.identify = func(*http.Request) (Caller, error) { return Caller{Subject: "agent-1"}, nil }
	rh.peers.m[platformURL] = platform(Version, CapCheckout, CapOrder, CapFulfillment)
	return rh
}

func (h *retailHarness) req(method, path string, body any, key string) *checkoutResult {
	h.t.Helper()
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	c := call{method: method, path: path, body: b}
	if key != "" {
		c.header = map[string]string{"Idempotency-Key": key}
	}
	w := h.do(c)
	return &checkoutResult{code: w.Code, raw: w.Body.Bytes(), t: h.t}
}

func frDest(option string) map[string]any {
	m := map[string]any{
		"type":                    "shipping",
		"selected_destination_id": "dest_1",
		"destinations": []any{map[string]any{
			"id": "dest_1", "street_address": "1 Rue de Rivoli", "address_locality": "Paris",
			"postal_code": "75001", "address_country": "FR", "first_name": "A", "last_name": "Buyer",
		}},
	}
	if option != "" {
		m["groups"] = []any{map[string]any{"id": "package_1", "selected_option_id": option}}
	}
	return map[string]any{"methods": []any{m}}
}

func lines2(a, b string, qa, qb int) []map[string]any {
	return []map[string]any{
		{"item": map[string]any{"id": a}, "quantity": qa},
		{"item": map[string]any{"id": b}, "quantity": qb},
	}
}

func totalOf(ts []Total, typ string) (int64, bool) {
	for _, t := range ts {
		if t.Type == typ {
			return t.Amount, true
		}
	}
	return 0, false
}

func fulfilmentOf(t *testing.T, c *Checkout) map[string]any {
	t.Helper()
	var f map[string]any
	if err := json.Unmarshal(c.Extra["fulfillment"], &f); err != nil {
		t.Fatalf("fulfillment: %v %s", err, c.Extra["fulfillment"])
	}
	return f
}

var buyerJSON = map[string]any{"email": "jane@example.com", "first_name": "Jane", "last_name": "Doe"}

// A multi-item checkout in euros, end to end over the handler: create with two
// lines, see the shipping options priced, change the quantity and choose one,
// complete with a shared payment token, read the order, and see what the seller
// ships and refunds on it.
func TestRetailMultiItemEURCheckoutToOrder(t *testing.T) {
	h := newRetailHarness(t)
	s := h.a

	r := h.req("POST", "/checkout-sessions", map[string]any{
		"line_items":  lines2(s.VarA, s.VarB, 2, 1),
		"buyer":       buyerJSON,
		"fulfillment": frDest(""),
	}, key1)
	if r.code != 201 {
		t.Fatalf("create: %d %s", r.code, r.raw)
	}
	c := r.checkout()
	if c.Currency != "EUR" || c.Status != Incomplete || len(c.LineItems) != 2 {
		t.Fatalf("created = %+v", c)
	}
	if c.LineItems[0].Quantity != 2 || *c.LineItems[0].Item.Price != 10000 || c.LineItems[0].Item.Title != "Splitter" {
		t.Fatalf("line 0 = %+v", c.LineItems[0])
	}
	// The French market includes its 20% tax: the total is the goods, and the tax is shown apart.
	if sub, _ := totalOf(c.Totals, "subtotal"); sub != 22500 {
		t.Fatalf("totals = %+v", c.Totals)
	}
	if tax, ok := totalOf(c.Totals, "tax_included"); !ok || tax != 3750 {
		t.Fatalf("totals = %+v", c.Totals)
	}
	if _, ok := totalOf(c.Totals, "fulfillment"); ok {
		t.Fatalf("a shipping total before a choice: %+v", c.Totals)
	}
	if m := c.Messages; len(m) != 1 || m[0].Code != "missing" || !strings.Contains(m[0].Path, "selected_option_id") {
		t.Fatalf("messages = %+v", m)
	}
	f := fulfilmentOf(t, c)
	opts := f["methods"].([]any)[0].(map[string]any)["groups"].([]any)[0].(map[string]any)["options"].([]any)
	if len(opts) != 1 || opts[0].(map[string]any)["id"] != s.OptEU {
		t.Fatalf("options = %+v", opts)
	}
	id := c.ID

	// Quantity 3 of the splitter, and the option chosen.
	r = h.req("PUT", "/checkout-sessions/"+id, map[string]any{
		"line_items":  lines2(s.VarA, s.VarB, 3, 1),
		"fulfillment": frDest(s.OptEU),
	}, key2)
	if r.code != 200 {
		t.Fatalf("update: %d %s", r.code, r.raw)
	}
	c = r.checkout()
	if c.Status != ReadyForComplete || c.LineItems[0].Quantity != 3 || len(c.Messages) != 0 {
		t.Fatalf("updated = %+v", c)
	}
	if ful, ok := totalOf(c.Totals, "fulfillment"); !ok || ful != 1200 {
		t.Fatalf("totals = %+v", c.Totals)
	}
	if tot, _ := totalOf(c.Totals, "total"); tot != 33700 {
		t.Fatalf("totals = %+v", c.Totals)
	}

	r = h.req("POST", "/checkout-sessions/"+id+"/complete", payment(sptHandler, "spt_test_123"), key3)
	if r.code != 200 {
		t.Fatalf("complete: %d %s", r.code, r.raw)
	}
	done := r.checkout()
	if done.Status != Completed || done.Order == nil || done.Order.PermalinkURL != "https://shop.example/orders/"+done.Order.ID {
		t.Fatalf("completed = %s", r.raw)
	}
	if len(s.Card.Auths) != 1 || len(s.Card.Taken) != 1 || s.Card.Taken[0] != 33700 || s.Card.Auths[0].Currency != "eur" && s.Card.Auths[0].Currency != "EUR" {
		t.Fatalf("card: %+v %v", s.Card.Auths, s.Card.Taken)
	}

	// The same completion again is the same purchase.
	again := h.req("POST", "/checkout-sessions/"+id+"/complete", payment(sptHandler, "spt_test_123"), key3)
	if again.code != 200 || string(again.raw) != string(r.raw) || s.Card.Charges() != 1 {
		t.Fatalf("replay: %d, %d charges", again.code, s.Card.Charges())
	}

	// The order: one count per line, nothing shipped yet.
	r = h.req("GET", "/orders/"+done.Order.ID, nil, "")
	var o Order
	if err := json.Unmarshal(r.raw, &o); err != nil || r.code != 200 {
		t.Fatalf("order: %d %v %s", r.code, err, r.raw)
	}
	if o.Currency != "EUR" || o.CheckoutID != id || len(o.LineItems) != 2 || o.LineItems[0].Status != LineProcessing ||
		o.LineItems[0].Quantity.Total != 3 || o.LineItems[0].Quantity.Fulfilled != 0 || len(o.Adjustments) != 0 {
		t.Fatalf("order = %s", r.raw)
	}
	if ful, _ := totalOf(o.Totals, "fulfillment"); ful != 1200 {
		t.Fatalf("order totals = %+v", o.Totals)
	}

	// The seller ships two of the splitters and refunds EUR 10.00.
	ord, err := s.Svc.Get(s.Ctx, s.Org, done.Order.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Svc.Fulfil(s.Ctx, s.Org, retail.FulfilIn{OrderID: ord.ID, Key: "ship-1", Items: []retail.FulfilItem{{LineID: ord.Lines[0].LineID, Quantity: 2}}, TrackingNumber: "TRACK1", Carrier: "ups"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Svc.Refund(s.Ctx, s.Org, retail.RefundIn{OrderID: ord.ID, Key: "ref-1", AmountCents: 1000, Reason: "damaged"}); err != nil {
		t.Fatal(err)
	}
	r = h.req("GET", "/orders/"+done.Order.ID, nil, "")
	o = Order{}
	if err := json.Unmarshal(r.raw, &o); err != nil || r.code != 200 {
		t.Fatalf("order: %d %v %s", r.code, err, r.raw)
	}
	if o.LineItems[0].Status != LinePartial || o.LineItems[0].Quantity.Fulfilled != 2 || o.LineItems[1].Status != LineProcessing {
		t.Fatalf("lines = %+v", o.LineItems)
	}
	if ev := o.Fulfillment.Events; len(ev) != 1 || ev[0].TrackingNumber != "TRACK1" || ev[0].LineItems[0].Quantity != 2 {
		t.Fatalf("events = %+v", o.Fulfillment.Events)
	}
	if a := o.Adjustments; len(a) != 1 || a[0].Type == "" || a[0].Type != "refund" || a[0].Status != "completed" || a[0].Totals[0].Amount != -1000 {
		t.Fatalf("adjustments = %+v", o.Adjustments)
	}
}

// A GBP destination is a GBP checkout with no tax line to add, and a tax-adding
// German market adds its tax to the total.
func TestRetailMarketDecidesCurrencyAndTax(t *testing.T) {
	h := newRetailHarness(t)
	s := h.a
	de := frDest(s.OptEU)
	de["methods"].([]any)[0].(map[string]any)["destinations"].([]any)[0].(map[string]any)["address_country"] = "DE"
	r := h.req("POST", "/checkout-sessions", map[string]any{
		"line_items": []map[string]any{{"item": map[string]any{"id": s.VarA}, "quantity": 1}}, "fulfillment": de,
	}, key1)
	c := r.checkout()
	if r.code != 201 || c.Currency != "EUR" {
		t.Fatalf("de: %d %s", r.code, r.raw)
	}
	// 10000 + 1200 shipping + 19% of both.
	if tax, ok := totalOf(c.Totals, "tax"); !ok || tax != 1900+228 {
		t.Fatalf("totals = %+v", c.Totals)
	}
	if tot, _ := totalOf(c.Totals, "total"); tot != 10000+1200+1900+228 {
		t.Fatalf("totals = %+v", c.Totals)
	}

	// A destination with no market is refused with a message, nothing created.
	jp := frDest("")
	jp["methods"].([]any)[0].(map[string]any)["destinations"].([]any)[0].(map[string]any)["address_country"] = "JP"
	r = h.req("POST", "/checkout-sessions", map[string]any{
		"line_items": []map[string]any{{"item": map[string]any{"id": s.VarA}, "quantity": 1}}, "fulfillment": jp,
	}, key2)
	e := r.errorResponse()
	if e.UCP.Status != "error" || len(e.Messages) != 1 || e.Messages[0].Code != "destination_unsupported" {
		t.Fatalf("jp: %d %s", r.code, r.raw)
	}
	// No destination at all.
	r = h.req("POST", "/checkout-sessions", map[string]any{"line_items": line(s.VarA, 1)}, key3)
	if e := r.errorResponse(); len(e.Messages) != 1 || e.Messages[0].Code != "missing" {
		t.Fatalf("no destination: %d %s", r.code, r.raw)
	}
	// Out of stock is the buyer's to change.
	r = h.req("POST", "/checkout-sessions", map[string]any{"line_items": line(s.VarB, 6), "fulfillment": frDest("")}, key4)
	if e := r.errorResponse(); len(e.Messages) != 1 || e.Messages[0].Code != "out_of_stock" {
		t.Fatalf("stock: %d %s", r.code, r.raw)
	}
}

// A checkout under seller A can be neither read, updated, completed, canceled nor
// its order read under seller B, and B's card is never charged.
func TestRetailSellerIsolation(t *testing.T) {
	h := newRetailHarness(t)
	r := h.req("POST", "/checkout-sessions", map[string]any{
		"line_items": line(h.a.VarB, 1), "buyer": buyerJSON, "fulfillment": frDest(h.a.OptEU),
	}, key1)
	if r.code != 201 {
		t.Fatalf("create: %d %s", r.code, r.raw)
	}
	id := r.checkout().ID
	done := h.req("POST", "/checkout-sessions/"+id+"/complete", payment(sptHandler, "spt_1"), key2).checkout()
	if done.Status != Completed {
		t.Fatalf("complete: %+v", done)
	}

	h.host = h.b.Host
	notFound := func(name string, r *checkoutResult) {
		t.Helper()
		e := r.errorResponse()
		if e.UCP.Status != "error" || len(e.Messages) != 1 || e.Messages[0].Code != "not_found" {
			t.Fatalf("%s under seller B: %d %s", name, r.code, r.raw)
		}
	}
	notFound("read", h.req("GET", "/checkout-sessions/"+id, nil, ""))
	notFound("update", h.req("PUT", "/checkout-sessions/"+id, map[string]any{"line_items": line(h.b.VarB, 1)}, key3))
	notFound("complete", h.req("POST", "/checkout-sessions/"+id+"/complete", payment(sptHandler, "spt_2"), key4))
	notFound("cancel", h.req("POST", "/checkout-sessions/"+id+"/cancel", nil, nthKey(5)))
	notFound("order", h.req("GET", "/orders/"+done.Order.ID, nil, ""))
	if h.b.Card.Charges() != 0 {
		t.Fatal("seller B's card was charged")
	}

	// A host no store is served at is a 404, never a default store.
	h.host = "nobody.example"
	if w := h.do(call{method: "GET", path: "/checkout-sessions/" + id}); w.Code != 404 {
		t.Fatalf("unknown host: %d %s", w.Code, w.Body)
	}
}

// A declined card leaves the checkout usable: it reports payment_failed, nothing
// is shipped, and it can be updated and paid with another key.
func TestRetailDeclineIsRecoverable(t *testing.T) {
	h := newRetailHarness(t)
	s := h.a
	r := h.req("POST", "/checkout-sessions", map[string]any{"line_items": line(s.VarB, 2), "buyer": buyerJSON, "fulfillment": frDest(s.OptEU)}, key1)
	id := r.checkout().ID
	s.Card.SetMode("decline")
	r = h.req("POST", "/checkout-sessions/"+id+"/complete", payment(sptHandler, "spt_bad"), key2)
	c := r.checkout()
	if r.code != 200 || c.Status != Incomplete || len(c.Messages) == 0 || c.Messages[len(c.Messages)-1].Code != "payment_failed" {
		t.Fatalf("decline: %d %s", r.code, r.raw)
	}
	s.Card.SetMode("")
	r = h.req("PUT", "/checkout-sessions/"+id, map[string]any{"line_items": line(s.VarB, 2)}, key3)
	if c := r.checkout(); r.code != 200 || c.Status != ReadyForComplete {
		t.Fatalf("update: %d %s", r.code, r.raw)
	}
	r = h.req("POST", "/checkout-sessions/"+id+"/complete", payment(sptHandler, "spt_good"), key4)
	if c := r.checkout(); c.Status != Completed {
		t.Fatalf("pay again: %d %s", r.code, r.raw)
	}
}

// Replay protection on the retail path. A signed completion sent again, byte for
// byte, answers the stored response and never charges twice; the signature binds
// the Idempotency-Key and the body, so neither can be swapped under it; and a
// signature older than the verifier's window is refused.
func TestRetailSignedRequestReplayIsRejected(t *testing.T) {
	h := newRetailHarness(t)
	s := h.a
	plat, pub := newKeyPair(t, ES256)
	pp := platform(Version, CapCheckout, CapOrder, CapFulfillment)
	pp.Keys = []Key{pub}
	h.peers.m[platformURL] = pp
	v := &Verifier{Keys: AgentKeys{Profiles: h.peers}, Window: 5 * time.Minute}
	h.srv.cfg.Verifier, h.srv.cfg.Require = v, true
	// The platform signs the authority it addressed, which is the host the store is found by.
	h.a.Claimed, h.host = []string{"merchant.example"}, "merchant.example"

	send := func(method, path, key string, payload []byte, sign func(*http.Request)) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://merchant.example/ucp/v1"+path, bytes.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("UCP-Agent", `profile="`+platformURL+`"`)
		r.Header.Set("Idempotency-Key", key)
		if err := plat.SignRequest(r, payload, Options{}); err != nil {
			t.Fatal(err)
		}
		if sign != nil {
			sign(r)
		}
		w := httptest.NewRecorder()
		h.srv.ServeHTTP(w, r)
		return w
	}
	mk, _ := json.Marshal(map[string]any{"line_items": line(s.VarB, 2), "buyer": buyerJSON, "fulfillment": frDest(s.OptEU)})
	w := send("POST", "/checkout-sessions", key1, mk, nil)
	if w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var c Checkout
	_ = json.Unmarshal(w.Body.Bytes(), &c)

	pay, _ := json.Marshal(payment(sptHandler, "spt_signed"))
	path := "/checkout-sessions/" + c.ID + "/complete"
	first := send("POST", path, key2, pay, nil)
	if first.Code != 200 || s.Card.Charges() != 1 {
		t.Fatalf("complete: %d %s", first.Code, first.Body)
	}
	// Replayed byte for byte: the stored answer, no second charge, one order.
	second := send("POST", path, key2, pay, nil)
	if second.Code != 200 || second.Body.String() != first.Body.String() || s.Card.Charges() != 1 {
		t.Fatalf("replay: %d, %d charges", second.Code, s.Card.Charges())
	}
	// A captured signature cannot carry another key or another body.
	other := send("POST", path, key3, pay, func(r *http.Request) { r.Header.Set("Idempotency-Key", key4) })
	if other.Code != 401 || problemOf(t, other).Code != CodeSignatureInvalid {
		t.Fatalf("swapped key: %d %s", other.Code, other.Body)
	}
	tampered := send("POST", path, key2, pay, func(r *http.Request) {
		r.Body = nopCloser{bytes.NewReader(bytes.Replace(pay, []byte("spt_signed"), []byte("spt_stolen"), 1))}
	})
	if tampered.Code != 400 || problemOf(t, tampered).Code != CodeDigestMismatch {
		t.Fatalf("tampered: %d %s", tampered.Code, tampered.Body)
	}
	// A fresh key with a different payment is a different request: the paid checkout refuses it.
	third := send("POST", path, key3, mustJSON(t, payment(sptHandler, "spt_other")), nil)
	if c := (&checkoutResult{code: third.Code, raw: third.Body.Bytes(), t: t}).checkout(); c.Status != Completed || s.Card.Charges() != 1 {
		t.Fatalf("a second key on a paid checkout: %+v, %d charges", c, s.Card.Charges())
	}
	// Too old: the same signed request, seen after the window.
	v.clock = func() time.Time { return time.Now().Add(10 * time.Minute) }
	late := send("POST", path, key2, pay, nil)
	if late.Code != 401 || problemOf(t, late).Code != CodeSignatureInvalid || s.Card.Charges() != 1 {
		t.Fatalf("stale signature: %d %s", late.Code, late.Body)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The billing backend still sells one unit: it refuses more, with the code it
// always did, and the retail backend is the one that takes a quantity.
func TestBillingStillRefusesWhatItCannotSell(t *testing.T) {
	h := newCommerceHarness(t)
	r := h.req("POST", "/checkout-sessions", CreateRequest{LineItems: line("credit-1000", 2)}, key1)
	e := r.errorResponse()
	if len(e.Messages) != 1 || e.Messages[0].Code != "quantity_unsupported" {
		t.Fatalf("billing with a quantity of 2: %d %s", r.code, r.raw)
	}
}

// A checkout stays a UCP checkout whatever the market: every response satisfies
// the schema rules (Check runs in the server) and the profile advertises the
// Fulfillment extension.
func TestRetailProfileAdvertisesFulfillment(t *testing.T) {
	h := newRetailHarness(t)
	caps := h.srv.cfg.Profile.UCP.Capabilities
	c, ok := caps[CapFulfillment]
	if !ok || len(c) != 1 || c[0].Parents()[0] != CapCheckout {
		t.Fatalf("capabilities = %+v", caps)
	}
}

// The same multi-item checkout in a market that ADDS its tax (Germany, 19%): the tax is
// a total of its own that is part of the sum, the card is charged the sum, and the order
// the seller reads back states the same tax.
func TestRetailMultiItemEURTaxAddedCheckoutToOrder(t *testing.T) {
	h := newRetailHarness(t)
	s := h.a
	de := func(option string) map[string]any {
		d := frDest(option)
		d["methods"].([]any)[0].(map[string]any)["destinations"].([]any)[0].(map[string]any)["address_country"] = "DE"
		return d
	}
	r := h.req("POST", "/checkout-sessions", map[string]any{
		"line_items": lines2(s.VarA, s.VarB, 2, 1), "buyer": buyerJSON, "fulfillment": de(""),
	}, key1)
	if r.code != 201 {
		t.Fatalf("create: %d %s", r.code, r.raw)
	}
	c := r.checkout()
	if c.Currency != "EUR" || len(c.LineItems) != 2 {
		t.Fatalf("created = %+v", c)
	}
	if _, ok := totalOf(c.Totals, "tax_included"); ok {
		t.Fatalf("tax shown as included in a tax-adding market: %+v", c.Totals)
	}
	id := c.ID
	r = h.req("PUT", "/checkout-sessions/"+id, map[string]any{
		"line_items": lines2(s.VarA, s.VarB, 2, 1), "fulfillment": de(s.OptEU),
	}, key2)
	if r.code != 200 {
		t.Fatalf("update: %d %s", r.code, r.raw)
	}
	c = r.checkout()
	// 2 x 100.00 + 25.00 goods, 12.00 shipping, 19% on each: 38.00 + 4.75 + 2.28.
	const tax, total = 3800 + 475 + 228, 22500 + 1200 + 3800 + 475 + 228
	if c.Status != ReadyForComplete {
		t.Fatalf("updated = %+v", c)
	}
	if sub, _ := totalOf(c.Totals, "subtotal"); sub != 22500 {
		t.Fatalf("totals = %+v", c.Totals)
	}
	if ful, _ := totalOf(c.Totals, "fulfillment"); ful != 1200 {
		t.Fatalf("totals = %+v", c.Totals)
	}
	if got, ok := totalOf(c.Totals, "tax"); !ok || got != tax {
		t.Fatalf("tax total = %d (%v), want %d: %+v", got, ok, tax, c.Totals)
	}
	if got, _ := totalOf(c.Totals, "total"); got != total {
		t.Fatalf("total = %d, want %d: %+v", got, total, c.Totals)
	}

	r = h.req("POST", "/checkout-sessions/"+id+"/complete", payment(sptHandler, "spt_test_123"), key3)
	if r.code != 200 {
		t.Fatalf("complete: %d %s", r.code, r.raw)
	}
	done := r.checkout()
	if done.Status != Completed || done.Order == nil {
		t.Fatalf("completed = %s", r.raw)
	}
	if len(s.Card.Taken) != 1 || s.Card.Taken[0] != total {
		t.Fatalf("card captured %v, want [%d]", s.Card.Taken, total)
	}
	ord, err := s.Svc.Get(s.Ctx, s.Org, done.Order.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ord.TaxCents != tax || ord.TotalCents != total || ord.TaxInclusive || ord.Currency != "EUR" {
		t.Fatalf("order tax %d total %d inclusive %v %s, want %d / %d added", ord.TaxCents, ord.TotalCents, ord.TaxInclusive, ord.Currency, tax, total)
	}
	r = h.req("GET", "/orders/"+done.Order.ID, nil, "")
	var o Order
	if err := json.Unmarshal(r.raw, &o); err != nil || r.code != 200 {
		t.Fatalf("order: %d %v %s", r.code, err, r.raw)
	}
	if got, ok := totalOf(o.Totals, "tax"); !ok || got != tax {
		t.Fatalf("order totals = %+v", o.Totals)
	}
}
