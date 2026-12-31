// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"bytes"
	"context"
	stdjson "encoding/json"
	"fmt"
	"strings"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/cart"
	"hanzo.ai/commerce/models/lineitem"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/models/variant"
	ctypes "hanzo.ai/commerce/types"
)

const (
	cartMetaRegionID        = "_region_id"
	cartMetaLocale          = "_locale"
	cartMetaSalesChannelID  = "_sales_channel_id"
	cartMetaShippingAddress = "_shipping_address"
	cartMetaBillingAddress  = "_billing_address"
	cartMetaShippingMethods = "_shipping_methods"
	cartMetaLineMetadata    = "_line_metadata"

	maxCartLineQuantity = 10000
)

// StoreCartAddressDTO is a storefront cart shipping or billing address.
type StoreCartAddressDTO struct {
	ID          string         `json:"id"`
	FirstName   string         `json:"first_name,omitempty"`
	LastName    string         `json:"last_name,omitempty"`
	Phone       string         `json:"phone,omitempty"`
	Company     string         `json:"company,omitempty"`
	Address1    string         `json:"address_1,omitempty"`
	Address2    string         `json:"address_2,omitempty"`
	City        string         `json:"city,omitempty"`
	CountryCode string         `json:"country_code,omitempty"`
	Province    string         `json:"province,omitempty"`
	PostalCode  string         `json:"postal_code,omitempty"`
	Metadata    map[string]any `json:"metadata,omitempty"`
	CreatedAt   string         `json:"created_at,omitempty"`
	UpdatedAt   string         `json:"updated_at,omitempty"`
}

// StoreCartShippingMethodDTO is a shipping method attached to a storefront cart.
type StoreCartShippingMethodDTO struct {
	ID               string         `json:"id"`
	CartID           string         `json:"cart_id"`
	Name             string         `json:"name"`
	Description      string         `json:"description,omitempty"`
	Amount           float64        `json:"amount"`
	IsTaxInclusive   bool           `json:"is_tax_inclusive"`
	ShippingOptionID string         `json:"shipping_option_id,omitempty"`
	Data             map[string]any `json:"data,omitempty"`
	OriginalTotal    float64        `json:"original_total"`
	OriginalSubtotal float64        `json:"original_subtotal"`
	OriginalTaxTotal float64        `json:"original_tax_total"`
	Total            float64        `json:"total"`
	Subtotal         float64        `json:"subtotal"`
	TaxTotal         float64        `json:"tax_total"`
	DiscountTotal    float64        `json:"discount_total"`
	DiscountTaxTotal float64        `json:"discount_tax_total"`
	CreatedAt        string         `json:"created_at,omitempty"`
	UpdatedAt        string         `json:"updated_at,omitempty"`
}

// StoreCartLineVariantDTO embeds the projected variant with its parent product
// so storefront cart components can render variant options and product images.
type StoreCartLineVariantDTO struct {
	StoreVariantDTO
	Product *StoreProductDTO `json:"product,omitempty"`
}

