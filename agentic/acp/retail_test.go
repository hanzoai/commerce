// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// retailRig is a Service over the retail backend and two seeded sellers. The bearer
// "agent_key" is the guest client buyer_1, "other_key" buyer_2, "customer_key" an authenticated
// customer. The seller is the store at rr.host (A by default).
type retailRig struct {
	*rig
	a, b *shoptest.Shop
	host string // the host the gateway says the request addressed
}

func newRetailRig(t *testing.T, mut ...func(*Config)) *retailRig {
	t.Helper()
	ctx := shoptest.Context(t)
	a, b := shoptest.Seed(t, ctx, t.Name()+"-a"), shoptest.Seed(t, ctx, t.Name()+"-b")
	rr := &retailRig{a: a, b: b, host: a.Host}
	a.Card.SetGrant(liveGrant(), nil)
	b.Card.SetGrant(liveGrant(), nil)
	desk := &basket.Desk{Retail: func(_ context.Context, o *organization.Organization) (*retail.Service, error) {
		for _, s := range []*shoptest.Shop{a, b} {
			if s.Org.Name == o.Name {
				return s.Svc, nil
			}
		}
		return nil, errors.New("no such seller")
	}}
	be, err := NewRetail(Retail{
		Desk: desk, Markets: []string{"eur", "gbp"},
		Sellers: shoptest.Sellers(a, b),
	})
	if err != nil {
		t.Fatal(err)
	}
	all := append([]func(*Config){func(c *Config) {
		c.Backend = be
		c.Host = func(*http.Request) string { return rr.host }
		c.Identify = func(req *http.Request) (Caller, error) {
			switch strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ") {
			case "agent_key":
				return Caller{Subject: "buyer_1"}, nil
			case "other_key":
				return Caller{Subject: "buyer_2"}, nil
			case "customer_key":
				return Caller{Subject: "agent", Customer: "customer_9"}, nil
			}
			return Caller{}, errors.New("unknown token")
		}
	}}, mut...)
	rr.rig = newRig(t, all...)
	return rr
}

func (r *retailRig) createBody(items string, address string) string {
	return fmt.Sprintf(`{"currency":"eur","line_items":%s,"capabilities":{},"buyer":{"email":"jane@example.com","first_name":"Jane","last_name":"Doe"},%s}`, items, address)
}

const frAddress = `"fulfillment_details":{"name":"Jane Doe","email":"jane@example.com","address":{"name":"Jane Doe","line_one":"1 Rue de Rivoli","city":"Paris","state":"IDF","country":"FR","postal_code":"75001"}}`

func (r *retailRig) items(a, b string, qa, qb int) string {
	return fmt.Sprintf(`[{"id":%q,"quantity":%d},{"id":%q,"quantity":%d}]`, a, qa, b, qb)
}

func amount(t *testing.T, m map[string]any, typ string) (int64, bool) {
	t.Helper()
	ts, _ := m["totals"].([]any)
	for _, x := range ts {
		e := x.(map[string]any)
		if e["type"] == typ {
			return int64(e["amount"].(float64)), true
		}
	}
	return 0, false
}

