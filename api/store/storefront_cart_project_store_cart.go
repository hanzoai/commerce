package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	stdjson "encoding/json"
	"fmt"
	"strings"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/cart"
	"hanzo.ai/commerce/models/lineitem"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/models/variant"
	ctypes "hanzo.ai/commerce/types"
	"hanzo.ai/commerce/util/json/http"
)

func projectStoreCart(ctx context.Context, org *organization.Organization, db *datastore.Datastore, car *cart.Cart) StoreCartDTO {
	regions, fallbackCur, _ := loadStoreRegionsForOrg(ctx, org)

	regionID := metaString(car.Metadata, cartMetaRegionID)
	var matchedRegion *StoreRegionDTO
	if regionID != "" {
		for i := range regions {
			if regions[i].ID == regionID {
				cp := regions[i]
				matchedRegion = &cp
				break
			}
		}
	}
	if matchedRegion == nil && len(regions) > 0 {
		cp := regions[0]
		matchedRegion = &cp
		if regionID == "" {
			regionID = cp.ID
		}
	}

	cur := strings.ToLower(strings.TrimSpace(string(car.Currency)))
	if cur == "" && matchedRegion != nil && matchedRegion.CurrencyCode != "" {
		cur = matchedRegion.CurrencyCode
	}
	if cur == "" {
		cur = fallbackCur
	}
	if cur == "" {
		cur = "usd"
	}

	// Project line items with product/variant enrichment from the org's own namespace.
	items := make([]StoreCartLineItemDTO, 0, len(car.Items))
	for _, li := range car.Items {
		lineID := li.Id()
		var prod *product.Product
		var vari *variant.Variant
		if li.VariantId != "" {
			v := variant.New(db)
			if err := v.GetById(li.VariantId); err == nil && v.Key().Kind() == v.Kind() && !v.Deleted {
				vari = v
			}
		}
		prodID := li.ProductId
		if prodID == "" && vari != nil {
			prodID = vari.ProductId
		}
		if prodID != "" {
			p := product.New(db)
			if err := p.GetById(prodID); err == nil && p.Key().Kind() == p.Kind() && !p.Deleted && !p.Hidden {
				prod = p
			}
		}

		var prodDTO *StoreProductDTO
		var varDTO *StoreCartLineVariantDTO
		thumbnail := ""
		prodTitle := li.ProductName
		prodHandle := li.ProductSlug
		prodDesc := ""
		prodSub := ""
		varTitle := li.VariantName
		varSKU := li.VariantSKU

		if prod != nil {
			var vs []*variant.Variant
			if vari != nil {
				vs = []*variant.Variant{vari}
			}
			projected := projectProduct(prod, vs, "", cur)
			prodDTO = &projected
			thumbnail = projected.Thumbnail
			if prodTitle == "" {
				prodTitle = projected.Title
			}
			if prodHandle == "" {
				prodHandle = projected.Handle
			}
			prodDesc = projected.Description
			prodSub = projected.Subtitle
			if len(projected.Variants) > 0 {
				v0 := projected.Variants[0]
				if varTitle == "" {
					varTitle = v0.Title
				}
				if varSKU == "" {
					varSKU = v0.SKU
				}
				varDTO = &StoreCartLineVariantDTO{
					StoreVariantDTO: v0,
					Product:         prodDTO,
				}
			}
		} else if vari != nil {
			vTitle := strings.TrimSpace(vari.Name)
			if vTitle == "" {
				vTitle = "Default"
			}
			if varTitle == "" {
				varTitle = vTitle
			}
			if varSKU == "" {
				varSKU = vari.SKU
			}
			if u := strings.TrimSpace(vari.Image.Url); u != "" {
				thumbnail = u
			}
			_, tracked := stockOf(&lineitem.LineItem{Variant: vari})
			varDTO = &StoreCartLineVariantDTO{
				StoreVariantDTO: StoreVariantDTO{
					ID:                vari.Id(),
					Title:             vTitle,
					SKU:               vari.SKU,
					InventoryQuantity: vari.Inventory,
					ManageInventory:   tracked,
					Options:           []StoreOptionValueDTO{},
					CalculatedPrice: &StoreCalculatedPrice{
						CalculatedAmount: majorAmount(li.Price, cur),
						OriginalAmount:   majorAmount(li.Price, cur),
						CurrencyCode:     cur,
						CalculatedPrice:  StoreCalculatedPriceDetail{PriceListType: "default"},
					},
				},
			}
		}

		title := prodTitle
		if title == "" {
			title = li.DisplayName()
		}
		variantID := li.VariantId
		if variantID == "" {
			variantID = lineID
		}
		if varTitle == "" {
			varTitle = "Default"
		}
		unitPrice := majorAmount(li.Price, cur)
		lineTotal := majorAmount(li.TotalPrice(), cur)

		items = append(items, StoreCartLineItemDTO{
			ID:                 lineID,
			CartID:             car.Id(),
			Title:              title,
			Subtitle:           varTitle,
			Thumbnail:          thumbnail,
			Quantity:           li.Quantity,
			ProductID:          prodID,
			ProductTitle:       title,
			ProductDescription: prodDesc,
			ProductSubtitle:    prodSub,
			ProductHandle:      prodHandle,
			Product:            prodDTO,
			VariantID:          variantID,
			VariantTitle:       varTitle,
			VariantSKU:         varSKU,
			Variant:            varDTO,
			RequiresShipping:   true,
			IsDiscountable:     true,
			IsTaxInclusive:     false,
			UnitPrice:          unitPrice,
			OriginalTotal:      lineTotal,
			OriginalSubtotal:   lineTotal,
			OriginalTaxTotal:   0,
			ItemTotal:          lineTotal,
			ItemSubtotal:       lineTotal,
			ItemTaxTotal:       0,
			Total:              lineTotal,
			Subtotal:           lineTotal,
			TaxTotal:           0,
			DiscountTotal:      0,
			DiscountTaxTotal:   0,
			Metadata:           getLineItemMetadata(car, lineID),
		})
	}

	storedMethods := readStoredShippingMethods(car)
	shippingMethods := make([]StoreCartShippingMethodDTO, 0, len(storedMethods))
	for _, sm := range storedMethods {
		amt := majorAmount(sm.AmountCents, cur)
		shippingMethods = append(shippingMethods, StoreCartShippingMethodDTO{
			ID:               sm.ID,
			CartID:           car.Id(),
			Name:             sm.Name,
			Amount:           amt,
			IsTaxInclusive:   false,
			ShippingOptionID: sm.ShippingOptionID,
			Data:             sm.Data,
			OriginalTotal:    amt,
			OriginalSubtotal: amt,
			OriginalTaxTotal: 0,
			Total:            amt,
			Subtotal:         amt,
			TaxTotal:         0,
			DiscountTotal:    0,
			DiscountTaxTotal: 0,
			CreatedAt:        sm.CreatedAt,
			UpdatedAt:        sm.UpdatedAt,
		})
	}

	promotions := make([]StoreCartPromotionDTO, 0, len(car.CouponCodes))
	for i, code := range car.CouponCodes {
		code = strings.TrimSpace(code)
		if code == "" {
			continue
		}
		promotions = append(promotions, StoreCartPromotionDTO{
			ID:   fmt.Sprintf("promo_%d_%s", i, code),
			Code: code,
		})
	}

	estimate := shopifyEstimate(ctx, org, db, car, promotions)

	var publicMeta map[string]any
	for k, v := range car.Metadata {
		if strings.HasPrefix(k, "_") {
			continue
		}
		if publicMeta == nil {
			publicMeta = map[string]any{}
		}
		publicMeta[k] = v
	}

	lineSub := majorAmount(car.LineTotal, cur)
	discount := majorAmount(car.Discount, cur)
	itemTotal := majorAmount(car.LineTotal-car.Discount, cur)
	shipping := majorAmount(car.Shipping, cur)
	tax := majorAmount(car.Tax, cur)
	subtotal := majorAmount(car.Subtotal, cur)
	total := majorAmount(car.Total, cur)
	origSubtotal := majorAmount(car.LineTotal+car.Shipping, cur)
	origTotal := majorAmount(car.LineTotal+car.Shipping+car.Tax, cur)

	dto := StoreCartDTO{
		ID:                       car.Id(),
		RegionID:                 regionID,
		Region:                   matchedRegion,
		CustomerID:               car.UserId,
		SalesChannelID:           metaString(car.Metadata, cartMetaSalesChannelID),
		Email:                    car.Email,
		Locale:                   metaString(car.Metadata, cartMetaLocale),
		CurrencyCode:             cur,
		ShippingAddress:          projectCartAddress(car, car.ShippingAddress, cartMetaShippingAddress, "ship"),
		BillingAddress:           projectCartAddress(car, car.BillingAddress, cartMetaBillingAddress, "bill"),
		Items:                    items,
		ShippingMethods:          shippingMethods,
		Promotions:               promotions,
		ShopifyEstimate:          estimate,
		PaymentCollection:        projectPaymentCollection(ctx, org, car, readStoredPaymentCollection(car)),
		Metadata:                 publicMeta,
		OriginalItemTotal:        lineSub,
		OriginalItemSubtotal:     lineSub,
		OriginalItemTaxTotal:     0,
		ItemTotal:                itemTotal,
		ItemSubtotal:             lineSub,
		ItemTaxTotal:             0,
		OriginalTotal:            origTotal,
		OriginalSubtotal:         origSubtotal,
		OriginalTaxTotal:         tax,
		Total:                    total,
		Subtotal:                 subtotal,
		TaxTotal:                 tax,
		DiscountTotal:            discount,
		DiscountSubtotal:         discount,
		DiscountTaxTotal:         0,
		GiftCardTotal:            0,
		GiftCardTaxTotal:         0,
		ShippingTotal:            shipping,
		ShippingSubtotal:         shipping,
		ShippingTaxTotal:         0,
		OriginalShippingTotal:    shipping,
		OriginalShippingSubtotal: shipping,
		OriginalShippingTaxTotal: 0,
	}
	if !car.CreatedAt.IsZero() {
		dto.CreatedAt = car.CreatedAt.UTC().Format(time.RFC3339)
	}
	if !car.UpdatedAt.IsZero() {
		dto.UpdatedAt = car.UpdatedAt.UTC().Format(time.RFC3339)
	}
	if car.Status == cart.Ordered && !car.UpdatedAt.IsZero() {
		dto.CompletedAt = car.UpdatedAt.UTC().Format(time.RFC3339)
	}
	return dto
}

