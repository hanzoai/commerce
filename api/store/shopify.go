// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"zap-proto.io/zip"

	checkoutApi "hanzo.ai/commerce/api/checkout"
	hostedcheckout "hanzo.ai/commerce/checkout"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/middleware/iammiddleware"
	"hanzo.ai/commerce/models/cart"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/types/client"
	"hanzo.ai/commerce/source/hub"
	"hanzo.ai/commerce/source/shopify"
	"hanzo.ai/commerce/util/json/http"
)

// ShopifyCarts makes the carts that Shopify's checkout takes, replaceable by
// the host.
var ShopifyCarts = shopify.NewDriver(nil)

func init() { checkoutApi.HandOff = shopifyCheckout }

// soldOnShopify reports whether org's shoppers pay on Shopify. When that cannot
// be read the answer is yes: no payment is taken on a guess.
func soldOnShopify(ctx context.Context, org *organization.Organization) bool {
	sellers, err := hub.ShopifySellers(ctx, org.Name)
	return err != nil || len(sellers) > 0
}

type handOffRequest struct {
	CartID     string `json:"cartId"`
	SourceID   string `json:"sourceId,omitempty"`
	CouponCode string `json:"couponCode,omitempty"`
	Customer   struct {
		Email string `json:"email"`
	} `json:"customer"`
}

// shopifyCheckout answers POST /checkout/sessions for a store that sells on
// Shopify: the caller's own cart becomes a Shopify cart and the answer is that
// cart's checkout address. Shopify sets every price, the tax, the shipping and
// takes the payment; commerce sends variant ids and quantities.
//
// The session id is the cart id. The storefront keeps it while the buyer is
// away and reads GET /store/orders/<cart id>: 202 until Shopify reports the
// order paid, then the order.
func shopifyCheckout(c *zip.Ctx) (bool, error) {
	org, ok := middleware.GetOrganizationOK(c)
	if !ok || org == nil {
		return false, nil
	}
	ctx := c.Context()
	sellers, err := hub.ShopifySellers(ctx, org.Name)
	if err != nil {
		return true, http.Fail(c, 503, "Checkout is not available", err)
	}
	if len(sellers) == 0 {
		return ownCheckout(c, org)
	}
	setCartNoStoreHeaders(c)
	var req handOffRequest
	if err := decodeOptionalJSON(c.Body(), &req); err != nil {
		return true, http.Fail(c, 400, "Failed to decode request body", err)
	}
	if req.SourceID != "" {
		sellers = slices.DeleteFunc(sellers, func(s *hub.StoreSource) bool { return s.SourceId != req.SourceID })
	}
	if len(sellers) != 1 {
		return true, http.Fail(c, 409, "Name the Shopify store (sourceId)", errors.New("not exactly one Shopify store"))
	}
	src := sellers[0]
	if src.Status != hub.StatusActive {
		return true, http.Fail(c, 503, "Checkout is not available", errors.New("the Shopify store is not connected"))
	}

	car, db, owned := findOwnedCart(c, org, strings.TrimSpace(req.CartID))
	if !owned {
		return true, http.Fail(c, 404, "Cart not found", nil)
	}
	if car.Status == cart.Ordered {
		return true, alreadyOrdered(c, db, car)
	}
	in, variants, lerr := shopifyLines(db, src.SourceId, car)
	if lerr != nil {
		return true, http.Fail(c, 409, lerr.Error(), lerr)
	}

	in.CartID = car.Id()
	in.Email = car.Email
	if in.Email == "" {
		in.Email = strings.TrimSpace(req.Customer.Email)
	}
	if claims := iammiddleware.Shopper(c); in.Email == "" && requestShopper(c) != "" {
		in.Email = claims.Email
	}
	in.Country = car.ShippingAddress.Country
	if in.Country == "" {
		in.Country = hostedcheckout.RequestCountry(c)
	}
	in.DiscountCodes = car.CouponCodes
	if code := strings.TrimSpace(req.CouponCode); code != "" {
		in.DiscountCodes = append(slices.Clone(in.DiscountCodes), code)
	}
	in.BuyerIP = client.New(c).Ip

	url, err := ShopifyCarts.CreateCart(ctx, src, in)
	var line *shopify.LineError
	switch {
	case errors.As(err, &line) && line.Line < len(car.Items):
		named := lineRefused(car, line.Line, line.Reason)
		return true, http.Fail(c, 409, named.Error(), named)
	case err != nil:
		log.Warn("shopify checkout for cart %s: %v", car.Id(), err, ctx)
		return true, http.Fail(c, 502, "Shopify did not take the cart", errors.New("shopify checkout failed"))
	}
	// Kept before the address is given out: a payment must find its cart.
	if err := hub.SaveHandoff(db, src.SourceId, car.Id(), requestShopper(c), variants); err != nil {
		return true, http.Fail(c, 500, "Failed to start checkout", err)
	}
	return true, http.Render(c, 200, map[string]any{"checkoutUrl": url, "sessionId": car.Id()})
}

