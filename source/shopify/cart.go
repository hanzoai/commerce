// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"hanzo.ai/commerce/source/hub"
)

// A headless storefront reaches Shopify's checkout with a Storefront API cart:
// cartCreate, then the buyer goes to the cart's checkoutUrl and pays there.
// No API completes a payment. Carts need no access token (tokenless access),
// so no storefront credential is minted or kept.

// CartAttribute carries commerce's cart id to the order, as a note attribute.
// The leading underscore keeps it off the buyer's checkout page.
const CartAttribute = "_hanzo_cart"

// MaxCartLines bounds one hand-off, within the tokenless query cost limit.
const MaxCartLines = 100

// CartLine is one variant and how many; prices are Shopify's alone.
type CartLine struct {
	VariantID string
	Quantity  int
}

// CartRequest is what commerce hands to Shopify's checkout.
type CartRequest struct {
	CartID        string
	Lines         []CartLine
	Email         string
	Country       string
	DiscountCodes []string
	// BuyerIP is the shopper's address, which Shopify asks of server calls.
	BuyerIP string
}

// LineError refuses a hand-off for one line, by its place in the request.
type LineError struct {
	Line   int
	Reason string
}

func (e *LineError) Error() string { return fmt.Sprintf("line %d: %s", e.Line+1, e.Reason) }

const cartCreate = `mutation cartCreate($input: CartInput!, $first: Int!) {
	cartCreate(input: $input) {
		cart {
			id
			checkoutUrl
			lines(first: $first) { nodes { quantity merchandise { ... on ProductVariant { id } } } }
		}
		userErrors { field message }
		warnings { code message }
	}
}`

func variantGID(id string) string {
	if strings.HasPrefix(id, "gid://") {
		return id
	}
	return "gid://shopify/ProductVariant/" + id
}

// ownCheckout reports whether a buyer may be sent to address: the shop's
// permanent domain or the domain Shopify reports as its own, over TLS; or the
// stand-in of this deployment.
func (d *Driver) ownCheckout(ctx context.Context, src *hub.StoreSource, address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.User != nil || u.Host == "" {
		return false
	}
	if d.Origin != "" && u.Scheme+"://"+u.Host == d.Origin && strings.HasPrefix(u.Path, "/"+src.Shop+"/") {
		return true
	}
	if u.Scheme != "https" {
		return false
	}
	if strings.EqualFold(u.Host, src.Shop) || (src.CheckoutDomain != "" && strings.EqualFold(u.Host, src.CheckoutDomain)) {
		return true
	}
	// A domain not seen yet: ask the shop for it, with its Admin token.
	creds, err := hub.OpenCredentials(ctx, src.OrgId, src.SourceId, src.SealedCredential)
	if err != nil {
		return false
	}
	if creds, err = d.fresh(ctx, src, creds); err != nil {
		return false
	}
	var res struct {
		Shop struct {
			Primary struct{ Host string } `json:"primaryDomain"`
		} `json:"shop"`
	}
	const q = `query shopDomain { shop { primaryDomain { host } } }`
	if d.GraphQL(ctx, src, creds.AccessToken, q, nil, &res) != nil || !strings.EqualFold(u.Host, res.Shop.Primary.Host) {
		return false
	}
	src.CheckoutDomain = res.Shop.Primary.Host
	_ = hub.Update(ctx, src.OrgId, src.SourceId, func(s *hub.StoreSource) { s.CheckoutDomain = src.CheckoutDomain })
	return true
}

// CreateCart makes a Shopify cart and returns its checkout address. Any line
// Shopify refuses or cannot fill in full fails the whole request, and no
// address is returned.
func (d *Driver) CreateCart(ctx context.Context, src *hub.StoreSource, in CartRequest) (string, error) {
	if len(in.Lines) == 0 || len(in.Lines) > MaxCartLines {
		return "", fmt.Errorf("shopify: a checkout takes 1 to %d lines", MaxCartLines)
	}
	lines := make([]map[string]any, len(in.Lines))
	for i, l := range in.Lines {
		lines[i] = map[string]any{"merchandiseId": variantGID(l.VariantID), "quantity": l.Quantity}
	}
	input := map[string]any{
		"lines":      lines,
		"attributes": []map[string]string{{"key": CartAttribute, "value": in.CartID}},
	}
	buyer := map[string]string{}
	if in.Email != "" {
		buyer["email"] = in.Email
	}
	if len(in.Country) == 2 {
		buyer["countryCode"] = strings.ToUpper(in.Country)
	}
	if len(buyer) > 0 {
		input["buyerIdentity"] = buyer
	}
	if len(in.DiscountCodes) > 0 {
		input["discountCodes"] = in.DiscountCodes
	}
	body, err := json.Marshal(map[string]any{"query": cartCreate, "variables": map[string]any{"input": input, "first": len(lines)}})
	if err != nil {
		return "", err
	}
	base := d.base(src.Shop)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/"+APIVersion+"/graphql.json", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if in.BuyerIP != "" {
		req.Header["Shopify-Storefront-Buyer-IP"] = []string{in.BuyerIP} // the name is case-sensitive
	}
	resp, err := d.client(req.URL.String()).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("shopify storefront status %d", resp.StatusCode)
	}
	var out struct {
		Data struct {
			CartCreate *struct {
				Cart *struct {
					CheckoutURL string `json:"checkoutUrl"`
					Lines       struct {
						Nodes []struct {
							Quantity    int `json:"quantity"`
							Merchandise struct {
								ID string `json:"id"`
							} `json:"merchandise"`
						} `json:"nodes"`
					} `json:"lines"`
				} `json:"cart"`
				UserErrors []struct {
					Field   []string `json:"field"`
					Message string   `json:"message"`
				} `json:"userErrors"`
			} `json:"cartCreate"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	if len(out.Errors) > 0 {
		return "", fmt.Errorf("shopify storefront: %s", out.Errors[0].Message)
	}
	cc := out.Data.CartCreate
	if cc == nil {
		return "", errors.New("shopify storefront: no cart in the answer")
	}
	for _, e := range cc.UserErrors {
		// field is ["input","lines","<n>",...] for an error of one line.
		if len(e.Field) > 2 && e.Field[1] == "lines" {
			if n, err := strconv.Atoi(e.Field[2]); err == nil && n >= 0 && n < len(in.Lines) {
				return "", &LineError{Line: n, Reason: e.Message}
			}
		}
		return "", fmt.Errorf("shopify storefront: %s", e.Message)
	}
	if cc.Cart == nil {
		return "", errors.New("shopify storefront: no cart in the answer")
	}
	// A sold-out or short line comes back as a warning with the line dropped or
	// reduced; what counts is what the cart holds.
	held := map[string]int{}
	for _, n := range cc.Cart.Lines.Nodes {
		held[n.Merchandise.ID] += n.Quantity
	}
	for i, l := range in.Lines {
		id := variantGID(l.VariantID)
		if held[id] < l.Quantity {
			return "", &LineError{Line: i, Reason: "Shopify cannot fill this line (sold out or not for sale)"}
		}
		held[id] -= l.Quantity
	}
	if !d.ownCheckout(ctx, src, cc.Cart.CheckoutURL) {
		return "", errors.New("shopify storefront: the checkout address is not this shop's")
	}
	return cc.Cart.CheckoutURL, nil
}