func newCartSecret() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "cart_" + hex.EncodeToString(b), nil
}

// createStoreCart handles POST /store/carts.
//
// Create a storefront cart bound to the caller in the org's own namespace.
// Generates an unguessable 128-bit cart id and binds ownership to the signed-in
// customer or, for a guest, issues a 256-bit secret once in the X-Cart-Token
// response header and an HttpOnly cart_token cookie (storing only its SHA-256).
// Accepts an optional region, currency, email, addresses, promo codes, metadata,
// and initial line items (enforcing catalog stock limits), answering 400 on
// invalid fields or 401 when no org is in context.
func createStoreCart(c *zip.Ctx) error {
	setCartNoStoreHeaders(c)
	org := middleware.GetOrganization(c)
	if org == nil {
		return http.Fail(c, 401, "No organization in context", nil)
	}

	var req storeCreateCartReq
	if err := decodeOptionalJSON(c.Body(), &req); err != nil {
		return http.Fail(c, 400, "Failed to decode request body", err)
	}

	ctx := c.Context()
	reg, cur, err := resolveRegionForCart(ctx, org, req.RegionID)
	if err != nil {
		return http.Fail(c, 400, err.Error(), err)
	}
	if req.RegionID == "" && strings.TrimSpace(req.CurrencyCode) != "" {
		cur = strings.ToLower(strings.TrimSpace(req.CurrencyCode))
	}
	if cur == "" {
		cur = "usd"
	}

	db := datastore.NewNamespaced(org.Namespaced(ctx))
	car := cart.New(db)
	// The cart id is the shopper's only credential (anonymous carts hold an
	// email and addresses). Use 128 random bits, never the allocator's
	// time-derived integer id, which a neighbour could enumerate.
	secret, err := newCartSecret()
	if err != nil {
		return http.Fail(c, 500, "Failed to create cart", err)
	}
	if err := car.SetKey(db.NewKey(car.Kind(), secret, 0, nil)); err != nil {
		return http.Fail(c, 500, "Failed to create cart", err)
	}
	car.Status = cart.Active
	car.StoreId = org.DefaultStore
	car.Currency = currency.Type(cur)
	car.Email = strings.TrimSpace(req.Email)
	car.Items = make([]lineitem.LineItem, 0)
	car.Metadata = make(ctypes.Map)
	guestToken, err := bindCartOwner(c, car)
	if err != nil {
		return http.Fail(c, 500, "Failed to create cart", err)
	}

	if reg != nil {
		car.Metadata[cartMetaRegionID] = reg.ID
	}
	if loc := strings.TrimSpace(req.Locale); loc != "" {
		car.Metadata[cartMetaLocale] = loc
	}
	if sc := strings.TrimSpace(req.SalesChannelID); sc != "" {
		car.Metadata[cartMetaSalesChannelID] = sc
	}
	if len(req.PromoCodes) > 0 {
		car.CouponCodes = req.PromoCodes
	}
	applyUserCartMetadata(car, req.Metadata)

	if shipAddr, ok, err := parseAddressRaw(req.ShippingAddress); err != nil {
		return http.Fail(c, 400, "Invalid shipping_address", err)
	} else if ok {
		applyAddressToCart(car, &car.ShippingAddress, shipAddr, cartMetaShippingAddress)
	}
	if billAddr, ok, err := parseAddressRaw(req.BillingAddress); err != nil {
		return http.Fail(c, 400, "Invalid billing_address", err)
	} else if ok {
		applyAddressToCart(car, &car.BillingAddress, billAddr, cartMetaBillingAddress)
	}

	for _, itemReq := range req.Items {
		if status, err := addOrIncrementCartLine(db, car, itemReq); err != nil {
			return http.Fail(c, status, err.Error(), err)
		}
	}

	recalculateCartTotals(car)
	if err := car.Create(); err != nil {
		return http.Fail(c, 500, "Failed to create cart", err)
	}

	issueCartToken(c, guestToken)
	dto := projectStoreCart(ctx, org, db, car)
	return http.Render(c, 200, map[string]any{"cart": dto})
}

