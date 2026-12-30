package store

import (
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/order"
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
		"id": o.Id(), "display_id": o.Number, "email": o.Email,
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
		"discount_total":     0,
		"gift_card_total":    0,
		"total":              major(o.Total),
		"shipping_address":   car.ShippingAddress,
		"shipping_methods":   []map[string]any{{"name": o.ShippingMethod, "total": major(o.Shipping)}},
	}
}

// getStoreOrder handles GET /store/orders/:orderid: an order, to whoever owns
// the cart it came from (its signed-in customer, or the holder of the guest
// cart's secret). Anyone else, and any order that is not there, gets 404.
func getStoreOrder(c *zip.Ctx) error {
	setCartNoStoreHeaders(c)
	org := middleware.GetOrganization(c)
	db := orgNamespacedDB(c)
	o, ok := loadOrder(db, c.Param("orderid"))
	if ok && o.CartId != "" {
		if car, _, owned := findOwnedCart(c, org, o.CartId); owned {
			return http.Render(c, 200, map[string]any{"order": orderView(o, projectStoreCart(c.Context(), org, db, car))})
		}
	}
	return http.Fail(c, 404, "Order not found", nil)
}