// StoreCartLineItemDTO is a line item in a storefront cart.
type StoreCartLineItemDTO struct {
	ID                 string                   `json:"id"`
	CartID             string                   `json:"cart_id"`
	Title              string                   `json:"title"`
	Subtitle           string                   `json:"subtitle,omitempty"`
	Thumbnail          string                   `json:"thumbnail,omitempty"`
	Quantity           int                      `json:"quantity"`
	ProductID          string                   `json:"product_id,omitempty"`
	ProductTitle       string                   `json:"product_title,omitempty"`
	ProductDescription string                   `json:"product_description,omitempty"`
	ProductSubtitle    string                   `json:"product_subtitle,omitempty"`
	ProductHandle      string                   `json:"product_handle,omitempty"`
	Product            *StoreProductDTO         `json:"product,omitempty"`
	VariantID          string                   `json:"variant_id,omitempty"`
	VariantTitle       string                   `json:"variant_title,omitempty"`
	VariantSKU         string                   `json:"variant_sku,omitempty"`
	Variant            *StoreCartLineVariantDTO `json:"variant,omitempty"`
	RequiresShipping   bool                     `json:"requires_shipping"`
	IsDiscountable     bool                     `json:"is_discountable"`
	IsTaxInclusive     bool                     `json:"is_tax_inclusive"`
	UnitPrice          float64                  `json:"unit_price"`
	CompareAtUnitPrice *float64                 `json:"compare_at_unit_price,omitempty"`
	OriginalTotal      float64                  `json:"original_total"`
	OriginalSubtotal   float64                  `json:"original_subtotal"`
	OriginalTaxTotal   float64                  `json:"original_tax_total"`
	ItemTotal          float64                  `json:"item_total"`
	ItemSubtotal       float64                  `json:"item_subtotal"`
	ItemTaxTotal       float64                  `json:"item_tax_total"`
	Total              float64                  `json:"total"`
	Subtotal           float64                  `json:"subtotal"`
	TaxTotal           float64                  `json:"tax_total"`
	DiscountTotal      float64                  `json:"discount_total"`
	DiscountTaxTotal   float64                  `json:"discount_tax_total"`
	Metadata           map[string]any           `json:"metadata,omitempty"`
}

// StoreCartPromotionDTO is a promotion code applied to a storefront cart.
type StoreCartPromotionDTO struct {
	ID   string `json:"id"`
	Code string `json:"code,omitempty"`
	// Applicable is Shopify's answer for this cart; absent when it has not
	// been asked or did not say.
	Applicable *bool `json:"applicable,omitempty"`
}

// StoreCartDTO is the Medusa-compatible storefront cart projection backed by
// hanzo.ai/commerce/models/cart. Monetary fields are in major currency units.
type StoreCartDTO struct {
	ID                       string                       `json:"id"`
	RegionID                 string                       `json:"region_id,omitempty"`
	Region                   *StoreRegionDTO              `json:"region,omitempty"`
	CustomerID               string                       `json:"customer_id,omitempty"`
	SalesChannelID           string                       `json:"sales_channel_id,omitempty"`
	Email                    string                       `json:"email,omitempty"`
	Locale                   string                       `json:"locale,omitempty"`
	CurrencyCode             string                       `json:"currency_code"`
	ShippingAddress          *StoreCartAddressDTO         `json:"shipping_address,omitempty"`
	BillingAddress           *StoreCartAddressDTO         `json:"billing_address,omitempty"`
	Items                    []StoreCartLineItemDTO       `json:"items"`
	ShippingMethods          []StoreCartShippingMethodDTO `json:"shipping_methods"`
	Promotions               []StoreCartPromotionDTO      `json:"promotions"`
	ShopifyEstimate          *StoreShopifyEstimate        `json:"shopify_estimate,omitempty"`
	PaymentCollection        *StorePaymentCollectionDTO   `json:"payment_collection,omitempty"`
	Metadata                 map[string]any               `json:"metadata,omitempty"`
	CreatedAt                string                       `json:"created_at,omitempty"`
	UpdatedAt                string                       `json:"updated_at,omitempty"`
	CompletedAt              string                       `json:"completed_at,omitempty"`
	OriginalItemTotal        float64                      `json:"original_item_total"`
	OriginalItemSubtotal     float64                      `json:"original_item_subtotal"`
	OriginalItemTaxTotal     float64                      `json:"original_item_tax_total"`
	ItemTotal                float64                      `json:"item_total"`
	ItemSubtotal             float64                      `json:"item_subtotal"`
	ItemTaxTotal             float64                      `json:"item_tax_total"`
	OriginalTotal            float64                      `json:"original_total"`
	OriginalSubtotal         float64                      `json:"original_subtotal"`
	OriginalTaxTotal         float64                      `json:"original_tax_total"`
	Total                    float64                      `json:"total"`
	Subtotal                 float64                      `json:"subtotal"`
	TaxTotal                 float64                      `json:"tax_total"`
	DiscountTotal            float64                      `json:"discount_total"`
	DiscountSubtotal         float64                      `json:"discount_subtotal"`
	DiscountTaxTotal         float64                      `json:"discount_tax_total"`
	GiftCardTotal            float64                      `json:"gift_card_total"`
	GiftCardTaxTotal         float64                      `json:"gift_card_tax_total"`
	ShippingTotal            float64                      `json:"shipping_total"`
	ShippingSubtotal         float64                      `json:"shipping_subtotal"`
	ShippingTaxTotal         float64                      `json:"shipping_tax_total"`
	OriginalShippingTotal    float64                      `json:"original_shipping_total"`
	OriginalShippingSubtotal float64                      `json:"original_shipping_subtotal"`
	OriginalShippingTaxTotal float64                      `json:"original_shipping_tax_total"`
}