// getStoreCart handles GET /store/carts/:cartid.
//
// Fetch the caller's storefront cart with its line items, shipping, payment
// collection, and totals. Scoped to the caller org's namespaced datastore and
// owner-checked against the signed-in customer or X-Cart-Token / cart_token
// guest secret; unowned, foreign, or missing carts all answer 404.
func getStoreCart(c *zip.Ctx) error {
	setCartNoStoreHeaders(c)
	org := middleware.GetOrganization(c)
	if org == nil {
		return http.Fail(c, 401, "No organization in context", nil)
	}

	cartID := strings.TrimSpace(c.Param("cartid"))
	car, db, ok := findOwnedCart(c, org, cartID)
	if !ok {
		return http.Fail(c, 404, fmt.Sprintf("Cart %q not found", cartID), nil)
	}

	dto := projectStoreCart(c.Context(), org, db, car)
	return http.Render(c, 200, map[string]any{"cart": dto})
}

// updateStoreCart handles POST /store/carts/:cartid.
//
// Update a storefront cart's region, email, addresses, promo codes, locale, sales
// channel, or metadata. Only fields present in the body are changed (sending an
// empty promo_codes array clears applied codes), totals are recalculated, and
// the updated cart is returned. Owner-checked in the org's namespace (404
// otherwise) and refuses completed carts with 409.
func updateStoreCart(c *zip.Ctx) error {
	setCartNoStoreHeaders(c)
	org := middleware.GetOrganization(c)
	if org == nil {
		return http.Fail(c, 401, "No organization in context", nil)
	}

	cartID := strings.TrimSpace(c.Param("cartid"))
	car, db, ok := findOwnedCart(c, org, cartID)
	if !ok {
		return http.Fail(c, 404, fmt.Sprintf("Cart %q not found", cartID), nil)
	}
	if car.Status == cart.Ordered {
		return alreadyOrdered(c, db, car)
	}

	var req storeUpdateCartReq
	if err := decodeOptionalJSON(c.Body(), &req); err != nil {
		return http.Fail(c, 400, "Failed to decode request body", err)
	}
	// Detect explicit promo_codes key so callers can clear promo codes with [].
	var rawKeys map[string]stdjson.RawMessage
	if len(bytes.TrimSpace(c.Body())) > 0 {
		if err := stdjson.Unmarshal(c.Body(), &rawKeys); err == nil {
			_, req.HasPromoCodes = rawKeys["promo_codes"]
		}
	}

	ctx := c.Context()
	if req.RegionID != nil {
		regID := strings.TrimSpace(*req.RegionID)
		if regID != "" {
			reg, cur, err := resolveRegionForCart(ctx, org, regID)
			if err != nil {
				return http.Fail(c, 400, err.Error(), err)
			}
			car.Metadata[cartMetaRegionID] = reg.ID
			if cur != "" {
				car.Currency = currency.Type(cur)
			}
		}
	}
	if req.Email != nil {
		car.Email = strings.TrimSpace(*req.Email)
	}
	if req.Locale != nil {
		car.Metadata[cartMetaLocale] = strings.TrimSpace(*req.Locale)
	}
	if req.SalesChannelID != nil {
		car.Metadata[cartMetaSalesChannelID] = strings.TrimSpace(*req.SalesChannelID)
	}
	if req.HasPromoCodes {
		car.CouponCodes = req.PromoCodes
	}
	applyUserCartMetadata(car, req.Metadata)

	if shipAddr, ok, err := parseAddressRaw(req.ShippingAddress); err != nil {
		return http.Fail(c, 400, "Invalid shipping_address", err)
	} else if ok {
		applyAddressToCart(car, &car.ShippingAddress, shipAddr, cartMetaShippingAddress)
	}
	if billAddr, ok, err := parseAddressRaw(req.BillingAddress); err != nil {
		return http.Fail(c, 400, "Invalid billing_address", err)
	} else if ok {
		applyAddressToCart(car, &car.BillingAddress, billAddr, cartMetaBillingAddress)
	}

	recalculateCartTotals(car)
	if err := car.Update(); err != nil {
		return http.Fail(c, 500, "Failed to update cart", err)
	}

	dto := projectStoreCart(ctx, org, db, car)
	return http.Render(c, 200, map[string]any{"cart": dto})
}

