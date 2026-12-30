package store

import (
	"sort"
	"strings"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/cart"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/util/json/http"
)

// orderView is the order as its buyer sees it (@hanzo/commerce-sdk StoreOrder).
// Amounts are in the currency's major unit, as the cart's are.
func orderView(o *order.Order, car StoreCartDTO) map[string]any {
	cur := string(o.Currency)
	major := func(c currency.Cents) float64 { return majorAmount(c, cur) }
	thumbs := map[string]string{}
	for _, it := range car.Items {
		thumbs[it.VariantID+"/"+it.ProductID] = it.Thumbnail
	}
	items := make([]map[string]any, 0, len(o.Items))
	for _, li := range o.Items {
		items = append(items, map[string]any{
			"id": lineSource(li), "title": li.DisplayName(), "product_title": li.ProductName,
			"quantity": li.Quantity, "unit_price": major(li.Price), "total": major(li.TotalPrice()),
			"variant": map[string]any{"title": li.VariantName}, "thumbnail": thumbs[li.VariantId+"/"+li.ProductId],
			"created_at": o.CreatedAt.UTC().Format(time.RFC3339),
		})
	}
	return map[string]any{
		"id": o.Id(), "display_id": o.Number, "email": o.Email, "test": o.Test,
		"status": string(o.Status), "payment_status": string(o.PaymentStatus),
		"fulfillment_status": string(o.Fulfillment.Status),
		"created_at":         o.CreatedAt.UTC().Format(time.RFC3339),
		"currency_code":      cur,
		"items":              items,
		"item_subtotal":      major(o.LineTotal),
		"subtotal":           major(o.Subtotal),
		"shipping_subtotal":  major(o.Shipping),
		"shipping_total":     major(o.Shipping),
		"tax_total":          major(o.Tax),
		"discount_total":     major(o.Discount),
		"gift_card_total":    0,
		"total":              major(o.Total),
		"shipping_address":   shippedTo(o, car),
		"shipping_methods":   []map[string]any{{"name": o.ShippingMethod, "total": major(o.Shipping)}},
	}
}

// shippedTo is the address the order goes to. An order paid in another store's
// checkout shows the one given there and never the basket's.
func shippedTo(o *order.Order, car StoreCartDTO) any {
	if _, external := orderMeta(o)["external_id"]; !external {
		return car.ShippingAddress
	}
	a := o.ShippingAddress
	if a.Line1 == "" {
		return nil
	}
	first, _ := orderMeta(o)["ship_first_name"].(string)
	last, _ := orderMeta(o)["ship_last_name"].(string)
	return map[string]any{
		"first_name": first, "last_name": last,
		"address_1": a.Line1, "address_2": a.Line2, "city": a.City, "province": a.State,
		"postal_code": a.PostalCode, "country_code": strings.ToLower(a.Country),
	}
}

// getStoreOrder handles GET /store/orders/:orderid: an order, to the shopper who
// paid for it while signed in, or to whoever owns the cart it came from (the
// holder of the guest cart's secret). Anyone else, and any order that is not there, gets 404.
func getStoreOrder(c *zip.Ctx) error {
	setCartNoStoreHeaders(c)
	org := middleware.GetOrganization(c)
	db := orgNamespacedDB(c)
	id := c.Param("orderid")
	o, ok := loadOrder(db, id)
	if !ok {
		var pending bool
		if o, pending = handedOffOrder(c, org, db, id); pending {
			return http.Render(c, 202, map[string]any{"order": nil, "status": "pending", "cart_id": id})
		}
		if o == nil {
			o = recordedOrder(db, id)
		}
		ok = o != nil
	}
	if !ok {
		return http.Fail(c, 404, "Order not found", nil)
	}
	// The shopper who paid owns the order wherever they are; a guest owns it by
	// the secret of the basket it came from.
	if shopper := requestShopper(c); shopper != "" && o.UserId == shopper {
		car, _, _ := findOrgCart(c.Context(), org, o.CartId)
		return renderOrder(c, org, db, o, car)
	}
	if car, _, owned := findOwnedCart(c, org, o.CartId); o.CartId != "" && owned {
		return renderOrder(c, org, db, o, car)
	}
	return http.Fail(c, 404, "Order not found", nil)
}

// renderOrder answers o; the basket, where there still is one, lends pictures.
func renderOrder(c *zip.Ctx, org *organization.Organization, db *datastore.Datastore, o *order.Order, car *cart.Cart) error {
	var view StoreCartDTO
	if car != nil {
		view = projectStoreCart(c.Context(), org, db, car)
	}
	return http.Render(c, 200, map[string]any{"order": orderView(o, view)})
}

// placed reports whether o is an order its buyer made: confirmed or refunded
// here, or paid in the store that took it.
func placed(o *order.Order) bool {
	if st := stateOf(o); st == stConfirmed || st == stRefunded {
		return true
	}
	_, external := orderMeta(o)["external_id"]
	return external && (o.PaymentStatus == payment.Paid || o.PaymentStatus == payment.Refunded)
}

// listStoreOrders handles GET /store/orders: the signed-in shopper's own placed
// orders, newest first. An order is theirs when they were signed in as they paid
// for it; a guest's order is reached by the cart's secret alone.
func listStoreOrders(c *zip.Ctx) error {
	setCartNoStoreHeaders(c)
	shopper := requestShopper(c)
	if shopper == "" {
		return http.Fail(c, 401, "Sign in to this store", nil)
	}
	org := middleware.GetOrganization(c)
	db := orgNamespacedDB(c)
	var all []*order.Order
	if _, err := order.Query(db).Filter("UserId=", shopper).GetAll(&all); err != nil {
		return http.Fail(c, 500, "Failed to list your orders", err)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].CreatedAt.After(all[j].CreatedAt) })
	limit, offset := parsePageParams(c)
	out := []map[string]any{}
	count := 0
	for _, o := range all {
		// A checkout not yet paid, or given up, is not an order the shopper placed.
		if o.UserId != shopper || !placed(o) {
			continue
		}
		if count++; count <= offset || len(out) >= limit {
			continue
		}
		var view StoreCartDTO
		if car, _, ok := findOrgCart(c.Context(), org, o.CartId); ok && o.CartId != "" {
			view = projectStoreCart(c.Context(), org, db, car)
		}
		out = append(out, orderView(o, view))
	}
	return http.Render(c, 200, map[string]any{"orders": out, "count": count, "limit": limit, "offset": offset})
}
