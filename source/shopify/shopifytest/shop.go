// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

// Package shopifytest is a test double of one Shopify store: the Admin GraphQL,
// Storefront and token operations commerce calls, a checkout page whose pay
// button makes an order, and the signed webhooks a store sends. The Go tests
// use it in process; ./serve runs it on a loopback port for a local stack.
//
// It is not Shopify: it takes no money and verifies no token.
package shopifytest

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	"hanzo.ai/commerce/source/shopify"
)

// Data is the store's contents, as ./serve reads them from a file.
type Data struct {
	Shop     string `json:"shop"`
	Name     string `json:"name,omitempty"`
	Currency string `json:"currency"`
	// Scopes are what the Admin token was granted.
	Scopes      []string     `json:"scopes,omitempty"`
	Products    []Product    `json:"products"`
	Collections []Collection `json:"collections,omitempty"`
	Customers   []Customer   `json:"customers,omitempty"`
	// Token, when set, is the only Admin token the store accepts.
	Token string `json:"token,omitempty"`
	// PrimaryDomain is the shop's own domain; CheckoutHost, when set, is where
	// cartCreate sends the buyer instead of the address it was asked on.
	PrimaryDomain string     `json:"primaryDomain,omitempty"`
	CheckoutHost  string     `json:"checkoutHost,omitempty"`
	Discounts     []Discount `json:"discounts,omitempty"`
	// Locations are where stock is held; none means one, numbered 1.
	Locations []int `json:"locations,omitempty"`
}

// Discount is one code discount.
type Discount struct {
	ID         int     `json:"id"`
	Code       string  `json:"code"`
	Title      string  `json:"title,omitempty"`
	Percentage float64 `json:"percentage,omitempty"` // 0.2 is 20%
	Amount     string  `json:"amount,omitempty"`
	Limit      int     `json:"limit,omitempty"`
	Once       bool    `json:"once,omitempty"`
	Disabled   bool    `json:"disabled,omitempty"`
}

// Product is one product.
type Product struct {
	ID          int       `json:"id"`
	Title       string    `json:"title"`
	Handle      string    `json:"handle"`
	Status      string    `json:"status,omitempty"` // "" is active
	Description string    `json:"description,omitempty"`
	Images      []string  `json:"images,omitempty"`
	UpdatedAt   string    `json:"updatedAt,omitempty"`
	Variants    []Variant `json:"variants"`
	// Options are the names of the choices, in order; a variant holds its
	// values. None is Shopify's placeholder.
	Options []string `json:"options,omitempty"`
}

// option is one choice of a product with the values its variants take.
type option struct {
	Name   string
	Values []string
}

func (p Product) options() []option {
	if len(p.Options) == 0 {
		return []option{{"Title", []string{"Default Title"}}}
	}
	out := make([]option, len(p.Options))
	for i, name := range p.Options {
		out[i].Name = name
		for _, v := range p.Variants {
			if i < len(v.Values) && !slices.Contains(out[i].Values, v.Values[i]) {
				out[i].Values = append(out[i].Values, v.Values[i])
			}
		}
	}
	return out
}

// Variant is one sellable variant. Stock bounds what a cart can hold.
type Variant struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
	// Values are its choice of each of the product's options.
	Values          []string `json:"values,omitempty"`
	SKU             string   `json:"sku"`
	Price           string   `json:"price"`
	Stock           int      `json:"stock"`
	InventoryItemID int      `json:"inventoryItemId,omitempty"`
	// Levels is the stock by location; none means all of Stock at the first.
	Levels map[int]int `json:"levels,omitempty"`
	// Untracked stock is not counted; Oversell sells past zero.
	Untracked bool `json:"untracked,omitempty"`
	Oversell  bool `json:"oversell,omitempty"`
	// Refused answers a cart that names it with a userError.
	Refused bool `json:"refused,omitempty"`
}

// Collection lists products by id.
type Collection struct {
	ID       int    `json:"id"`
	Title    string `json:"title"`
	Handle   string `json:"handle"`
	Products []int  `json:"products"`
}

// Customer is one customer of the store.
type Customer struct {
	ID        int    `json:"id"`
	Email     string `json:"email"`
	FirstName string `json:"firstName"`
	LastName  string `json:"lastName"`
	// Consent is what was last written to it.
	Consent string `json:"consent,omitempty"`
}