// addStoreCartLineItem handles POST /store/carts/:cartid/line-items.
//
// Add a catalog variant or product to a storefront cart, or increment its
// existing line quantity. Resolves the item against the org's published catalog,
// enforces stock availability and per-line quantity limits, recalculates totals,
// and returns the updated cart. Owner-checked in the org's namespace (404
// otherwise) and refuses completed carts with 409.
func addStoreCartLineItem(c *zip.Ctx) error {
	setCartNoStoreHeaders(c)
	org := middleware.GetOrganization(c)
	if org == nil {
		return http.Fail(c, 401, "No organization in context", nil)
	}

	cartID := strings.TrimSpace(c.Param("cartid"))
	car, db, ok := findOwnedCart(c, org, cartID)
	if !ok {
		return http.Fail(c, 404, fmt.Sprintf("Cart %q not found", cartID), nil)
	}
	if car.Status == cart.Ordered {
		return alreadyOrdered(c, db, car)
	}

	var req storeAddLineItemReq
	if err := stdjson.Unmarshal(c.Body(), &req); err != nil {
		return http.Fail(c, 400, "Failed to decode request body", err)
	}

	if status, err := addOrIncrementCartLine(db, car, req); err != nil {
		return http.Fail(c, status, err.Error(), err)
	}

	recalculateCartTotals(car)
	if err := car.Update(); err != nil {
		return http.Fail(c, 500, "Failed to update cart", err)
	}

	dto := projectStoreCart(c.Context(), org, db, car)
	return http.Render(c, 200, map[string]any{"cart": dto})
}

