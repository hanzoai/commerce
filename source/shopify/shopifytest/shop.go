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
	"strconv"
	"strings"
	"sync"

	"hanzo.ai/commerce/source/shopify"
)

// Data is the store's contents, as ./serve reads them from a file.
type Data struct {
	Shop     string `json:"shop"`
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
	PrimaryDomain string `json:"primaryDomain,omitempty"`
	CheckoutHost  string `json:"checkoutHost,omitempty"`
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
}

// Variant is one sellable variant. Stock bounds what a cart can hold.
type Variant struct {
	ID              int    `json:"id"`
	Title           string `json:"title"`
	SKU             string `json:"sku"`
	Price           string `json:"price"`
	Stock           int    `json:"stock"`
	InventoryItemID int    `json:"inventoryItemId,omitempty"`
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
}

// New is a store holding data, signing with secret.
func New(data Data, secret string) *Shop {
	if data.Currency == "" {
		data.Currency = "EUR"
	}
	return &Shop{data: data, Secret: secret, orders: map[int]*Order{}}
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

// Mutations are the Admin writes the store has received, by name.
func (s *Shop) Mutations() []string {
	out := []string{}
	for _, q := range s.Log() {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(q), "mutation "); ok {
			name, _, _ := strings.Cut(rest, "(")
			if name != "cartCreate" { // the Storefront's, which writes nothing of the merchant's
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
}

func readQuery(r *http.Request) query {
	var q query
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	_ = json.Unmarshal(raw, &q)
	return q
}

func (s *Shop) token(w http.ResponseWriter, r *http.Request) {
	var req struct {
		GrantType string `json:"grant_type"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	s.mu.Lock()
	s.grants = append(s.grants, req.GrantType)
	s.mu.Unlock()
	reply(w, map[string]any{"access_token": "shpat_double", "refresh_token": "shprt_double", "expires_in": 3600})
}

func gid(kind string, id int) string { return "gid://shopify/" + kind + "/" + strconv.Itoa(id) }

func number(id string) int {
	n, _ := strconv.Atoi(id[strings.LastIndexByte(id, '/')+1:])
	return n
}

func nodes(v []any) map[string]any {
	return map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": v}
}

// admin answers the Admin GraphQL operations commerce sends.
func (s *Shop) admin(w http.ResponseWriter, r *http.Request) {
	q := readQuery(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data.Token != "" && r.Header.Get("X-Shopify-Access-Token") != s.data.Token {
		http.Error(w, "[API] Invalid API key or access token", http.StatusUnauthorized)
		return
	}
	s.log = append(s.log, q.Query)
	s.seq++
	data := map[string]any{}
	has := func(text string) bool { return strings.Contains(q.Query, text) }
	done := func(field, object string, id string) {
		data[field] = map[string]any{object: map[string]any{"id": id}, "userErrors": []any{}}
	}
	switch {
	case has("query shopIdentity"):
		data["shop"] = map[string]any{"myshopifyDomain": s.data.Shop}
	case has("query shopDomain"):
		data["shop"] = map[string]any{"primaryDomain": map[string]any{"host": s.data.PrimaryDomain}}
	case has("accessScopes"):
		scopes := []any{}
		for _, sc := range s.data.Scopes {
			scopes = append(scopes, map[string]any{"handle": sc})
		}
		data["currentAppInstallation"] = map[string]any{"accessScopes": scopes}
	case has("query products"):
		data["shop"] = map[string]any{"currencyCode": s.data.Currency}
		out := []any{}
		for _, p := range s.data.Products {
			out = append(out, productNode(p))
		}
		data["products"] = nodes(out)
	case has("query collections"):
		out := []any{}
		for _, c := range s.data.Collections {
			out = append(out, map[string]any{"id": gid("Collection", c.ID)})
		}
		data["collections"] = nodes(out)
	case has("query collection("):
		for _, c := range s.data.Collections {
			if c.ID == number(q.Variables.ID) {
				members := []any{}
				for _, id := range c.Products {
					members = append(members, map[string]any{"id": gid("Product", id)})
				}
				data["collection"] = map[string]any{"title": c.Title, "handle": c.Handle, "products": nodes(members)}
			}
		}
	case has("inventoryItem(id:"):
		for _, p := range s.data.Products {
			for _, v := range p.Variants {
				if v.InventoryItemID == number(q.Variables.ID) {
					data["inventoryItem"] = map[string]any{"variant": map[string]any{"id": gid("ProductVariant", v.ID), "inventoryQuantity": v.Stock}}
				}
			}
		}
	case has("query getCustomer"):
		for _, c := range s.data.Customers {
			if c.ID == number(q.Variables.ID) {
				data["customer"] = map[string]any{"id": gid("Customer", c.ID), "firstName": c.FirstName, "lastName": c.LastName,
					"defaultEmailAddress": map[string]any{"emailAddress": c.Email, "marketingState": "SUBSCRIBED"}}
			}
		}
	case has("webPixelCreate"), has("webPixelUpdate"):
		done("webPixelCreate", "webPixel", gid("WebPixel", s.seq))
	case has("productSet"):
		done("productSet", "product", gid("Product", 9000+s.seq))
	case has("inventorySetQuantities"):
		done("inventorySetQuantities", "inventoryAdjustmentGroup", gid("InventoryAdjustmentGroup", s.seq))
	case has("discountCodeBasicCreate"):
		done("discountCodeBasicCreate", "codeDiscountNode", gid("DiscountCodeNode", s.seq))
	case has("fulfillmentCreateV2"):
		done("fulfillmentCreateV2", "fulfillment", gid("Fulfillment", s.seq))
	case has("refundCreate"):
		done("refundCreate", "refund", gid("Refund", s.seq))
	case has("customerEmailMarketingConsentUpdate"):
		done("customerEmailMarketingConsentUpdate", "customer", gid("Customer", s.seq))
	}
	reply(w, map[string]any{"data": data})
}

func productNode(p Product) map[string]any {
	media := []any{}
	for _, u := range p.Images {
		media = append(media, map[string]any{"preview": map[string]any{"image": map[string]any{"url": u}}})
	}
	variants := []any{}
	for _, v := range p.Variants {
		variants = append(variants, map[string]any{"id": gid("ProductVariant", v.ID), "title": v.Title, "sku": v.SKU,
			"price": v.Price, "inventoryQuantity": v.Stock, "inventoryItem": map[string]any{"tracked": true}})
	}
	return map[string]any{"id": gid("Product", p.ID), "title": p.Title, "handle": p.Handle,
		"descriptionHtml": p.Description, "status": strings.ToUpper(status(p)), "updatedAt": p.UpdatedAt,
		"media": map[string]any{"nodes": media}, "variants": nodes(variants)}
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
			held = append(held, map[string]any{"quantity": qty, "merchandise": map[string]any{"id": l.MerchandiseID}})
		}
	}
	s.carts = append(s.carts, cart)
	scheme, host := "http://", r.Host
	if r.TLS != nil || strings.HasSuffix(host, ".myshopify.com") {
		scheme = "https://"
	}
	if s.data.CheckoutHost != "" {
		scheme, host = "https://", s.data.CheckoutHost
	}
	reply(w, map[string]any{"data": map[string]any{"cartCreate": map[string]any{
		"cart": map[string]any{"id": "gid://shopify/Cart/" + cart.ID, "checkoutUrl": scheme + host + "/cart/c/" + cart.ID,
			"lines": map[string]any{"nodes": held}},
		"userErrors": errs, "warnings": warnings,
	}}})
}