// Consent is what was written to the customer of id.
func (s *Shop) Consent(id int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.data.Customers {
		if c.ID == id {
			return c.Consent
		}
	}
	return ""
}

// Line is a variant and how many.
type Line struct {
	Variant  int
	Quantity int
}

// Cart is a cart the storefront created, with the request that made it.
type Cart struct {
	ID         string
	Lines      []Line
	Email      string
	Country    string
	Codes      []string
	Attributes map[string]string
	Raw        string // the CartInput as received
	BuyerIP    string
	Token      string // any access token sent with it
}

// Shop is the store. Secret signs its webhooks; Webhook is where they go.
type Shop struct {
	Secret  string
	Webhook string
	// Return is the storefront address shown after paying; "{cart}" becomes
	// commerce's cart id, which is the checkout session's id.
	Return string
	// Send delivers a webhook; nil is http.DefaultClient.
	Send func(*http.Request) (*http.Response, error)

	mu     sync.Mutex
	data   Data
	log    []string
	carts  []Cart
	grants []string
	orders map[int]*Order
	seq    int

	// At is where this shop is under a stand-in serving several: "/<shop>".
	At string
	// ClientSecret is the app's, which signs session tokens; "" is Secret, the
	// one this shop signs webhooks with.
	ClientSecret string
	// ClientID and App are the app framed by the admin page: its id and its
	// address.
	ClientID, App string
	pixel         string // the installed web pixel's settings
	pixelID       string
	pixelRefuses  string // why webPixelDelete fails, when set
	lose          string // an operation done whose answer is lost
	thenDown      bool
	down          bool
	captured      []json.RawMessage
	// Exchanged is the access token a session token is exchanged for, when it
	// differs from the one a refresh gives.
	Exchanged string
	// OneUseRefresh refuses a refresh token already spent.
	OneUseRefresh bool
	spent         map[string]bool
	// OnGrant runs while a token is being granted, for what happens meanwhile.
	OnGrant func(grantType string)
	// Throttle answers that many Admin calls with THROTTLED first.
	Throttle int
	// Shipments and Refunds are what the store recorded.
	Shipments []Shipment
	Refunds   []Refund
	// BulkPolls is how often a bulk operation answers RUNNING before done.
	BulkPolls int
	bulks     map[string]*bulk
	hooks     map[string]string         // topic|uri
	keys      map[string]map[string]any // idempotency key -> answer
}

// New is a store holding data, signing with secret.
func New(data Data, secret string) *Shop {
	if data.Currency == "" {
		data.Currency = "EUR"
	}
	return &Shop{data: data, Secret: secret, orders: map[int]*Order{},
		bulks: map[string]*bulk{}, hooks: map[string]string{}, keys: map[string]map[string]any{}}
}

// Change changes the store's settings.
func (s *Shop) Change(f func(*Data)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(&s.data)
}

// Domain is the store's myshopify domain.
func (s *Shop) Domain() string { return s.data.Shop }

// Add puts a product on sale, replacing one of the same id.
func (s *Shop) Add(p Product) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Products {
		if s.data.Products[i].ID == p.ID {
			s.data.Products[i] = p
			return
		}
	}
	s.data.Products = append(s.data.Products, p)
}

// Variant changes a variant in place; false when the store has none of id.
func (s *Shop) Variant(id int, change func(*Variant)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v := s.variant(id); v != nil {
		change(v)
		return true
	}
	return false
}

// Collect adds a collection.
func (s *Shop) Collect(c Collection) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data.Collections = append(s.data.Collections, c)
}

func (s *Shop) variant(id int) *Variant {
	for i := range s.data.Products {
		for j := range s.data.Products[i].Variants {
			if s.data.Products[i].Variants[j].ID == id {
				return &s.data.Products[i].Variants[j]
			}
		}
	}
	return nil
}

// Log is every GraphQL document the store has received.
func (s *Shop) Log() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.log...)
}

// Count is how many of them contain text.
func (s *Shop) Count(text string) int {
	n := 0
	for _, q := range s.Log() {
		if strings.Contains(q, text) {
			n++
		}
	}
	return n
}

// Mutations are the writes to the merchant's data the store has received, by
// name. A cart, a subscription and a bulk read write none of it.
func (s *Shop) Mutations() []string {
	out := []string{}
	for _, q := range s.Log() {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(q), "mutation "); ok {
			name, _, _ := strings.Cut(rest, "(")
			switch name {
			case "cartCreate", "webhookSubscriptionCreate", "bulkOperationRunQuery":
			default:
				out = append(out, name)
			}
		}
	}
	return out
}