// updateStoreCartLineItem handles POST /store/carts/:cartid/line-items/:lineid.
//
// Set the quantity or metadata of one line item in a storefront cart. Quantity
// is absolute rather than a delta: zero removes the line item and its metadata,
// while positive quantities are validated against live catalog stock (409 if
// insufficient) and the per-line cap (400 if out of range). Owner-checked in
// the org's namespace (404 if the cart or line is absent) and refuses completed
// carts with 409.
func updateStoreCartLineItem(c *zip.Ctx) error {
	setCartNoStoreHeaders(c)
	org := middleware.GetOrganization(c)
	if org == nil {
		return http.Fail(c, 401, "No organization in context", nil)
	}

	cartID := strings.TrimSpace(c.Param("cartid"))
	lineID := strings.TrimSpace(c.Param("lineid"))
	car, db, ok := findOwnedCart(c, org, cartID)
	if !ok {
		return http.Fail(c, 404, fmt.Sprintf("Cart %q not found", cartID), nil)
	}
	if car.Status == cart.Ordered {
		return alreadyOrdered(c, db, car)
	}

	var req storeUpdateLineItemReq
	if err := stdjson.Unmarshal(c.Body(), &req); err != nil {
		return http.Fail(c, 400, "Failed to decode request body", err)
	}
	if req.Quantity < 0 || req.Quantity > maxCartLineQuantity {
		return http.Fail(c, 400, fmt.Sprintf("quantity must be between 0 and %d", maxCartLineQuantity), nil)
	}

	idx := -1
	for i := range car.Items {
		if car.Items[i].Id() == lineID || car.Items[i].HasId(lineID) {
			idx = i
			break
		}
	}
	if idx < 0 {
		return http.Fail(c, 404, fmt.Sprintf("Line item %q not found", lineID), nil)
	}

	matchedID := car.Items[idx].Id()
	if req.Quantity > 0 {
		src := car.Items[idx].VariantId
		if src == "" {
			src = car.Items[idx].ProductId
		}
		if fresh, found := resolvePublicCartLineItem(db, src); found {
			if err := checkStock(fresh, req.Quantity); err != nil {
				return http.Fail(c, 409, err.Error(), err)
			}
		}
	}
	if req.Quantity == 0 {
		car.Items = append(car.Items[:idx], car.Items[idx+1:]...)
		deleteLineItemMetadata(car, matchedID)
	} else {
		car.Items[idx].Quantity = req.Quantity
		if req.Metadata != nil {
			setLineItemMetadata(car, matchedID, req.Metadata)
		}
	}

	recalculateCartTotals(car)
	if err := car.Update(); err != nil {
		return http.Fail(c, 500, "Failed to update cart", err)
	}

	dto := projectStoreCart(c.Context(), org, db, car)
	return http.Render(c, 200, map[string]any{"cart": dto})
}