// A multi-item euro checkout end to end over the handler: two lines and a
// quantity, shipping options priced and chosen, a shared payment token paid
// once, the order shipped and part-refunded by the seller and announced.
func TestRetailMultiItemEURCheckoutToOrder(t *testing.T) {
	r := newRetailRig(t)
	s := r.a

	w := r.post("/checkout_sessions", r.createBody(r.items(s.VarA, s.VarB, 2, 1), frAddress), map[string]string{"Idempotency-Key": "c1"})
	if w.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", w.Code, w.Body)
	}
	validSession(t, w, "CheckoutSession")
	if w.get("status") != "not_ready_for_payment" || w.get("currency") != "eur" || len(w.get("line_items").([]any)) != 2 {
		t.Fatalf("created = %s", w.Body)
	}
	li := w.get("line_items").([]any)[0].(map[string]any)
	if li["quantity"].(float64) != 2 || li["unit_amount"].(float64) != 10000 || li["name"] != "Splitter" {
		t.Fatalf("line = %+v", li)
	}
	// The French market includes its tax: the goods are the total, shipping not yet chosen.
	m := w.json()
	if base, _ := amount(t, m, "items_base_amount"); base != 22500 {
		t.Fatalf("totals = %s", w.Body)
	}
	if _, ok := amount(t, m, "fulfillment"); ok {
		t.Fatalf("shipping before a choice: %s", w.Body)
	}
	if _, ok := amount(t, m, "tax"); ok {
		t.Fatalf("tax added in a tax-inclusive market: %s", w.Body)
	}
	opts := m["fulfillment_options"].([]any)
	if len(opts) != 1 || opts[0].(map[string]any)["id"] != s.OptEU {
		t.Fatalf("options = %+v", opts)
	}
	msgs := m["messages"].([]any)
	if len(msgs) != 1 || msgs[0].(map[string]any)["param"] != "$.selected_fulfillment_options" {
		t.Fatalf("messages = %+v", msgs)
	}
	id := w.get("id").(string)

	// A quantity of 3 and the option chosen.
	upd := fmt.Sprintf(`{"line_items":%s,"selected_fulfillment_options":[{"type":"shipping","option_id":%q,"item_ids":["l1","l2"]}]}`, r.items(s.VarA, s.VarB, 3, 1), s.OptEU)
	w = r.post("/checkout_sessions/"+id, upd, map[string]string{"Idempotency-Key": "u1"})
	if w.Code != 200 {
		t.Fatalf("update = %d %s", w.Code, w.Body)
	}
	validSession(t, w, "CheckoutSession")
	m = w.json()
	if w.get("status") != "ready_for_payment" || len(m["messages"].([]any)) != 0 {
		t.Fatalf("updated = %s", w.Body)
	}
	if ful, _ := amount(t, m, "fulfillment"); ful != 1200 {
		t.Fatalf("totals = %s", w.Body)
	}
	if tot, _ := amount(t, m, "total"); tot != 33700 {
		t.Fatalf("totals = %s", w.Body)
	}

	w = r.post("/checkout_sessions/"+id+"/complete", completeBody, map[string]string{"Idempotency-Key": "p1"})
	if w.Code != 200 || w.get("status") != "completed" {
		t.Fatalf("complete = %d %s", w.Code, w.Body)
	}
	validSession(t, w, "CheckoutSessionWithOrder")
	orderID := w.get("order", "id").(string)
	if w.get("order", "permalink_url") != "https://www.testshop.com/orders/"+orderID || w.get("order", "status") != "confirmed" {
		t.Fatalf("order = %s", w.Body)
	}
	if s.Card.Charges() != 1 || len(s.Card.Taken) != 1 || s.Card.Taken[0] != 33700 {
		t.Fatalf("card = %v %v", s.Card.Charges(), s.Card.Taken)
	}
	if len(r.ev.got) != 1 || r.ev.got[0].Type != EventOrderCreate || r.ev.got[0].Data.LineItems[0].Quantity.Ordered != 3 {
		t.Fatalf("events = %+v", r.ev.got)
	}

	// The same key again: the stored answer, no second charge.
	again := r.post("/checkout_sessions/"+id+"/complete", completeBody, map[string]string{"Idempotency-Key": "p1"})
	if again.Code != 200 || again.Body.String() != w.Body.String() || again.Header().Get("Idempotent-Replayed") != "true" || s.Card.Charges() != 1 {
		t.Fatalf("replay = %d, %d charges", again.Code, s.Card.Charges())
	}
	// Another key on the paid session is refused and charges nothing.
	other := r.post("/checkout_sessions/"+id+"/complete", completeBody, map[string]string{"Idempotency-Key": "p2"})
	if other.Code != http.StatusConflict || s.Card.Charges() != 1 {
		t.Fatalf("second key = %d %s", other.Code, other.Body)
	}

	// The seller ships two splitters and refunds EUR 10.00; the host announces it.
	ord, err := s.Svc.Get(s.Ctx, s.Org, orderID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Svc.Fulfil(s.Ctx, s.Org, retail.FulfilIn{OrderID: ord.ID, Key: "ship-1", Items: []retail.FulfilItem{{LineID: ord.Lines[0].LineID, Quantity: 2}}, TrackingNumber: "TRACK1", Carrier: "ups"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Svc.Refund(s.Ctx, s.Org, retail.RefundIn{OrderID: ord.ID, Key: "ref-1", AmountCents: 1000, Reason: "damaged"}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.OrderEvent(WithHost(s.Ctx, s.Host), Caller{Subject: "buyer_1"}, EventOrderUpdate, orderID); err != nil {
		t.Fatal(err)
	}
	ev := r.ev.got[len(r.ev.got)-1]
	if ev.Type != EventOrderUpdate || ev.Data.Type != "order" || ev.Data.Status != "processing" || ev.Data.PermalinkURL == "" {
		t.Fatalf("update event = %+v", ev)
	}
	if f := ev.Data.Fulfillments; len(f) != 1 || f[0].TrackingNumber != "TRACK1" || f[0].LineItems[0].Quantity != 2 {
		t.Fatalf("fulfillments = %+v", f)
	}
	if a := ev.Data.Adjustments; len(a) != 1 || a[0].Type != "refund" || a[0].Status != "completed" || *a[0].Amount != 1000 || a[0].Currency != "eur" {
		t.Fatalf("adjustments = %+v", a)
	}
	body, _ := json.Marshal(ev.Data)
	loadSchema(t).valid(t, "Order", body)
	if *ev.Data.LineItems[0].Quantity.Fulfilled != 2 || ev.Data.LineItems[0].Status != "partial" {
		t.Fatalf("lines = %+v", ev.Data.LineItems)
	}
}

// A checkout under seller A can be neither read, changed, completed nor canceled
// under seller B, nor by another buyer of A; nobody's card is charged.
func TestRetailSellerIsolation(t *testing.T) {
	r := newRetailRig(t)
	opt := fmt.Sprintf(`"selected_fulfillment_options":[{"type":"shipping","option_id":%q,"item_ids":["l1"]}]`, r.a.OptEU)
	w := r.post("/checkout_sessions", r.createBody(`[{"id":"`+r.a.VarB+`"}]`, frAddress), map[string]string{"Idempotency-Key": "c1"})
	id := w.get("id").(string)
	w = r.post("/checkout_sessions/"+id, fmt.Sprintf(`{%s}`, opt), map[string]string{"Idempotency-Key": "u1"})
	if w.get("status") != "ready_for_payment" {
		t.Fatalf("update = %d %s", w.Code, w.Body)
	}
	for _, tc := range []struct{ who, host string }{{"agent_key", r.b.Host}, {"other_key", r.a.Host}, {"customer_key", r.a.Host}} {
		who := tc.who
		r.host = tc.host
		hdr := func(k string) map[string]string {
			return map[string]string{"Authorization": "Bearer " + who, "Idempotency-Key": k}
		}
		wantErr(t, r.get("/checkout_sessions/"+id, hdr("")), 404, "invalid_request", "not_found", "")
		wantErr(t, r.post("/checkout_sessions/"+id, `{"buyer":{"email":"x@example.com"}}`, hdr("u-"+who)), 404, "invalid_request", "not_found", "")
		wantErr(t, r.post("/checkout_sessions/"+id+"/complete", completeBody, hdr("p-"+who)), 404, "invalid_request", "not_found", "")
		wantErr(t, r.post("/checkout_sessions/"+id+"/cancel", ``, hdr("x-"+who)), 404, "invalid_request", "not_found", "")
	}
	// A host no store is served at is a 404, not a default store.
	r.host = "nobody.example"
	wantErr(t, r.get("/checkout_sessions/"+id), 404, "invalid_request", "not_found", "")
	r.host = r.a.Host
	if r.a.Card.Charges() != 0 || r.b.Card.Charges() != 0 {
		t.Fatal("a card was charged")
	}
	if w := r.get("/checkout_sessions/" + id); w.Code != 200 || w.get("status") != "ready_for_payment" {
		t.Fatalf("the owner's session: %d %s", w.Code, w.Body)
	}
}

// The currency the agent states must be the market's; a destination is required;
// a country no region lists is refused; stock is the buyer's to change.
func TestRetailRefusals(t *testing.T) {
	r := newRetailRig(t)
	s := r.a
	body := func(cur, items, addr string) string {
		return fmt.Sprintf(`{"currency":%q,"line_items":%s,"capabilities":{},%s}`, cur, items, addr)
	}
	one := `[{"id":"` + s.VarB + `"}]`
	wantErr(t, r.post("/checkout_sessions", body("usd", one, frAddress), map[string]string{"Idempotency-Key": "k1"}), 400, "invalid_request", "unsupported", "$.currency")
	wantErr(t, r.post("/checkout_sessions", body("eur", one, `"buyer":{"email":"a@example.com"}`), map[string]string{"Idempotency-Key": "k2"}), 400, "invalid_request", "missing_required_field", "$.fulfillment_details.address")
	jp := strings.Replace(frAddress, `"FR"`, `"JP"`, 1)
	wantErr(t, r.post("/checkout_sessions", body("eur", one, jp), map[string]string{"Idempotency-Key": "k3"}), 400, "invalid_request", "unsupported", "$.fulfillment_details.address.country")
	wantErr(t, r.post("/checkout_sessions", body("eur", `[{"id":"`+s.VarB+`","quantity":9}]`, frAddress), map[string]string{"Idempotency-Key": "k4"}), 400, "invalid_request", "out_of_stock", "$.line_items")
	wantErr(t, r.post("/checkout_sessions", body("eur", `[{"id":"nope"}]`, frAddress), map[string]string{"Idempotency-Key": "k5"}), 400, "invalid_request", "invalid_item_id", "$.line_items")
	wantErr(t, r.post("/checkout_sessions", body("eur", `[{"id":"`+s.VarB+`","quantity":0}]`, frAddress), map[string]string{"Idempotency-Key": "k6"}), 400, "invalid_request", "invalid", "$.line_items[0].quantity")

	// The same item named twice is one line of both counts.
	w := r.post("/checkout_sessions", body("eur", `[{"id":"`+s.VarB+`"},{"id":"`+s.VarB+`","quantity":2}]`, frAddress), map[string]string{"Idempotency-Key": "k7"})
	if li := w.get("line_items").([]any); w.Code != 201 || len(li) != 1 || li[0].(map[string]any)["quantity"].(float64) != 3 {
		t.Fatalf("merged = %d %s", w.Code, w.Body)
	}
	// Discovery lists the markets.
	h, err := r.svc.Discover("https://shop.example/acp", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/.well-known/acp.json", nil))
	var d Discovery
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil || len(d.Capabilities.SupportedCurrencies) != 2 || d.Capabilities.SupportedCurrencies[0] != "eur" {
		t.Fatalf("discovery = %s (%v)", rec.Body, err)
	}
}

// A declined card ends the session failed, recoverably; another key pays.
func TestRetailDeclineIsRecoverable(t *testing.T) {
	r := newRetailRig(t)
	s := r.a
	opt := fmt.Sprintf(`{"selected_fulfillment_options":[{"type":"shipping","option_id":%q,"item_ids":["l1"]}]}`, s.OptEU)
	id := r.post("/checkout_sessions", r.createBody(`[{"id":"`+s.VarB+`","quantity":2}]`, frAddress), map[string]string{"Idempotency-Key": "c1"}).get("id").(string)
	r.post("/checkout_sessions/"+id, opt, map[string]string{"Idempotency-Key": "u1"})
	s.Card.SetMode("decline")
	w := r.post("/checkout_sessions/"+id+"/complete", completeBody, map[string]string{"Idempotency-Key": "p1"})
	msgs := w.get("messages").([]any)
	if w.Code != 200 || w.get("status") != "ready_for_payment" || len(msgs) != 1 || msgs[0].(map[string]any)["code"] != "payment_declined" {
		t.Fatalf("decline = %d %s", w.Code, w.Body)
	}
	validSession(t, w, "CheckoutSession")
	s.Card.SetMode("")
	w = r.post("/checkout_sessions/"+id+"/complete", completeBody, map[string]string{"Idempotency-Key": "p2"})
	if w.get("status") != "completed" || s.Card.Charges() != 2 {
		t.Fatalf("pay again = %d %s (%d charges)", w.Code, w.Body, s.Card.Charges())
	}
}

// Replay protection on the retail path, with the host's Verifier: a captured
// signed completion does not replay on another session, with a fresh timestamp or
// under another key, and the same signed request sent again charges once.
func TestRetailSignedRequestReplayIsRejected(t *testing.T) {
	hv := hmacVerifier{secret: []byte("agent-shared-secret")}
	r := newRetailRig(t, func(c *Config) { c.Verify = hv })
	s := r.a
	opt := fmt.Sprintf(`{"selected_fulfillment_options":[{"type":"shipping","option_id":%q,"item_ids":["l1"]}]}`, s.OptEU)
	mk := func(n int) string {
		key := fmt.Sprint("create-", n)
		body := r.createBody(`[{"id":"`+s.VarB+`"}]`, frAddress)
		w := r.post("/checkout_sessions", body, hv.headers("POST", "/checkout_sessions", key, []byte(body), r.now))
		if w.Code != 201 {
			t.Fatalf("create = %d %s", w.Code, w.Body)
		}
		id := w.get("id").(string)
		path := "/checkout_sessions/" + id
		if w := r.post(path, opt, hv.headers("POST", path, fmt.Sprint("upd-", n), []byte(opt), r.now)); w.Code != 200 {
			t.Fatalf("update = %d %s", w.Code, w.Body)
		}
		return id
	}
	a, b := mk(1), mk(2)
	pathA := "/checkout_sessions/" + a + "/complete"
	hdr := hv.headers("POST", pathA, "pay-1", []byte(completeBody), r.now)
	first := r.post(pathA, completeBody, hdr)
	if first.Code != 200 || first.get("status") != "completed" || s.Card.Charges() != 1 {
		t.Fatalf("complete = %d %s", first.Code, first.Body)
	}
	// Sent again, byte for byte: the stored answer, one charge.
	second := r.post(pathA, completeBody, hdr)
	if second.Code != 200 || second.Body.String() != first.Body.String() || s.Card.Charges() != 1 {
		t.Fatalf("replay = %d, %d charges", second.Code, s.Card.Charges())
	}
	// The captured signature on the other session, under another key, or stamped fresh.
	wantErr(t, r.post("/checkout_sessions/"+b+"/complete", completeBody, hdr), 401, "invalid_request", "invalid_signature", "")
	other := map[string]string{"Idempotency-Key": "pay-2", "Timestamp": hdr["Timestamp"], "Signature": hdr["Signature"]}
	wantErr(t, r.post(pathA, completeBody, other), 401, "invalid_request", "invalid_signature", "")
	r.now = r.now.Add(time.Minute)
	fresh := map[string]string{"Idempotency-Key": "pay-1", "Timestamp": r.now.Format(time.RFC3339), "Signature": hdr["Signature"]}
	wantErr(t, r.post(pathA, completeBody, fresh), 401, "invalid_request", "invalid_signature", "")
	if s.Card.Charges() != 1 {
		t.Fatalf("%d charges", s.Card.Charges())
	}
}

// The billing backend still sells one unit: a quantity is refused as it was, and the
// plan and credit backend is not a Cart.
func TestBillingStillRefusesQuantity(t *testing.T) {
	r := newRig(t, func(c *Config) { c.Backend = Commerce{} })
	if _, ok := Backend(Commerce{}).(Cart); ok {
		t.Fatal("the billing backend is a Cart")
	}
	wantErr(t, r.post("/checkout_sessions", `{"currency":"usd","line_items":[{"id":"credit-500","quantity":2}],"capabilities":{}}`,
		map[string]string{"Idempotency-Key": "k1"}), 400, "invalid_request", "invalid", "")
	wantErr(t, r.post("/checkout_sessions", `{"currency":"eur","line_items":[{"id":"credit-500"}],"capabilities":{}}`,
		map[string]string{"Idempotency-Key": "k2"}), 400, "invalid_request", "unsupported", "$.currency")
	wantErr(t, r.post("/checkout_sessions", `{"currency":"usd","line_items":[{"id":"credit-500"},{"id":"credit-1000"}],"capabilities":{}}`,
		map[string]string{"Idempotency-Key": "k3"}), 400, "invalid_request", "unsupported", "$.line_items")
}

// The multi-item euro checkout in a market that ADDS its tax (Germany, 19%): the tax is a
// total of its own, part of the sum, the card is charged the sum, and the order states it.
func TestRetailMultiItemEURTaxAddedCheckoutToOrder(t *testing.T) {
	r := newRetailRig(t)
	s := r.a
	deAddress := strings.Replace(frAddress, `"FR"`, `"DE"`, 1)

	w := r.post("/checkout_sessions", r.createBody(r.items(s.VarA, s.VarB, 2, 1), deAddress), map[string]string{"Idempotency-Key": "c1"})
	if w.Code != http.StatusCreated || w.get("currency") != "eur" || len(w.get("line_items").([]any)) != 2 {
		t.Fatalf("create = %d %s", w.Code, w.Body)
	}
	id := w.get("id").(string)

	opt := fmt.Sprintf(`{"selected_fulfillment_options":[{"type":"shipping","option_id":%q,"item_ids":["l1","l2"]}]}`, s.OptEU)
	w = r.post("/checkout_sessions/"+id, opt, map[string]string{"Idempotency-Key": "u1"})
	if w.Code != 200 || w.get("status") != "ready_for_payment" {
		t.Fatalf("update = %d %s", w.Code, w.Body)
	}
	validSession(t, w, "CheckoutSession")
	// 2 x 100.00 + 25.00 goods, 12.00 shipping, 19% on each: 38.00 + 4.75 + 2.28.
	const tax, total = 3800 + 475 + 228, 22500 + 1200 + 3800 + 475 + 228
	m := w.json()
	if base, _ := amount(t, m, "items_base_amount"); base != 22500 {
		t.Fatalf("totals = %s", w.Body)
	}
	if ful, _ := amount(t, m, "fulfillment"); ful != 1200 {
		t.Fatalf("totals = %s", w.Body)
	}
	if got, ok := amount(t, m, "tax"); !ok || got != tax {
		t.Fatalf("tax total = %d (%v), want %d: %s", got, ok, tax, w.Body)
	}
	if got, _ := amount(t, m, "total"); got != total {
		t.Fatalf("total = %d, want %d: %s", got, total, w.Body)
	}

	w = r.post("/checkout_sessions/"+id+"/complete", completeBody, map[string]string{"Idempotency-Key": "p1"})
	if w.Code != 200 || w.get("status") != "completed" {
		t.Fatalf("complete = %d %s", w.Code, w.Body)
	}
	validSession(t, w, "CheckoutSessionWithOrder")
	if len(s.Card.Taken) != 1 || s.Card.Taken[0] != total {
		t.Fatalf("card captured %v, want [%d]", s.Card.Taken, total)
	}
	ord, err := s.Svc.Get(s.Ctx, s.Org, w.get("order", "id").(string))
	if err != nil {
		t.Fatal(err)
	}
	if ord.TaxCents != tax || ord.TotalCents != total || ord.TaxInclusive {
		t.Fatalf("order tax %d total %d inclusive %v, want %d / %d added", ord.TaxCents, ord.TotalCents, ord.TaxInclusive, tax, total)
	}
}