// Carts are the carts created so far.
func (s *Shop) Carts() []Cart {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Cart(nil), s.carts...)
}

// Grants are the grant types asked of the token endpoint.
func (s *Shop) Grants() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.grants...)
}

// ServeHTTP answers the store's addresses.
func (s *Shop) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/admin/oauth/access_token":
		s.token(w, r)
	case r.URL.Path == "/admin/api/"+shopify.APIVersion+"/graphql.json":
		s.admin(w, r)
	case r.URL.Path == "/api/"+shopify.APIVersion+"/graphql.json":
		s.storefront(w, r)
	case strings.HasPrefix(r.URL.Path, "/bulk/"):
		s.result(w, r)
	default:
		s.pages(w, r)
	}
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

type query struct {
	Query     string `json:"query"`
	Variables struct {
		ID    string          `json:"id"`
		Input json.RawMessage `json:"input"`
	} `json:"variables"`
	vars map[string]any
}

func readQuery(r *http.Request) query {
	var q query
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	_ = json.Unmarshal(raw, &q)
	var all struct {
		Variables map[string]any `json:"variables"`
	}
	_ = json.Unmarshal(raw, &all)
	q.vars = all.Variables
	return q
}

func (s *Shop) token(w http.ResponseWriter, r *http.Request) {
	var req struct {
		GrantType    string `json:"grant_type"`
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	s.mu.Lock()
	s.grants = append(s.grants, req.GrantType)
	during := s.OnGrant
	// A refresh token is good once when the shop rotates them.
	spent := s.OneUseRefresh && req.GrantType == "refresh_token" && s.spent[req.RefreshToken]
	if s.spent == nil {
		s.spent = map[string]bool{}
	}
	s.spent[req.RefreshToken] = true
	s.mu.Unlock()
	if spent {
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
		return
	}
	if during != nil {
		during(req.GrantType)
	}
	access := "shpat_double"
	if req.GrantType == "urn:ietf:params:oauth:grant-type:token-exchange" && s.Exchanged != "" {
		access = s.Exchanged
	}
	reply(w, map[string]any{"access_token": access, "refresh_token": "shprt_double", "expires_in": 3600})
}

func gid(kind string, id int) string { return "gid://shopify/" + kind + "/" + strconv.Itoa(id) }

func number(id string) int {
	n, _ := strconv.Atoi(id[strings.LastIndexByte(id, '/')+1:])
	return n
}

func nodes(v []any) map[string]any {
	return map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": v}
}

func productNode(p Product) map[string]any {
	options := []any{}
	for _, o := range p.options() {
		options = append(options, map[string]any{"name": o.Name, "values": o.Values})
	}
	media := []any{}
	for _, u := range p.Images {
		media = append(media, map[string]any{"preview": map[string]any{"image": map[string]any{"url": u}}})
	}
	variants := []any{}
	for _, v := range p.Variants {
		variants = append(variants, map[string]any{"id": gid("ProductVariant", v.ID), "title": v.Title, "sku": v.SKU,
			"price": v.Price, "selectedOptions": selected(p, v), "inventoryQuantity": v.Stock, "inventoryPolicy": strings.ToUpper(policy(v)), "inventoryItem": map[string]any{"tracked": !v.Untracked}})
	}
	return map[string]any{"id": gid("Product", p.ID), "title": p.Title, "handle": p.Handle,
		"descriptionHtml": p.Description, "status": strings.ToUpper(status(p)), "updatedAt": p.UpdatedAt,
		"media": map[string]any{"nodes": media}, "options": options, "variants": nodes(variants)}
}

func status(p Product) string {
	if p.Status == "" {
		return "active"
	}
	return p.Status
}

// storefront answers cartCreate as Shopify does: an unknown variant is a
// userError; a sold-out or short line is reduced, with a warning.
func (s *Shop) storefront(w http.ResponseWriter, r *http.Request) {
	q := readQuery(r)
	var in struct {
		Lines []struct {
			MerchandiseID string `json:"merchandiseId"`
			Quantity      int    `json:"quantity"`
		} `json:"lines"`
		Attributes    []struct{ Key, Value string } `json:"attributes"`
		BuyerIdentity map[string]string             `json:"buyerIdentity"`
		DiscountCodes []string                      `json:"discountCodes"`
	}
	_ = json.Unmarshal(q.Variables.Input, &in)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = append(s.log, q.Query)
	s.seq++
	cart := Cart{ID: "c" + strconv.Itoa(s.seq), Email: in.BuyerIdentity["email"], Country: in.BuyerIdentity["countryCode"],
		Codes: in.DiscountCodes, Attributes: map[string]string{}, Raw: string(q.Variables.Input),
		BuyerIP: r.Header.Get("Shopify-Storefront-Buyer-IP"), Token: r.Header.Get("X-Shopify-Access-Token") + r.Header.Get("Shopify-Storefront-Private-Token")}
	for _, a := range in.Attributes {
		cart.Attributes[a.Key] = a.Value
	}
	held, errs, warnings := []any{}, []any{}, []any{}
	for i, l := range in.Lines {
		v := s.variant(number(l.MerchandiseID))
		if v == nil || v.Refused {
			errs = append(errs, map[string]any{"field": []string{"input", "lines", strconv.Itoa(i), "merchandiseId"}, "message": "The merchandise does not exist."})
			continue
		}
		qty := min(l.Quantity, v.Stock)
		if qty < l.Quantity {
			warnings = append(warnings, map[string]any{"code": "MERCHANDISE_NOT_ENOUGH_STOCK", "message": "not enough stock"})
		}
		if qty > 0 {
			cart.Lines = append(cart.Lines, Line{Variant: v.ID, Quantity: qty})
			held = append(held, map[string]any{"quantity": qty, "merchandise": map[string]any{"id": l.MerchandiseID},
				"cost": map[string]any{"amountPerQuantity": map[string]any{"amount": v.Price, "currencyCode": s.data.Currency}}})
		}
	}
	s.carts = append(s.carts, cart)
	codes, total := s.discounted(cart)
	scheme, host, at := "http://", r.Host, s.At
	if r.TLS != nil || strings.HasSuffix(host, ".myshopify.com") {
		scheme = "https://"
	}
	if s.data.CheckoutHost != "" {
		scheme, host, at = "https://", s.data.CheckoutHost, ""
	}
	reply(w, map[string]any{"data": map[string]any{"cartCreate": map[string]any{
		"cart": map[string]any{"id": "gid://shopify/Cart/" + cart.ID, "checkoutUrl": scheme + host + at + "/cart/c/" + cart.ID,
			"lines": map[string]any{"nodes": held}, "discountCodes": codes,
			"cost": map[string]any{"totalAmount": map[string]any{"amount": money(total), "currencyCode": s.data.Currency}}},
		"userErrors": errs, "warnings": warnings,
	}}})
}

func selected(p Product, v Variant) []any {
	out := []any{}
	for i, o := range p.options() {
		value := o.Values
		if len(p.Options) > 0 && i < len(v.Values) {
			value = []string{v.Values[i]}
		}
		if len(value) > 0 {
			out = append(out, map[string]any{"name": o.Name, "value": value[0]})
		}
	}
	return out
}

// discounted answers each code of a cart with whether it applies, and what the
// cart costs with the first that does.
func (s *Shop) discounted(c Cart) ([]any, int) {
	total := 0
	for _, l := range c.Lines {
		if v := s.variant(l.Variant); v != nil {
			total += cents(v.Price) * l.Quantity
		}
	}
	codes, off := []any{}, 0
	for _, code := range c.Codes {
		i := slices.IndexFunc(s.data.Discounts, func(d Discount) bool { return !d.Disabled && strings.EqualFold(d.Code, code) })
		codes = append(codes, map[string]any{"code": code, "applicable": i >= 0})
		if i >= 0 && off == 0 {
			d := s.data.Discounts[i]
			off = min(total, cents(d.Amount)+int(float64(total)*d.Percentage+0.5))
		}
	}
	return codes, total - off
}

// RefusePixelRemoval makes webPixelDelete fail with why; "" lets it through.
func (s *Shop) RefusePixelRemoval(why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pixelRefuses = why
}

// LoseAnswer has the next Admin operation of that name take effect and its
// answer be lost; down leaves the shop unreachable afterwards. "" brings it
// back.
func (s *Shop) LoseAnswer(operation string, down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lose, s.thenDown, s.down = operation, down, false
}