// deleteStoreCartLineItem handles DELETE /store/carts/:cartid/line-items/:lineid.
//
// Remove a line item and its metadata from a storefront cart. Recalculates cart
// totals and returns the deletion confirmation alongside the updated cart.
// Owner-checked in the org's namespace (404 if the cart or line item is absent)
// and refuses completed carts with 409.
func deleteStoreCartLineItem(c *zip.Ctx) error {
	setCartNoStoreHeaders(c)
	org := middleware.GetOrganization(c)
	if org == nil {
		return http.Fail(c, 401, "No organization in context", nil)
	}

	cartID := strings.TrimSpace(c.Param("cartid"))
	lineID := strings.TrimSpace(c.Param("lineid"))
	car, db, ok := findOwnedCart(c, org, cartID)
	if !ok {
		return http.Fail(c, 404, fmt.Sprintf("Cart %q not found", cartID), nil)
	}
	if car.Status == cart.Ordered {
		return alreadyOrdered(c, db, car)
	}

	idx := -1
	for i := range car.Items {
		if car.Items[i].Id() == lineID || car.Items[i].HasId(lineID) {
			idx = i
			break
		}
	}
	if idx < 0 {
		return http.Fail(c, 404, fmt.Sprintf("Line item %q not found", lineID), nil)
	}

	matchedID := car.Items[idx].Id()
	car.Items = append(car.Items[:idx], car.Items[idx+1:]...)
	deleteLineItemMetadata(car, matchedID)

	recalculateCartTotals(car)
	if err := car.Update(); err != nil {
		return http.Fail(c, 500, "Failed to update cart", err)
	}

	dto := projectStoreCart(c.Context(), org, db, car)
	return http.Render(c, 200, map[string]any{
		"id":      lineID,
		"object":  "line-item",
		"deleted": true,
		"parent":  dto,
		"cart":    dto,
	})
}

