// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopifytest

import (
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hanzo.ai/commerce/source/shopify"
)

// The checkout page and the controls of a local stack:
//
//	GET  /cart/c/<id>                     checkout page
//	POST /cart/c/<id>   deliver=once|twice|late|reorder
//	POST /_double/sync                    send every product and collection
//	POST /_double/stock?variant=&stock=   set stock and say so
//	POST /_double/orders/<id>/refund?amount=
//	POST /_double/orders/<id>/fulfil?tracking=
//	POST /_double/orders/<id>/cancel

var page = template.Must(template.New("page").Parse(`<!doctype html><meta charset="utf-8">
<title>Shopify test double</title>
<h1>TEST DOUBLE: not a shop, no money moves</h1>
<p>{{.Shop}}</p>
{{if .Paid}}<p>Order {{.Paid}} recorded.</p>{{range .Sent}}<p>{{.}}</p>{{end}}
{{if .Return}}<p><a href="{{.Return}}">Back to the storefront</a></p>{{end}}
{{else}}<ul>{{range .Lines}}<li>{{.}}</li>{{end}}</ul>
<form method="post">
<p><label>Email <input name="email" type="email" required value="{{.Email}}"></label></p>
<p><label>First name <input name="first_name" required value="{{.To.FirstName}}"></label>
<label>Last name <input name="last_name" required value="{{.To.LastName}}"></label></p>
<p><label>Address <input name="address1" required value="{{.To.Address1}}"></label>
<label>City <input name="city" required value="{{.To.City}}"></label>
<label>Postcode <input name="zip" value="{{.To.Zip}}"></label>
<label>Country <input name="country" required value="{{.To.CountryCode}}"></label></p>
<label>Webhooks <select name="deliver"><option>once</option><option>twice</option><option>late</option><option>reorder</option></select></label>
<p><label><input name="test" type="checkbox" value="true"> Pay as a test order</label></p>
<button>pay</button></form>{{end}}`))

type view struct {
	Shop, Email, Return string
	Lines, Sent         []string
	Paid                int
	To                  Address
}

func (s *Shop) pages(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/admin/") {
		s.adminPages(w, r)
		return
	}
	if id, ok := strings.CutPrefix(r.URL.Path, "/cart/c/"); ok {
		s.checkout(w, r, id)
		return
	}
	if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/_double/") {
		s.control(w, r, strings.TrimPrefix(r.URL.Path, "/_double/"))
		return
	}
	http.NotFound(w, r)
}

