// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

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
			varDTO = &StoreCartLineVariantDTO{
				StoreVariantDTO: StoreVariantDTO{
					ID:                vari.Id(),
					Title:             vTitle,
					SKU:               vari.SKU,
					InventoryQuantity: vari.Inventory,
					ManageInventory:   vari.Inventory > 0,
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
		return http.Fail(c, 409, "Cart is already completed", nil)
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
		return http.Fail(c, 409, "Cart is already completed", nil)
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
		return http.Fail(c, 409, "Cart is already completed", nil)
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
		return http.Fail(c, 409, "Cart is already completed", nil)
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
		return http.Fail(c, 409, "Cart is already completed", nil)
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