type storeAddressInput struct {
	FirstName   string         `json:"first_name,omitempty"`
	LastName    string         `json:"last_name,omitempty"`
	Phone       string         `json:"phone,omitempty"`
	Company     string         `json:"company,omitempty"`
	Address1    string         `json:"address_1,omitempty"`
	Address2    string         `json:"address_2,omitempty"`
	City        string         `json:"city,omitempty"`
	CountryCode string         `json:"country_code,omitempty"`
	Province    string         `json:"province,omitempty"`
	PostalCode  string         `json:"postal_code,omitempty"`
	Metadata    map[string]any `json:"metadata,omitempty"`
}

type storeAddLineItemReq struct {
	VariantID string         `json:"variant_id"`
	Quantity  int            `json:"quantity"`
	Metadata  map[string]any `json:"metadata,omitempty"`
}

type storeUpdateLineItemReq struct {
	Quantity int            `json:"quantity"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

type storeCreateCartReq struct {
	RegionID        string                `json:"region_id,omitempty"`
	CurrencyCode    string                `json:"currency_code,omitempty"`
	Email           string                `json:"email,omitempty"`
	Locale          string                `json:"locale,omitempty"`
	SalesChannelID  string                `json:"sales_channel_id,omitempty"`
	ShippingAddress stdjson.RawMessage    `json:"shipping_address,omitempty"`
	BillingAddress  stdjson.RawMessage    `json:"billing_address,omitempty"`
	Items           []storeAddLineItemReq `json:"items,omitempty"`
	PromoCodes      []string              `json:"promo_codes,omitempty"`
	Metadata        map[string]any        `json:"metadata,omitempty"`
}

type storeUpdateCartReq struct {
	RegionID        *string            `json:"region_id,omitempty"`
	Email           *string            `json:"email,omitempty"`
	Locale          *string            `json:"locale,omitempty"`
	SalesChannelID  *string            `json:"sales_channel_id,omitempty"`
	ShippingAddress stdjson.RawMessage `json:"shipping_address,omitempty"`
	BillingAddress  stdjson.RawMessage `json:"billing_address,omitempty"`
	PromoCodes      []string           `json:"promo_codes,omitempty"`
	HasPromoCodes   bool               `json:"-"`
	Metadata        map[string]any     `json:"metadata,omitempty"`
}

type storeAddShippingMethodReq struct {
	OptionID         string         `json:"option_id"`
	ShippingOptionID string         `json:"shipping_option_id,omitempty"`
	Data             map[string]any `json:"data,omitempty"`
}

type storedShippingMethod struct {
	ID               string         `json:"id"`
	Name             string         `json:"name"`
	ShippingOptionID string         `json:"shipping_option_id"`
	AmountCents      currency.Cents `json:"amount_cents"`
	Data             map[string]any `json:"data,omitempty"`
	CreatedAt        string         `json:"created_at,omitempty"`
	UpdatedAt        string         `json:"updated_at,omitempty"`
}

func setCartNoStoreHeaders(c *zip.Ctx) {
	c.SetHeader("Cache-Control", "private, no-store")
	c.SetHeader("CDN-Cache-Control", "no-store")
}

func decodeOptionalJSON(body []byte, dst any) error {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil
	}
	return stdjson.Unmarshal(trimmed, dst)
}

func parseAddressRaw(raw stdjson.RawMessage) (*storeAddressInput, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false, nil
	}
	// StoreUpdateCart allows shipping_address/billing_address as an object or
	// saved-address ID string; ignore bare string IDs safely.
	if trimmed[0] == '"' {
		return nil, false, nil
	}
	var in storeAddressInput
	if err := stdjson.Unmarshal(trimmed, &in); err != nil {
		return nil, false, err
	}
	return &in, true, nil
}

func ensureCartMeta(car *cart.Cart) {
	if car.Metadata == nil {
		car.Metadata = make(ctypes.Map)
	}
}

func applyUserCartMetadata(car *cart.Cart, userMeta map[string]any) {
	if userMeta == nil {
		return
	}
	ensureCartMeta(car)
	for k, v := range userMeta {
		if strings.HasPrefix(k, "_") {
			continue
		}
		car.Metadata[k] = v
	}
}

func applyAddressToCart(car *cart.Cart, dst *ctypes.Address, in *storeAddressInput, metaKey string) {
	if in == nil {
		return
	}
	ensureCartMeta(car)
	first := strings.TrimSpace(in.FirstName)
	last := strings.TrimSpace(in.LastName)
	dst.Name = strings.TrimSpace(first + " " + last)
	dst.Line1 = strings.TrimSpace(in.Address1)
	dst.Line2 = strings.TrimSpace(in.Address2)
	dst.City = strings.TrimSpace(in.City)
	dst.State = strings.TrimSpace(in.Province)
	dst.PostalCode = strings.TrimSpace(in.PostalCode)
	dst.Country = strings.ToLower(strings.TrimSpace(in.CountryCode))
	if co := strings.TrimSpace(in.Company); co != "" && car.Company == "" {
		car.Company = co
	}
	now := time.Now().UTC().Format(time.RFC3339)
	entry := map[string]any{
		"first_name":   first,
		"last_name":    last,
		"phone":        strings.TrimSpace(in.Phone),
		"company":      strings.TrimSpace(in.Company),
		"address_1":    dst.Line1,
		"address_2":    dst.Line2,
		"city":         dst.City,
		"country_code": dst.Country,
		"province":     dst.State,
		"postal_code":  dst.PostalCode,
		"updated_at":   now,
	}
	if prev, ok := car.Metadata[metaKey].(map[string]any); ok {
		if ca, ok := prev["created_at"].(string); ok && ca != "" {
			entry["created_at"] = ca
		}
	}
	if _, ok := entry["created_at"]; !ok {
		entry["created_at"] = now
	}
	if len(in.Metadata) > 0 {
		entry["metadata"] = in.Metadata
	}
	car.Metadata[metaKey] = entry
}

func recalculateCartTotals(car *cart.Cart) {
	var lineTotal currency.Cents
	for _, li := range car.Items {
		if li.Free || li.Quantity <= 0 {
			continue
		}
		lineTotal += li.TotalPrice()
	}
	car.LineTotal = lineTotal
	if car.Discount < 0 {
		car.Discount = 0
	}
	if car.Discount > car.LineTotal {
		car.Discount = car.LineTotal
	}
	car.Subtotal = car.LineTotal - car.Discount
	if car.Shipping < 0 {
		car.Shipping = 0
	}
	if car.Tax < 0 {
		car.Tax = 0
	}
	car.Total = car.Subtotal + car.Shipping + car.Tax
}

func findOrgCart(ctx context.Context, org *organization.Organization, cartID string) (*cart.Cart, *datastore.Datastore, bool) {
	cartID = strings.TrimSpace(cartID)
	if org == nil || cartID == "" {
		return nil, nil, false
	}
	db := datastore.NewNamespaced(org.Namespaced(ctx))
	car := cart.New(db)
	if err := car.Get(db.NewKey(car.Kind(), cartID, 0, nil)); err != nil || car.Key().Kind() != car.Kind() || car.Deleted {
		return nil, db, false
	}
	ensureCartMeta(car)
	return car, db, true
}

func resolveRegionForCart(ctx context.Context, org *organization.Organization, requestedID string) (*StoreRegionDTO, string, error) {
	regions, fallbackCur, err := loadStoreRegionsForOrg(ctx, org)
	if err != nil {
		return nil, "", err
	}
	requestedID = strings.TrimSpace(requestedID)
	if requestedID != "" {
		for i := range regions {
			if regions[i].ID == requestedID {
				cp := regions[i]
				return &cp, cp.CurrencyCode, nil
			}
		}
		return nil, "", fmt.Errorf("region %q not found", requestedID)
	}
	if len(regions) > 0 {
		cp := regions[0]
		return &cp, cp.CurrencyCode, nil
	}
	return nil, fallbackCur, nil
}

// resolvePublicCartLineItem loads a published variant (or product fallback for
// single-variant products projected with variant.id == product.id) strictly
// inside the org's namespaced datastore. Hidden or deleted items return found=false.
func resolvePublicCartLineItem(db *datastore.Datastore, variantID string) (*lineitem.LineItem, bool) {
	variantID = strings.TrimSpace(variantID)
	if variantID == "" {
		return nil, false
	}

	v := variant.New(db)
	if err := v.GetById(variantID); err == nil && v.Key().Kind() == v.Kind() && !v.Deleted {
		var parent *product.Product
		if v.ProductId != "" {
			p := product.New(db)
			if perr := p.GetById(v.ProductId); perr != nil || p.Key().Kind() != p.Kind() || p.Deleted || p.Hidden {
				return nil, false
			}
			parent = p
		}
		li := &lineitem.LineItem{
			Variant:             v,
			VariantId:           v.Id(),
			VariantName:         v.Name,
			VariantSKU:          v.SKU,
			ProductCachedValues: v.ProductCachedValues,
		}
		if parent != nil {
			li.Product = parent
			li.ProductId = parent.Id()
			li.ProductName = parent.Name
			li.ProductSlug = parent.Slug
			li.ProductSKU = parent.SKU
			if li.Price == 0 {
				li.Price = parent.Price
			}
		}
		return li, true
	}

	// Fallback: products without explicit variant rows are projected on the
	// storefront with a default variant whose ID equals the product ID.
	p := product.New(db)
	if err := p.GetById(variantID); err == nil && p.Key().Kind() == p.Kind() && !p.Deleted && !p.Hidden {
		li := &lineitem.LineItem{
			Product:             p,
			ProductId:           p.Id(),
			ProductName:         p.Name,
			ProductSlug:         p.Slug,
			ProductSKU:          p.SKU,
			ProductCachedValues: p.ProductCachedValues,
		}
		return li, true
	}

	return nil, false
}

func checkStock(li *lineitem.LineItem, qty int) error {
	if limit, managed := stockOf(li); managed && qty > limit {
		return fmt.Errorf("only %d in stock", limit)
	}
	return nil
}

func addOrIncrementCartLine(db *datastore.Datastore, car *cart.Cart, req storeAddLineItemReq) (int, error) {
	variantID := strings.TrimSpace(req.VariantID)
	if variantID == "" {
		return 400, fmt.Errorf("variant_id is required")
	}
	if req.Quantity <= 0 || req.Quantity > maxCartLineQuantity {
		return 400, fmt.Errorf("quantity must be between 1 and %d", maxCartLineQuantity)
	}

	resolved, ok := resolvePublicCartLineItem(db, variantID)
	if !ok {
		return 404, fmt.Errorf("variant %q not found", variantID)
	}

	lineID := resolved.Id()
	found := false
	for i := range car.Items {
		if car.Items[i].Id() == lineID || car.Items[i].HasId(variantID) {
			nextQty := car.Items[i].Quantity + req.Quantity
			if nextQty > maxCartLineQuantity {
				return 400, fmt.Errorf("quantity exceeds maximum (%d)", maxCartLineQuantity)
			}
			if err := checkStock(resolved, nextQty); err != nil {
				return 409, err
			}
			car.Items[i].Quantity = nextQty
			found = true
			break
		}
	}
	if !found {
		if err := checkStock(resolved, req.Quantity); err != nil {
			return 409, err
		}
		resolved.Quantity = req.Quantity
		car.Items = append(car.Items, *resolved)
	}

	if len(req.Metadata) > 0 {
		setLineItemMetadata(car, lineID, req.Metadata)
	}
	return 200, nil
}

func setLineItemMetadata(car *cart.Cart, lineID string, meta map[string]any) {
	if lineID == "" || meta == nil {
		return
	}
	ensureCartMeta(car)
	all, _ := car.Metadata[cartMetaLineMetadata].(map[string]any)
	if all == nil {
		all = map[string]any{}
	}
	all[lineID] = meta
	car.Metadata[cartMetaLineMetadata] = all
}

func getLineItemMetadata(car *cart.Cart, lineID string) map[string]any {
	if car.Metadata == nil || lineID == "" {
		return nil
	}
	all, ok := car.Metadata[cartMetaLineMetadata].(map[string]any)
	if !ok {
		return nil
	}
	m, _ := all[lineID].(map[string]any)
	return m
}

func deleteLineItemMetadata(car *cart.Cart, lineID string) {
	if car.Metadata == nil || lineID == "" {
		return
	}
	all, ok := car.Metadata[cartMetaLineMetadata].(map[string]any)
	if !ok {
		return
	}
	delete(all, lineID)
	car.Metadata[cartMetaLineMetadata] = all
}

func metaString(m ctypes.Map, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

func projectCartAddress(car *cart.Cart, addr ctypes.Address, metaKey, idSuffix string) *StoreCartAddressDTO {
	if car.Metadata != nil {
		if raw, ok := car.Metadata[metaKey].(map[string]any); ok && len(raw) > 0 {
			str := func(k string) string {
				v, _ := raw[k].(string)
				return v
			}
			dto := &StoreCartAddressDTO{
				ID:          car.Id() + "_" + idSuffix,
				FirstName:   str("first_name"),
				LastName:    str("last_name"),
				Phone:       str("phone"),
				Company:     str("company"),
				Address1:    str("address_1"),
				Address2:    str("address_2"),
				City:        str("city"),
				CountryCode: str("country_code"),
				Province:    str("province"),
				PostalCode:  str("postal_code"),
				CreatedAt:   str("created_at"),
				UpdatedAt:   str("updated_at"),
			}
			if md, ok := raw["metadata"].(map[string]any); ok && len(md) > 0 {
				dto.Metadata = md
			}
			return dto
		}
	}
	if addr.Empty() && strings.TrimSpace(addr.Name) == "" {
		return nil
	}
	parts := strings.SplitN(strings.TrimSpace(addr.Name), " ", 2)
	first := ""
	last := ""
	if len(parts) > 0 {
		first = parts[0]
	}
	if len(parts) > 1 {
		last = parts[1]
	}
	return &StoreCartAddressDTO{
		ID:          car.Id() + "_" + idSuffix,
		FirstName:   first,
		LastName:    last,
		Company:     car.Company,
		Address1:    addr.Line1,
		Address2:    addr.Line2,
		City:        addr.City,
		CountryCode: strings.ToLower(strings.TrimSpace(addr.Country)),
		Province:    addr.State,
		PostalCode:  addr.PostalCode,
	}
}

func readStoredShippingMethods(car *cart.Cart) []storedShippingMethod {
	if car.Metadata == nil {
		return nil
	}
	raw, ok := car.Metadata[cartMetaShippingMethods]
	if !ok || raw == nil {
		return nil
	}
	b, err := stdjson.Marshal(raw)
	if err != nil {
		return nil
	}
	var out []storedShippingMethod
	if err := stdjson.Unmarshal(b, &out); err != nil {
		return nil
	}
	return out
}

func writeStoredShippingMethods(car *cart.Cart, methods []storedShippingMethod) {
	ensureCartMeta(car)
	car.Metadata[cartMetaShippingMethods] = methods
}