// addStoreCartShippingMethod handles POST /store/carts/:cartid/shipping-methods.
//
// Attach a shipping option to a storefront cart and recalculate totals. Requires
// option_id in the body, validates the non-deleted shipping option inside the
// caller org's namespace (404 if missing), stores the selected method on the
// cart, and returns the updated cart. Owner-checked (404 otherwise) and refuses
// completed carts with 409.
func addStoreCartShippingMethod(c *zip.Ctx) error {
	setCartNoStoreHeaders(c)
	org := middleware.GetOrganization(c)
	if org == nil {
		return http.Fail(c, 401, "No organization in context", nil)
	}

	cartID := strings.TrimSpace(c.Param("cartid"))
	car, db, ok := findOwnedCart(c, org, cartID)
	if !ok {
		return http.Fail(c, 404, fmt.Sprintf("Cart %q not found", cartID), nil)
	}
	if car.Status == cart.Ordered {
		return alreadyOrdered(c, db, car)
	}

	var req storeAddShippingMethodReq
	if err := stdjson.Unmarshal(c.Body(), &req); err != nil {
		return http.Fail(c, 400, "Failed to decode request body", err)
	}
	optionID := strings.TrimSpace(req.OptionID)
	if optionID == "" {
		optionID = strings.TrimSpace(req.ShippingOptionID)
	}
	if optionID == "" {
		return http.Fail(c, 400, "option_id is required", nil)
	}

	so, ok := resolveOrgShippingOption(db, optionID)
	if !ok {
		return http.Fail(c, 404, fmt.Sprintf("Shipping option %q not found", optionID), nil)
	}

	now := time.Now().UTC().Format(time.RFC3339)
	method := storedShippingMethod{
		ID:               "sm_" + so.Id(),
		Name:             so.Name,
		ShippingOptionID: so.Id(),
		AmountCents:      so.Amount,
		Data:             req.Data,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	writeStoredShippingMethods(car, []storedShippingMethod{method})
	car.Shipping = so.Amount

	recalculateCartTotals(car)
	if err := car.Update(); err != nil {
		return http.Fail(c, 500, "Failed to update cart", err)
	}

	dto := projectStoreCart(c.Context(), org, db, car)
	return http.Render(c, 200, map[string]any{"cart": dto})
}