func (s *Shop) checkout(w http.ResponseWriter, r *http.Request, id string) {
	s.mu.Lock()
	var cart *Cart
	for i := range s.carts {
		if s.carts[i].ID == id {
			cart = &s.carts[i]
		}
	}
	if cart == nil {
		s.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	v := view{Shop: s.data.Shop, Email: cart.Email, To: Address{}.orDefault()}
	for _, l := range cart.Lines {
		if x := s.variant(l.Variant); x != nil {
			v.Lines = append(v.Lines, fmt.Sprintf("%s %s x %d at %s %s", x.SKU, x.Title, l.Quantity, x.Price, s.data.Currency))
		}
	}
	held := *cart
	s.mu.Unlock()

	if r.Method == http.MethodPost {
		// What is typed here is what the order says, not what the cart guessed.
		if email := strings.TrimSpace(r.FormValue("email")); email != "" {
			held.Email = email
		}
		o := s.Pay(held, Address{r.FormValue("first_name"), r.FormValue("last_name"), r.FormValue("address1"),
			r.FormValue("city"), r.FormValue("zip"), r.FormValue("country")})
		if r.FormValue("test") == "true" {
			o = s.markTest(o.ID)
		}
		v.Paid = o.ID
		v.Sent = s.announce(o, r.FormValue("deliver"))
		if s.Return != "" {
			v.Return = strings.ReplaceAll(s.Return, "{cart}", held.Attributes[shopify.CartAttribute])
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = page.Execute(w, v)
}

// markTest marks a paid order as made with a test gateway: Shopify's "test".
func (s *Shop) markTest(id int) Order {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.orders[id].Test = true
	return *s.orders[id]
}

// Pay makes the order of a cart and takes its stock. It sends nothing.
func (s *Shop) Pay(cart Cart, to Address) Order {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	o := Order{Number: firstNumber + len(s.orders), To: to, ID: int(time.Now().Unix())%1000000*100 + s.seq%100, Cart: cart.Attributes[shopify.CartAttribute],
		Email: cart.Email, Lines: cart.Lines, Updated: time.Now().UTC()}
	for _, l := range cart.Lines {
		if v := s.variant(l.Variant); v != nil {
			v.Stock = max(v.Stock-l.Quantity, 0)
		}
	}
	s.orders[o.ID] = &o
	return o
}

// announce sends what Shopify sends after a payment, in the order asked for.
func (s *Shop) announce(o Order, how string) []string {
	paid := Delivery{Topic: "orders/paid", Payload: s.Payload(o)}
	stock := []Delivery{}
	s.mu.Lock()
	for _, l := range o.Lines {
		if v := s.variant(l.Variant); v != nil && v.InventoryItemID != 0 {
			stock = append(stock, Delivery{Topic: "inventory_levels/update", Payload: map[string]any{"inventory_item_id": v.InventoryItemID, "location_id": 1, "available": v.Stock}})
		}
	}
	s.mu.Unlock()
	switch how {
	case "twice":
		paid.ID = "paid-" + strconv.Itoa(o.ID)
		return s.send(append([]Delivery{paid, paid}, stock...)...)
	case "late":
		go func() {
			time.Sleep(5 * time.Second)
			s.send(append([]Delivery{paid}, stock...)...)
		}()
		return []string{"orders/paid in 5 seconds"}
	case "reorder":
		old := o
		old.Financial, old.Updated = "pending", o.Updated.Add(-time.Minute)
		return s.send(append(stock, paid, Delivery{Topic: "orders/updated", Payload: s.Payload(old)})...)
	}
	return s.send(append([]Delivery{paid}, stock...)...)
}

func (s *Shop) send(ds ...Delivery) []string {
	out := []string{}
	for _, d := range ds {
		code, answer, err := s.Deliver(d)
		if err != nil {
			answer = err.Error()
		}
		out = append(out, fmt.Sprintf("%s -> %d %s", d.Topic, code, strings.TrimSpace(answer)))
	}
	return out
}

func (s *Shop) control(w http.ResponseWriter, r *http.Request, what string) {
	switch parts := strings.Split(what, "/"); {
	case what == "sync":
		s.mu.Lock()
		data := s.data
		s.mu.Unlock()
		ds := []Delivery{}
		for _, p := range data.Products {
			ds = append(ds, Delivery{Topic: "products/create", Payload: s.ProductPayload(p.ID)})
		}
		for _, c := range data.Collections {
			ds = append(ds, Delivery{Topic: "collections/create", Payload: map[string]any{"id": c.ID}})
		}
		reply(w, s.send(ds...))
	case what == "stock":
		id, _ := strconv.Atoi(r.FormValue("variant"))
		n, _ := strconv.Atoi(r.FormValue("stock"))
		var item int
		if !s.Variant(id, func(v *Variant) { v.Stock, item = n, v.InventoryItemID }) {
			http.NotFound(w, r)
			return
		}
		reply(w, s.send(Delivery{Topic: "inventory_levels/update", Payload: map[string]any{"inventory_item_id": item, "location_id": 1, "available": n}}))
	case len(parts) == 3 && parts[0] == "orders":
		id, _ := strconv.Atoi(parts[1])
		s.mu.Lock()
		o := s.orders[id]
		s.seq++
		n := s.seq
		s.mu.Unlock()
		if o == nil {
			http.NotFound(w, r)
			return
		}
		switch parts[2] {
		case "refund":
			reply(w, s.send(Delivery{Topic: "refunds/create", Payload: map[string]any{"id": n, "order_id": id,
				"transactions": []any{map[string]any{"amount": r.FormValue("amount"), "kind": "refund", "status": "success"}}}}))
		case "fulfil":
			reply(w, s.send(Delivery{Topic: "fulfillments/create", Payload: map[string]any{"id": n, "order_id": id,
				"status": "success", "tracking_company": "Test Post", "tracking_number": r.FormValue("tracking")}}))
		case "cancel":
			s.mu.Lock()
			o.Cancelled, o.Updated = time.Now().UTC(), time.Now().UTC()
			copied := *o
			s.mu.Unlock()
			reply(w, s.send(Delivery{Topic: "orders/cancelled", Payload: s.Payload(copied)}))
		default:
			http.NotFound(w, r)
		}
	default:
		http.NotFound(w, r)
	}
}