// ownCheckout answers a storefront cart of a store that takes payment itself: a
// session with no hosted address, so the storefront shows its own checkout. A
// request that names no cart is the merchant's own session and is left to it.
func ownCheckout(c *zip.Ctx, org *organization.Organization) (bool, error) {
	var req handOffRequest
	if err := decodeOptionalJSON(c.Body(), &req); err != nil || strings.TrimSpace(req.CartID) == "" {
		return false, nil
	}
	setCartNoStoreHeaders(c)
	car, _, owned := findOwnedCart(c, org, strings.TrimSpace(req.CartID))
	if !owned {
		return true, http.Fail(c, 404, "Cart not found", nil)
	}
	return true, http.Render(c, 200, map[string]any{"sessionId": car.Id()})
}

func lineRefused(car *cart.Cart, i int, reason string) error {
	li := car.Items[i]
	name := li.ProductName
	if name == "" {
		name = li.DisplayName()
	} else if li.VariantName != "" && li.VariantName != name && li.VariantName != "Default Title" {
		name += ", " + li.VariantName
	}
	return fmt.Errorf("item %q (%s): %s", name, lineSource(li), reason)
}

// shopifyLines is the cart as Shopify's variant ids and quantities. A line with
// no Shopify variant refuses the whole cart.
func shopifyLines(db *datastore.Datastore, sourceID string, car *cart.Cart) (shopify.CartRequest, []string, error) {
	var in shopify.CartRequest
	if len(car.Items) == 0 {
		return in, nil, errors.New("the cart is empty")
	}
	variants := make([]string, 0, len(car.Items))
	for i, li := range car.Items {
		ext, ok := hub.VariantExternalID(db, sourceID, li.VariantId)
		if !ok {
			return in, nil, lineRefused(car, i, "is not a Shopify variant")
		}
		in.Lines = append(in.Lines, shopify.CartLine{VariantID: ext, Quantity: li.Quantity})
		variants = append(variants, ext)
	}
	return in, variants, nil
}

// recordedOrder is the order of that id another store took, or nil. Its id is
// the datastore's own, unlike a native checkout's.
func recordedOrder(db *datastore.Datastore, id string) *order.Order {
	o := order.New(db)
	if o.GetById(id) != nil {
		return nil
	}
	if _, external := orderMeta(o)["external_id"]; !external {
		return nil
	}
	return o
}

// handedOffOrder is the order a cart handed to Shopify became, for the cart's
// owner or the shopper who started the checkout. pending means the cart went to
// Shopify and no paid order has come back.
func handedOffOrder(c *zip.Ctx, org *organization.Organization, db *datastore.Datastore, cartID string) (o *order.Order, pending bool) {
	car, _, found := findOrgCart(c.Context(), org, cartID)
	if !found {
		return nil, false
	}
	sellers, err := hub.ShopifySellers(c.Context(), org.Name)
	if err != nil {
		return nil, false
	}
	shopper := requestShopper(c)
	for _, src := range sellers {
		h, err := hub.GetHandoff(db, src.SourceId, cartID)
		if err != nil || h == nil || !(ownsCart(c, car) || (shopper != "" && h.Shopper == shopper)) {
			continue
		}
		if h.OrderId != "" {
			held := order.New(db)
			if held.GetById(h.OrderId) == nil && placed(held) {
				return held, false
			}
		}
		return nil, true
	}
	return nil, false
}
