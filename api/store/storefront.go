// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/collection"
	"hanzo.ai/commerce/models/lineitem"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/region"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/util/json/http"
)

// Storefront read projections served under /v1/commerce/store/* for
// @hanzo/commerce-sdk storefronts. Every handler is strictly read-only and
// reads ONLY the authenticated org's own namespaced datastore (orgNamespacedDB).

// StoreCountryDTO is a country belonging to a storefront region.
type StoreCountryDTO struct {
	ID          string `json:"id"`
	ISO2        string `json:"iso_2"`
	ISO3        string `json:"iso_3,omitempty"`
	NumCode     int    `json:"num_code,omitempty"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	RegionID    string `json:"region_id"`
}

// StoreRegionDTO is a storefront sales region and its currency/countries.
type StoreRegionDTO struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	CurrencyCode   string            `json:"currency_code"`
	AutomaticTaxes bool              `json:"automatic_taxes"`
	Countries      []StoreCountryDTO `json:"countries"`
	Metadata       map[string]any    `json:"metadata,omitempty"`
}

// StoreImageDTO is a storefront media image URL.
type StoreImageDTO struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

// StoreOptionValueDTO is a single option value on a product or variant.
type StoreOptionValueDTO struct {
	ID       string `json:"id"`
	Value    string `json:"value"`
	OptionID string `json:"option_id"`
}

// StoreProductOptionDTO is a configurable product option (e.g. Size, Color).
type StoreProductOptionDTO struct {
	ID     string                `json:"id"`
	Title  string                `json:"title"`
	Values []StoreOptionValueDTO `json:"values"`
}

// StoreCalculatedPriceDetail describes the price list applied to a calculated price.
type StoreCalculatedPriceDetail struct {
	PriceListType string `json:"price_list_type"`
}

// StoreCalculatedPrice is the calculated storefront price in major currency units.
type StoreCalculatedPrice struct {
	CalculatedAmount float64                    `json:"calculated_amount"`
	OriginalAmount   float64                    `json:"original_amount"`
	CurrencyCode     string                     `json:"currency_code"`
	CalculatedPrice  StoreCalculatedPriceDetail `json:"calculated_price"`
}

// StoreVariantDTO is a sellable product variant on the storefront.
type StoreVariantDTO struct {
	ID                string                `json:"id"`
	Title             string                `json:"title"`
	SKU               string                `json:"sku,omitempty"`
	InventoryQuantity int                   `json:"inventory_quantity"`
	ManageInventory   bool                  `json:"manage_inventory"`
	AllowBackorder    bool                  `json:"allow_backorder"`
	Options           []StoreOptionValueDTO `json:"options"`
	Images            []StoreImageDTO       `json:"images,omitempty"`
	CalculatedPrice   *StoreCalculatedPrice `json:"calculated_price,omitempty"`
}

// StoreProductDTO is a published catalog product projected for the storefront.
type StoreProductDTO struct {
	ID           string                  `json:"id"`
	Title        string                  `json:"title"`
	Subtitle     string                  `json:"subtitle,omitempty"`
	Handle       string                  `json:"handle"`
	Description  string                  `json:"description,omitempty"`
	Thumbnail    string                  `json:"thumbnail,omitempty"`
	Status       string                  `json:"status"`
	CollectionID string                  `json:"collection_id,omitempty"`
	Images       []StoreImageDTO         `json:"images"`
	Options      []StoreProductOptionDTO `json:"options"`
	Variants     []StoreVariantDTO       `json:"variants"`
	Tags         []map[string]string     `json:"tags"`
	Metadata     map[string]any          `json:"metadata,omitempty"`
	CreatedAt    string                  `json:"created_at,omitempty"`
	UpdatedAt    string                  `json:"updated_at,omitempty"`
}

// StoreCollectionDTO is a storefront product collection.
type StoreCollectionDTO struct {
	ID           string         `json:"id"`
	Title        string         `json:"title"`
	Handle       string         `json:"handle"`
	Description  string         `json:"description,omitempty"`
	Image        string         `json:"image,omitempty"`
	ProductCount int            `json:"product_count"`
	Metadata     map[string]any `json:"metadata,omitempty"`
	CreatedAt    string         `json:"created_at,omitempty"`
	UpdatedAt    string         `json:"updated_at,omitempty"`
}

// StoreCategoryDTO is an active storefront product category.
type StoreCategoryDTO struct {
	ID               string             `json:"id"`
	Name             string             `json:"name"`
	Handle           string             `json:"handle"`
	Description      string             `json:"description,omitempty"`
	ParentCategoryID string             `json:"parent_category_id,omitempty"`
	Rank             int                `json:"rank"`
	CategoryChildren []StoreCategoryDTO `json:"category_children"`
	Metadata         map[string]any     `json:"metadata,omitempty"`
}

// StoreLocaleDTO is a locale available on the storefront.
type StoreLocaleDTO struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

// StorePaymentProviderDTO is a payment provider advertised to the storefront.
type StorePaymentProviderDTO struct {
	ID        string `json:"id"`
	IsEnabled bool   `json:"is_enabled"`
}

// StoreShippingOptionDTO is a storefront shipping option.
type StoreShippingOptionDTO struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	PriceType  string  `json:"price_type"`
	Amount     float64 `json:"amount"`
	ProviderID string  `json:"provider_id,omitempty"`
}

// Unexported aliases preserve internal references and tests within package store.
type (
	storeCountryDTO            = StoreCountryDTO
	storeRegionDTO             = StoreRegionDTO
	storeImageDTO              = StoreImageDTO
	storeOptionValueDTO        = StoreOptionValueDTO
	storeProductOptionDTO      = StoreProductOptionDTO
	storeCalculatedPriceDetail = StoreCalculatedPriceDetail
	storeCalculatedPrice       = StoreCalculatedPrice
	storeVariantDTO            = StoreVariantDTO
	storeProductDTO            = StoreProductDTO
	storeCollectionDTO         = StoreCollectionDTO
	storeCategoryDTO           = StoreCategoryDTO
	storeLocaleDTO             = StoreLocaleDTO
	storePaymentProviderDTO    = StorePaymentProviderDTO
	storeShippingOptionDTO     = StoreShippingOptionDTO
)

// NormalizePage clamps limit to [1, 100] (default 20) and offset to >= 0.
func NormalizePage(limit, offset int) (int, int) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

func parsePageParams(c *zip.Ctx) (limit, offset int) {
	limit = 20
	if raw := strings.TrimSpace(c.Query("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	if raw := strings.TrimSpace(c.Query("offset")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			offset = n
		}
	}
	return NormalizePage(limit, offset)
}

func paginateSlice[T any](items []T, limit, offset int) []T {
	if offset >= len(items) {
		return []T{}
	}
	end := offset + limit
	if end > len(items) {
		end = len(items)
	}
	return items[offset:end]
}

func majorAmount(cents currency.Cents, code string) float64 {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "jpy", "krw", "vnd", "bif", "clp", "djf", "gnf", "kmf", "mga", "pyg", "rwf", "ugx", "vuv", "xaf", "xof", "xpf":
		return float64(cents)
	default:
		return float64(cents) / 100.0
	}
}

func defaultCountriesForCurrency(cur, regionID string) []storeCountryDTO {
	mk := func(iso2, iso3 string, num int, name string) storeCountryDTO {
		return storeCountryDTO{
			ID:          iso2,
			ISO2:        iso2,
			ISO3:        iso3,
			NumCode:     num,
			Name:        strings.ToUpper(name),
			DisplayName: name,
			RegionID:    regionID,
		}
	}
	switch strings.ToLower(strings.TrimSpace(cur)) {
	case "eur":
		return []storeCountryDTO{
			mk("ie", "irl", 372, "Ireland"),
			mk("de", "deu", 276, "Germany"),
			mk("fr", "fra", 250, "France"),
			mk("nl", "nld", 528, "Netherlands"),
			mk("be", "bel", 56, "Belgium"),
			mk("es", "esp", 724, "Spain"),
			mk("it", "ita", 380, "Italy"),
			mk("pt", "prt", 620, "Portugal"),
			mk("at", "aut", 40, "Austria"),
			mk("lu", "lux", 442, "Luxembourg"),
			mk("fi", "fin", 246, "Finland"),
		}
	case "gbp":
		return []storeCountryDTO{mk("gb", "gbr", 826, "United Kingdom")}
	case "cad":
		return []storeCountryDTO{mk("ca", "can", 124, "Canada")}
	case "aud":
		return []storeCountryDTO{mk("au", "aus", 36, "Australia")}
	default:
		return []storeCountryDTO{mk("us", "usa", 840, "United States")}
	}
}

func regionNameForCurrency(cur string) string {
	switch strings.ToLower(strings.TrimSpace(cur)) {
	case "eur":
		return "Europe"
	case "gbp":
		return "United Kingdom"
	case "cad":
		return "Canada"
	case "aud":
		return "Australia"
	default:
		return "United States"
	}
}

func projectRegion(r *region.Region) storeRegionDTO {
	id := r.Id()
	cur := strings.ToLower(strings.TrimSpace(r.CurrencyCode))
	countries := make([]storeCountryDTO, 0, len(r.Countries))
	for _, co := range r.Countries {
		iso2 := strings.ToLower(strings.TrimSpace(co.ISO2))
		if iso2 == "" {
			continue
		}
		disp := co.DisplayName
		if disp == "" {
			disp = co.Name
		}
		name := co.Name
		if name == "" {
			name = strings.ToUpper(disp)
		}
		countries = append(countries, storeCountryDTO{
			ID:          iso2,
			ISO2:        iso2,
			ISO3:        strings.ToLower(strings.TrimSpace(co.ISO3)),
			NumCode:     co.NumCode,
			Name:        name,
			DisplayName: disp,
			RegionID:    id,
		})
	}
	if len(countries) == 0 && cur != "" {
		countries = defaultCountriesForCurrency(cur, id)
	}
	var meta map[string]any
	if len(r.Metadata) > 0 {
		meta = publicMetadata(r.Metadata)
	}
	return storeRegionDTO{
		ID:             id,
		Name:           r.Name,
		CurrencyCode:   cur,
		AutomaticTaxes: r.AutomaticTaxes,
		Countries:      countries,
		Metadata:       meta,
	}
}

func loadStoreRegions(c *zip.Ctx) ([]storeRegionDTO, string, error) {
	return loadStoreRegionsForOrg(c.Context(), middleware.GetOrganization(c))
}

func loadStoreRegionsForOrg(ctx context.Context, org *organization.Organization) ([]StoreRegionDTO, string, error) {
	if org == nil {
		return nil, "", fmt.Errorf("store: no organization")
	}
	db := datastore.NewNamespaced(org.Namespaced(ctx))
	rows := make([]*region.Region, 0)
	if _, err := region.Query(db).GetAll(&rows); err != nil {
		return nil, "", err
	}
	out := make([]StoreRegionDTO, 0, len(rows))
	for _, r := range rows {
		if r == nil || r.Deleted {
			continue
		}
		out = append(out, projectRegion(r))
	}
	if len(out) > 0 {
		return out, out[0].CurrencyCode, nil
	}

	// Fallback: derive one region from the org's real store currency when no
	// explicit region records exist yet.
	if s, err := Current(ctx, org); err == nil && s != nil && strings.TrimSpace(string(s.Currency)) != "" {
		cur := strings.ToLower(strings.TrimSpace(string(s.Currency)))
		id := "reg_" + s.Id()
		out = append(out, StoreRegionDTO{
			ID:             id,
			Name:           regionNameForCurrency(cur),
			CurrencyCode:   cur,
			AutomaticTaxes: true,
			Countries:      defaultCountriesForCurrency(cur, id),
		})
		return out, cur, nil
	}
	return []StoreRegionDTO{}, "", nil
}

func listStoreRegions(c *zip.Ctx) error {
	limit, offset := parsePageParams(c)
	page, count, err := StorefrontRegions(c.Context(), middleware.GetOrganization(c), limit, offset)
	if err != nil {
		return http.Fail(c, 500, "Failed to list regions", err)
	}
	return http.Render(c, 200, map[string]any{
		"regions": page,
		"count":   count,
		"limit":   limit,
		"offset":  offset,
	})
}

func getStoreRegion(c *zip.Ctx) error {
	id := strings.TrimSpace(c.Param("regionid"))
	r, found, err := StorefrontRegion(c.Context(), middleware.GetOrganization(c), id)
	if err != nil {
		return http.Fail(c, 500, "Failed to retrieve region", err)
	}
	if !found {
		return http.Fail(c, 404, fmt.Sprintf("Region %q not found", id), nil)
	}
	return http.Render(c, 200, map[string]any{"region": *r})
}

func projectProductOptions(p *product.Product) ([]storeProductOptionDTO, map[string]string) {
	if p == nil {
		return []storeProductOptionDTO{}, nil
	}
	opts := make([]storeProductOptionDTO, 0, len(p.Options))
	optIDByName := make(map[string]string, len(p.Options))
	for i, o := range p.Options {
		if o == nil {
			continue
		}
		name := strings.TrimSpace(o.Name)
		if name == "" {
			continue
		}
		optID := fmt.Sprintf("%s_opt_%d", p.Id(), i)
		optIDByName[strings.ToLower(name)] = optID
		vals := make([]storeOptionValueDTO, 0, len(o.Values))
		for j, v := range o.Values {
			vals = append(vals, storeOptionValueDTO{
				ID:       fmt.Sprintf("%s_val_%d", optID, j),
				Value:    v,
				OptionID: optID,
			})
		}
		opts = append(opts, storeProductOptionDTO{
			ID:     optID,
			Title:  name,
			Values: vals,
		})
	}
	return opts, optIDByName
}

func projectVariantOptions(v *variant.Variant, optIDByName map[string]string) []storeOptionValueDTO {
	if v == nil {
		return []storeOptionValueDTO{}
	}
	vOpts := make([]storeOptionValueDTO, 0, len(v.Options))
	for idx, vo := range v.Options {
		name := strings.TrimSpace(vo.Name)
		optID := optIDByName[strings.ToLower(name)]
		if optID == "" {
			optID = name
		}
		vOpts = append(vOpts, storeOptionValueDTO{
			ID:       fmt.Sprintf("%s_vo_%d", v.Id(), idx),
			Value:    vo.Value,
			OptionID: optID,
		})
	}
	return vOpts
}

func projectProduct(p *product.Product, variants []*variant.Variant, collectionID, fallbackCurrency string) storeProductDTO {
	cur := strings.ToLower(strings.TrimSpace(string(p.Currency)))
	if cur == "" {
		cur = fallbackCurrency
	}
	if cur == "" {
		cur = "eur"
	}

	var imgs []storeImageDTO
	seenImg := map[string]bool{}
	addImg := func(idx int, url string) {
		url = strings.TrimSpace(url)
		if url == "" || seenImg[url] {
			return
		}
		seenImg[url] = true
		imgs = append(imgs, storeImageDTO{
			ID:  fmt.Sprintf("%s_img_%d", p.Id(), idx),
			URL: url,
		})
	}
	addImg(0, p.Image.Url)
	addImg(1, p.Header.Url)
	for i, m := range p.Media {
		addImg(i+2, m.Url)
	}
	if imgs == nil {
		imgs = []storeImageDTO{}
	}
	thumb := ""
	if len(imgs) > 0 {
		thumb = imgs[0].URL
	}

	opts, optIDByName := projectProductOptions(p)

	makePrice := func(cents, msrp currency.Cents, vCur string) *storeCalculatedPrice {
		cCode := strings.ToLower(strings.TrimSpace(vCur))
		if cCode == "" {
			cCode = cur
		}
		orig := cents
		if msrp > cents {
			orig = msrp
		}
		priceType := "default"
		if msrp > cents {
			priceType = "sale"
		}
		return &storeCalculatedPrice{
			CalculatedAmount: majorAmount(cents, cCode),
			OriginalAmount:   majorAmount(orig, cCode),
			CurrencyCode:     cCode,
			CalculatedPrice:  storeCalculatedPriceDetail{PriceListType: priceType},
		}
	}

	vDTOs := make([]storeVariantDTO, 0, len(variants))
	for _, v := range variants {
		if v == nil || v.Deleted {
			continue
		}
		vCur := string(v.Currency)
		priceCents := v.Price
		if priceCents == 0 {
			priceCents = p.Price
		}
		msrp := v.MSRP
		if msrp == 0 {
			msrp = p.MSRP
		}
		vOpts := projectVariantOptions(v, optIDByName)
		var vImgs []storeImageDTO
		if u := strings.TrimSpace(v.Image.Url); u != "" {
			vImgs = append(vImgs, storeImageDTO{ID: v.Id() + "_img_0", URL: u})
		}
		title := strings.TrimSpace(v.Name)
		if title == "" {
			title = "Default"
		}
		_, tracked := stockOf(&lineitem.LineItem{Variant: v, Product: p})
		vDTOs = append(vDTOs, storeVariantDTO{
			ID:                v.Id(),
			Title:             title,
			SKU:               v.SKU,
			InventoryQuantity: v.Inventory,
			ManageInventory:   tracked,
			AllowBackorder:    p.Preorder,
			Options:           vOpts,
			Images:            vImgs,
			CalculatedPrice:   makePrice(priceCents, msrp, vCur),
		})
	}
	if len(vDTOs) == 0 {
		_, tracked := stockOf(&lineitem.LineItem{Product: p})
		vDTOs = append(vDTOs, storeVariantDTO{
			ID:                p.Id(),
			Title:             "Default",
			SKU:               p.SKU,
			InventoryQuantity: p.Inventory,
			ManageInventory:   tracked,
			AllowBackorder:    p.Preorder,
			Options:           []storeOptionValueDTO{},
			CalculatedPrice:   makePrice(p.Price, p.MSRP, cur),
		})
	}

	handle := strings.TrimSpace(p.Slug)
	if handle == "" {
		handle = p.Id()
	}
	var meta map[string]any
	if len(p.Metadata) > 0 {
		meta = p.Metadata
	}
	tags := make([]map[string]string, 0)
	if meta != nil {
		if rawTags, ok := meta["tags"]; ok {
			switch tv := rawTags.(type) {
			case []any:
				for i, item := range tv {
					if str, ok := item.(string); ok && strings.TrimSpace(str) != "" {
						tags = append(tags, map[string]string{
							"id":    fmt.Sprintf("%s_tag_%d", p.Id(), i),
							"value": strings.TrimSpace(str),
						})
					}
				}
			case []string:
				for i, str := range tv {
					if strings.TrimSpace(str) != "" {
						tags = append(tags, map[string]string{
							"id":    fmt.Sprintf("%s_tag_%d", p.Id(), i),
							"value": strings.TrimSpace(str),
						})
					}
				}
			}
		}
	}
	dto := storeProductDTO{
		ID:           p.Id(),
		Title:        p.Name,
		Subtitle:     p.Headline,
		Handle:       handle,
		Description:  p.Description,
		Thumbnail:    thumb,
		Status:       "published",
		CollectionID: collectionID,
		Images:       imgs,
		Options:      opts,
		Variants:     vDTOs,
		Tags:         tags,
		Metadata:     publicMetadata(meta),
	}
	if !p.CreatedAt.IsZero() {
		dto.CreatedAt = p.CreatedAt.UTC().Format(time.RFC3339)
	}
	if !p.UpdatedAt.IsZero() {
		dto.UpdatedAt = p.UpdatedAt.UTC().Format(time.RFC3339)
	}
	return dto
}

func queryValues(c *zip.Ctx, keys ...string) []string {
	var vals []string
	add := func(v string) {
		for _, part := range strings.Split(v, ",") {
			if s := strings.TrimSpace(part); s != "" {
				vals = append(vals, s)
			}
		}
	}
	for _, k := range keys {
		if v := c.Query(k); v != "" {
			add(v)
		}
		base := strings.TrimSuffix(k, "[]")
		for i := 0; i < 20; i++ {
			if v := c.Query(fmt.Sprintf("%s[%d]", base, i)); v != "" {
				add(v)
			}
		}
	}
	return vals
}

func containsAny(set []string, target string) bool {
	if target == "" {
		return false
	}
	for _, s := range set {
		if s == target {
			return true
		}
	}
	return false
}

func listStoreProducts(c *zip.Ctx) error {
	snap, err := getStoreCatalogSnap(c)
	if err != nil {
		return http.Fail(c, 500, "Failed to list products", err)
	}
	if setStorefrontCacheHeaders(c, snap, 30) {
		return nil
	}
	limit, offset := parsePageParams(c)
	res := filterAndPageProducts(snap, StorefrontProductsQuery{
		RegionID:      c.Query("region_id"),
		Handle:        c.Query("handle"),
		Q:             c.Query("q"),
		Order:         c.Query("order"),
		IDs:           queryValues(c, "id", "id[]"),
		CollectionIDs: queryValues(c, "collection_id", "collection_id[]"),
		CategoryIDs:   queryValues(c, "category_id", "category_id[]"),
		Limit:         limit,
		Offset:        offset,
	})
	return http.Render(c, 200, map[string]any{
		"products": res.Products,
		"count":    res.Count,
		"limit":    res.Limit,
		"offset":   res.Offset,
	})
}

func getStoreProduct(c *zip.Ctx) error {
	id := strings.TrimSpace(c.Param("productid"))
	p, found, err := StorefrontProduct(c.Context(), middleware.GetOrganization(c), id)
	if err != nil {
		return http.Fail(c, 500, "Failed to retrieve product", err)
	}
	if !found {
		return http.Fail(c, 404, fmt.Sprintf("Product %q not found", id), nil)
	}
	return http.Render(c, 200, map[string]any{"product": *p})
}

func projectCollection(co *collection.Collection) storeCollectionDTO {
	handle := strings.TrimSpace(co.Slug)
	if handle == "" {
		handle = co.Id()
	}
	meta := map[string]any{
		"product_count": len(co.ProductIds),
	}
	if desc := strings.TrimSpace(co.Description); desc != "" {
		meta["description"] = desc
	}
	imgURL := ""
	var imgs []string
	for _, m := range co.Media {
		if u := strings.TrimSpace(m.Url); u != "" {
			if imgURL == "" {
				imgURL = u
			}
			imgs = append(imgs, u)
		}
	}
	if imgURL != "" {
		meta["image"] = imgURL
		meta["images"] = imgs
	}
	dto := storeCollectionDTO{
		ID:           co.Id(),
		Title:        co.Name,
		Handle:       handle,
		Description:  strings.TrimSpace(co.Description),
		Image:        imgURL,
		ProductCount: len(co.ProductIds),
		Metadata:     meta,
	}
	if !co.CreatedAt.IsZero() {
		dto.CreatedAt = co.CreatedAt.UTC().Format(time.RFC3339)
	}
	if !co.UpdatedAt.IsZero() {
		dto.UpdatedAt = co.UpdatedAt.UTC().Format(time.RFC3339)
	}
	return dto
}

func listStoreCollections(c *zip.Ctx) error {
	limit, offset := parsePageParams(c)
	page, count, err := StorefrontCollections(c.Context(), middleware.GetOrganization(c), c.Query("handle"), limit, offset)
	if err != nil {
		return http.Fail(c, 500, "Failed to list collections", err)
	}
	return http.Render(c, 200, map[string]any{
		"collections": page,
		"count":       count,
		"limit":       limit,
		"offset":      offset,
	})
}

func getStoreCollection(c *zip.Ctx) error {
	id := strings.TrimSpace(c.Param("collectionid"))
	co, found, err := StorefrontCollection(c.Context(), middleware.GetOrganization(c), id)
	if err != nil {
		return http.Fail(c, 500, "Failed to retrieve collection", err)
	}
	if !found {
		return http.Fail(c, 404, fmt.Sprintf("Collection %q not found", id), nil)
	}
	return http.Render(c, 200, map[string]any{"collection": *co})
}

func listStoreCategories(c *zip.Ctx) error {
	limit, offset := parsePageParams(c)
	page, count, err := StorefrontCategories(c.Context(), middleware.GetOrganization(c), c.Query("handle"), limit, offset)
	if err != nil {
		return http.Fail(c, 500, "Failed to list product categories", err)
	}
	return http.Render(c, 200, map[string]any{
		"product_categories": page,
		"count":              count,
		"limit":              limit,
		"offset":             offset,
	})
}

func getStoreVariant(c *zip.Ctx) error {
	id := strings.TrimSpace(c.Param("variantid"))
	v, found, err := StorefrontVariant(c.Context(), middleware.GetOrganization(c), id)
	if err != nil {
		return http.Fail(c, 500, "Failed to retrieve variant", err)
	}
	if !found {
		return http.Fail(c, 404, fmt.Sprintf("Variant %q not found", id), nil)
	}
	return http.Render(c, 200, map[string]any{"variant": *v})
}

func listStoreLocales(c *zip.Ctx) error {
	locales, err := StorefrontLocales(c.Context(), middleware.GetOrganization(c))
	if err != nil {
		return http.Fail(c, 500, "Failed to list locales", err)
	}
	return http.Render(c, 200, map[string]any{"locales": locales})
}

func listStorePaymentProviders(c *zip.Ctx) error {
	providers, err := StorefrontPaymentProviders(c.Context(), middleware.GetOrganization(c))
	if err != nil {
		return http.Fail(c, 500, "Failed to list payment providers", err)
	}
	return http.Render(c, 200, map[string]any{
		"payment_providers": providers,
		"count":             len(providers),
	})
}

func listStoreShippingOptions(c *zip.Ctx) error {
	out, err := StorefrontShippingOptions(c.Context(), middleware.GetOrganization(c))
	if err != nil {
		return http.Fail(c, 500, "Failed to list shipping options", err)
	}
	return http.Render(c, 200, map[string]any{
		"shipping_options": out,
		"count":            len(out),
	})
}
