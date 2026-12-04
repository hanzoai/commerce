// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/collection"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/productcategory"
	"hanzo.ai/commerce/models/region"
	"hanzo.ai/commerce/models/shippingoption"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/util/json/http"
)

// Storefront read projections served under /v1/commerce/store/* for
// @hanzo/commerce-sdk storefronts. Every handler is strictly read-only and
// reads ONLY the authenticated org's own namespaced datastore (orgNamespacedDB).

type storeCountryDTO struct {
	ID          string `json:"id"`
	ISO2        string `json:"iso_2"`
	ISO3        string `json:"iso_3,omitempty"`
	NumCode     int    `json:"num_code,omitempty"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	RegionID    string `json:"region_id"`
}

type storeRegionDTO struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	CurrencyCode   string            `json:"currency_code"`
	AutomaticTaxes bool              `json:"automatic_taxes"`
	Countries      []storeCountryDTO `json:"countries"`
	Metadata       map[string]any    `json:"metadata,omitempty"`
}

type storeImageDTO struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

type storeOptionValueDTO struct {
	ID       string `json:"id"`
	Value    string `json:"value"`
	OptionID string `json:"option_id"`
}

type storeProductOptionDTO struct {
	ID     string                `json:"id"`
	Title  string                `json:"title"`
	Values []storeOptionValueDTO `json:"values"`
}

type storeCalculatedPriceDetail struct {
	PriceListType string `json:"price_list_type"`
}

type storeCalculatedPrice struct {
	CalculatedAmount float64                    `json:"calculated_amount"`
	OriginalAmount   float64                    `json:"original_amount"`
	CurrencyCode     string                     `json:"currency_code"`
	CalculatedPrice  storeCalculatedPriceDetail `json:"calculated_price"`
}

type storeVariantDTO struct {
	ID                string                `json:"id"`
	Title             string                `json:"title"`
	SKU               string                `json:"sku,omitempty"`
	InventoryQuantity int                   `json:"inventory_quantity"`
	ManageInventory   bool                  `json:"manage_inventory"`
	AllowBackorder    bool                  `json:"allow_backorder"`
	Options           []storeOptionValueDTO `json:"options"`
	Images            []storeImageDTO       `json:"images,omitempty"`
	CalculatedPrice   *storeCalculatedPrice `json:"calculated_price,omitempty"`
}

type storeProductDTO struct {
	ID           string                  `json:"id"`
	Title        string                  `json:"title"`
	Subtitle     string                  `json:"subtitle,omitempty"`
	Handle       string                  `json:"handle"`
	Description  string                  `json:"description,omitempty"`
	Thumbnail    string                  `json:"thumbnail,omitempty"`
	Status       string                  `json:"status"`
	CollectionID string                  `json:"collection_id,omitempty"`
	Images       []storeImageDTO         `json:"images"`
	Options      []storeProductOptionDTO `json:"options"`
	Variants     []storeVariantDTO       `json:"variants"`
	Tags         []map[string]string     `json:"tags"`
	Metadata     map[string]any          `json:"metadata,omitempty"`
	CreatedAt    string                  `json:"created_at,omitempty"`
	UpdatedAt    string                  `json:"updated_at,omitempty"`
}

type storeCollectionDTO struct {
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

type storeCategoryDTO struct {
	ID               string             `json:"id"`
	Name             string             `json:"name"`
	Handle           string             `json:"handle"`
	Description      string             `json:"description,omitempty"`
	ParentCategoryID string             `json:"parent_category_id,omitempty"`
	Rank             int                `json:"rank"`
	CategoryChildren []storeCategoryDTO `json:"category_children"`
	Metadata         map[string]any     `json:"metadata,omitempty"`
}

type storeLocaleDTO struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

type storePaymentProviderDTO struct {
	ID        string `json:"id"`
	IsEnabled bool   `json:"is_enabled"`
}

type storeShippingOptionDTO struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	PriceType  string  `json:"price_type"`
	Amount     float64 `json:"amount"`
	ProviderID string  `json:"provider_id,omitempty"`
}

func parsePageParams(c *zip.Ctx) (limit, offset int) {
	limit = 20
	if raw := strings.TrimSpace(c.Query("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > 100 {
		limit = 100
	}
	if raw := strings.TrimSpace(c.Query("offset")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			offset = n
		}
	}
	return limit, offset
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
		meta = r.Metadata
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
	db := orgNamespacedDB(c)
	rows := make([]*region.Region, 0)
	if _, err := region.Query(db).GetAll(&rows); err != nil {
		return nil, "", err
	}
	out := make([]storeRegionDTO, 0, len(rows))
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
	org := middleware.GetOrganization(c)
	if org != nil {
		if s, err := Current(c.Context(), org); err == nil && s != nil && strings.TrimSpace(string(s.Currency)) != "" {
			cur := strings.ToLower(strings.TrimSpace(string(s.Currency)))
			id := "reg_" + s.Id()
			out = append(out, storeRegionDTO{
				ID:             id,
				Name:           regionNameForCurrency(cur),
				CurrencyCode:   cur,
				AutomaticTaxes: true,
				Countries:      defaultCountriesForCurrency(cur, id),
			})
			return out, cur, nil
		}
	}
	return []storeRegionDTO{}, "", nil
}

func listStoreRegions(c *zip.Ctx) error {
	regions, _, err := loadStoreRegions(c)
	if err != nil {
		return http.Fail(c, 500, "Failed to list regions", err)
	}
	limit, offset := parsePageParams(c)
	page := paginateSlice(regions, limit, offset)
	return http.Render(c, 200, map[string]any{
		"regions": page,
		"count":   len(regions),
		"limit":   limit,
		"offset":  offset,
	})
}

func getStoreRegion(c *zip.Ctx) error {
	id := strings.TrimSpace(c.Param("regionid"))
	regions, _, err := loadStoreRegions(c)
	if err != nil {
		return http.Fail(c, 500, "Failed to retrieve region", err)
	}
	for _, r := range regions {
		if r.ID == id {
			return http.Render(c, 200, map[string]any{"region": r})
		}
	}
	return http.Fail(c, 404, fmt.Sprintf("Region %q not found", id), nil)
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

	opts := make([]storeProductOptionDTO, 0, len(p.Options))
	for i, o := range p.Options {
		if o == nil || strings.TrimSpace(o.Name) == "" {
			continue
		}
		optID := fmt.Sprintf("%s_opt_%d", p.Id(), i)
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
			Title:  o.Name,
			Values: vals,
		})
	}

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
		vOpts := make([]storeOptionValueDTO, 0, len(v.Options))
		for idx, vo := range v.Options {
			vOpts = append(vOpts, storeOptionValueDTO{
				ID:       fmt.Sprintf("%s_vo_%d", v.Id(), idx),
				Value:    vo.Value,
				OptionID: vo.Name,
			})
		}
		var vImgs []storeImageDTO
		if u := strings.TrimSpace(v.Image.Url); u != "" {
			vImgs = append(vImgs, storeImageDTO{ID: v.Id() + "_img_0", URL: u})
		}
		title := strings.TrimSpace(v.Name)
		if title == "" {
			title = "Default"
		}
		vDTOs = append(vDTOs, storeVariantDTO{
			ID:                v.Id(),
			Title:             title,
			SKU:               v.SKU,
			InventoryQuantity: v.Inventory,
			ManageInventory:   v.Inventory > 0,
			AllowBackorder:    p.Preorder,
			Options:           vOpts,
			Images:            vImgs,
			CalculatedPrice:   makePrice(priceCents, msrp, vCur),
		})
	}
	if len(vDTOs) == 0 {
		vDTOs = append(vDTOs, storeVariantDTO{
			ID:                p.Id(),
			Title:             "Default",
			SKU:               p.SKU,
			InventoryQuantity: p.Inventory,
			ManageInventory:   p.Inventory > 0,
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
		Metadata:     meta,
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
	regions := snap.regions
	fallbackCur := snap.fallbackCur
	if reqRegion := strings.TrimSpace(c.Query("region_id")); reqRegion != "" {
		for _, r := range regions {
			if r.ID == reqRegion && r.CurrencyCode != "" {
				fallbackCur = r.CurrencyCode
				break
			}
		}
	}
	prods := snap.prods
	varsByProd := snap.varsByProd
	prodColls := snap.prodColls
	collSlugByID := snap.collSlugByID
	if setStorefrontCacheHeaders(c, snap, 30) {
		return nil
	}

	handleFilter := strings.TrimSpace(c.Query("handle"))
	qFilter := strings.ToLower(strings.TrimSpace(c.Query("q")))
	idFilters := queryValues(c, "id", "id[]")
	collFilters := queryValues(c, "collection_id", "collection_id[]")
	catFilters := queryValues(c, "category_id", "category_id[]")

	filtered := make([]storeProductDTO, 0, len(prods))
	for _, p := range prods {
		if p == nil || p.Deleted || p.Hidden {
			continue
		}
		if handleFilter != "" && !strings.EqualFold(p.Slug, handleFilter) && p.Id() != handleFilter {
			continue
		}
		if len(idFilters) > 0 && !containsAny(idFilters, p.Id()) && !containsAny(idFilters, p.Slug) {
			continue
		}
		cid := ""
		if p.Metadata != nil {
			if s, ok := p.Metadata["collection_id"].(string); ok && s != "" {
				cid = s
			}
		}
		allCids := prodColls[p.Id()]
		if cid == "" && len(allCids) > 0 {
			cid = allCids[0]
		}
		if len(collFilters) > 0 {
			matched := containsAny(collFilters, cid)
			if !matched {
				for _, cID := range allCids {
					if containsAny(collFilters, cID) || containsAny(collFilters, collSlugByID[cID]) {
						matched = true
						break
					}
				}
			}
			if !matched && cid != "" && containsAny(collFilters, collSlugByID[cid]) {
				matched = true
			}
			if !matched {
				continue
			}
		}
		if len(catFilters) > 0 {
			matchedCat := false
			if p.Metadata != nil {
				if s, ok := p.Metadata["category_id"].(string); ok && containsAny(catFilters, s) {
					matchedCat = true
				}
				if !matchedCat {
					if s, ok := p.Metadata["category_handle"].(string); ok && containsAny(catFilters, s) {
						matchedCat = true
					}
				}
				if !matchedCat {
					if arr, ok := p.Metadata["category_ids"].([]any); ok {
						for _, item := range arr {
							if s, ok := item.(string); ok && containsAny(catFilters, s) {
								matchedCat = true
								break
							}
						}
					}
				}
			}
			if !matchedCat {
				continue
			}
		}
		if qFilter != "" {
			hay := strings.ToLower(p.Name + " " + p.Slug + " " + p.Description + " " + p.SKU + " " + p.Headline + " " + collSlugByID[cid])
			matchedQ := true
			for _, tok := range strings.Fields(qFilter) {
				if !strings.Contains(hay, tok) {
					matchedQ = false
					break
				}
			}
			if !matchedQ {
				continue
			}
		}
		vs := varsByProd[p.Id()]
		if len(vs) == 0 && len(p.Variants) > 0 {
			vs = p.Variants
		}
		filtered = append(filtered, projectProduct(p, vs, cid, fallbackCur))
	}

	switch strings.TrimSpace(c.Query("order")) {
	case "title":
		sort.Slice(filtered, func(i, j int) bool { return filtered[i].Title < filtered[j].Title })
	case "-title":
		sort.Slice(filtered, func(i, j int) bool { return filtered[i].Title > filtered[j].Title })
	case "created_at":
		sort.Slice(filtered, func(i, j int) bool { return filtered[i].CreatedAt < filtered[j].CreatedAt })
	default:
		sort.Slice(filtered, func(i, j int) bool { return filtered[i].CreatedAt > filtered[j].CreatedAt })
	}

	limit, offset := parsePageParams(c)
	page := paginateSlice(filtered, limit, offset)
	return http.Render(c, 200, map[string]any{
		"products": page,
		"count":    len(filtered),
		"limit":    limit,
		"offset":   offset,
	})
}

func getStoreProduct(c *zip.Ctx) error {
	id := strings.TrimSpace(c.Param("productid"))
	db := orgNamespacedDB(c)
	_, fallbackCur, _ := loadStoreRegions(c)

	prods := make([]*product.Product, 0)
	if _, err := product.Query(db).GetAll(&prods); err != nil {
		return http.Fail(c, 500, "Failed to retrieve product", err)
	}
	for _, p := range prods {
		if p == nil || p.Deleted || p.Hidden {
			continue
		}
		if p.Id() == id || strings.EqualFold(p.Slug, id) {
			vs := make([]*variant.Variant, 0)
			_, _ = variant.Query(db).Filter("ProductId=", p.Id()).GetAll(&vs)
			if len(vs) == 0 && len(p.Variants) > 0 {
				vs = p.Variants
			}
			cid := ""
			if p.Metadata != nil {
				if cs, ok := p.Metadata["collection_id"].(string); ok {
					cid = cs
				}
			}
			if cid == "" {
				colls := make([]*collection.Collection, 0)
				_, _ = collection.Query(db).GetAll(&colls)
				for _, co := range colls {
					if co == nil || co.Deleted {
						continue
					}
					for _, pid := range co.ProductIds {
						if pid == p.Id() {
							cid = co.Id()
							break
						}
					}
					if cid != "" {
						break
					}
				}
			}
			return http.Render(c, 200, map[string]any{
				"product": projectProduct(p, vs, cid, fallbackCur),
			})
		}
	}
	return http.Fail(c, 404, fmt.Sprintf("Product %q not found", id), nil)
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
	db := orgNamespacedDB(c)
	rows := make([]*collection.Collection, 0)
	if _, err := collection.Query(db).GetAll(&rows); err != nil {
		return http.Fail(c, 500, "Failed to list collections", err)
	}
	handleFilter := strings.TrimSpace(c.Query("handle"))
	out := make([]storeCollectionDTO, 0, len(rows))
	for _, co := range rows {
		if co == nil || co.Deleted {
			continue
		}
		if handleFilter != "" && !strings.EqualFold(co.Slug, handleFilter) && co.Id() != handleFilter {
			continue
		}
		out = append(out, projectCollection(co))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ProductCount != out[j].ProductCount {
			return out[i].ProductCount > out[j].ProductCount
		}
		return out[i].Title < out[j].Title
	})
	limit, offset := parsePageParams(c)
	page := paginateSlice(out, limit, offset)
	return http.Render(c, 200, map[string]any{
		"collections": page,
		"count":       len(out),
		"limit":       limit,
		"offset":      offset,
	})
}

func getStoreCollection(c *zip.Ctx) error {
	id := strings.TrimSpace(c.Param("collectionid"))
	db := orgNamespacedDB(c)
	rows := make([]*collection.Collection, 0)
	if _, err := collection.Query(db).GetAll(&rows); err != nil {
		return http.Fail(c, 500, "Failed to retrieve collection", err)
	}
	for _, co := range rows {
		if co == nil || co.Deleted {
			continue
		}
		if co.Id() == id || strings.EqualFold(co.Slug, id) {
			return http.Render(c, 200, map[string]any{"collection": projectCollection(co)})
		}
	}
	return http.Fail(c, 404, fmt.Sprintf("Collection %q not found", id), nil)
}

func listStoreCategories(c *zip.Ctx) error {
	db := orgNamespacedDB(c)
	rows := make([]*productcategory.ProductCategory, 0)
	if _, err := productcategory.Query(db).GetAll(&rows); err != nil {
		return http.Fail(c, 500, "Failed to list product categories", err)
	}
	handleFilter := strings.TrimSpace(c.Query("handle"))
	out := make([]storeCategoryDTO, 0, len(rows))
	for _, cat := range rows {
		if cat == nil || cat.Deleted || cat.IsInternal || !cat.IsActive {
			continue
		}
		if handleFilter != "" && !strings.EqualFold(cat.Handle, handleFilter) && cat.Id() != handleFilter {
			continue
		}
		var meta map[string]any
		if len(cat.Metadata) > 0 {
			meta = cat.Metadata
		}
		out = append(out, storeCategoryDTO{
			ID:               cat.Id(),
			Name:             cat.Name,
			Handle:           cat.Handle,
			Description:      cat.Description,
			ParentCategoryID: cat.ParentId,
			Rank:             cat.Rank,
			CategoryChildren: []storeCategoryDTO{},
			Metadata:         meta,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Rank < out[j].Rank })
	limit, offset := parsePageParams(c)
	page := paginateSlice(out, limit, offset)
	return http.Render(c, 200, map[string]any{
		"product_categories": page,
		"count":              len(out),
		"limit":              limit,
		"offset":             offset,
	})
}

func getStoreVariant(c *zip.Ctx) error {
	id := strings.TrimSpace(c.Param("variantid"))
	db := orgNamespacedDB(c)
	_, fallbackCur, _ := loadStoreRegions(c)

	v := variant.New(db)
	if err := v.GetById(id); err == nil && !v.Deleted {
		cur := string(v.Currency)
		if cur == "" {
			cur = fallbackCur
		}
		if cur == "" {
			cur = "eur"
		}
		return http.Render(c, 200, map[string]any{
			"variant": storeVariantDTO{
				ID:                v.Id(),
				Title:             v.Name,
				SKU:               v.SKU,
				InventoryQuantity: v.Inventory,
				ManageInventory:   v.Inventory > 0,
				Options:           []storeOptionValueDTO{},
				CalculatedPrice: &storeCalculatedPrice{
					CalculatedAmount: majorAmount(v.Price, cur),
					OriginalAmount:   majorAmount(v.Price, cur),
					CurrencyCode:     cur,
					CalculatedPrice:  storeCalculatedPriceDetail{PriceListType: "default"},
				},
			},
		})
	}
	return http.Fail(c, 404, fmt.Sprintf("Variant %q not found", id), nil)
}

func listStoreLocales(c *zip.Ctx) error {
	regions, _, _ := loadStoreRegions(c)
	locales := make([]storeLocaleDTO, 0, 2)
	seen := map[string]bool{}
	add := func(code, name string) {
		if !seen[code] {
			seen[code] = true
			locales = append(locales, storeLocaleDTO{Code: code, Name: name})
		}
	}
	for _, r := range regions {
		for _, co := range r.Countries {
			switch co.ISO2 {
			case "ie":
				add("en-IE", "English (Ireland)")
			case "gb":
				add("en-GB", "English (UK)")
			case "us":
				add("en-US", "English (US)")
			}
		}
	}
	if len(locales) == 0 {
		add("en-US", "English")
	}
	return http.Render(c, 200, map[string]any{"locales": locales})
}

func listStorePaymentProviders(c *zip.Ctx) error {
	providers := []storePaymentProviderDTO{
		{ID: "pp_system_default", IsEnabled: true},
	}
	return http.Render(c, 200, map[string]any{
		"payment_providers": providers,
		"count":             len(providers),
	})
}

func listStoreShippingOptions(c *zip.Ctx) error {
	db := orgNamespacedDB(c)
	_, fallbackCur, _ := loadStoreRegions(c)
	rows := make([]*shippingoption.ShippingOption, 0)
	if _, err := shippingoption.Query(db).GetAll(&rows); err != nil {
		return http.Fail(c, 500, "Failed to list shipping options", err)
	}
	out := make([]storeShippingOptionDTO, 0, len(rows))
	for _, so := range rows {
		if so == nil || so.Deleted {
			continue
		}
		out = append(out, storeShippingOptionDTO{
			ID:         so.Id(),
			Name:       so.Name,
			PriceType:  string(so.PriceType),
			Amount:     majorAmount(so.Amount, fallbackCur),
			ProviderID: so.ProviderId,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Amount != out[j].Amount {
			return out[i].Amount < out[j].Amount
		}
		return out[i].Name < out[j].Name
	})
	return http.Render(c, 200, map[string]any{
		"shipping_options": out,
		"count":            len(out),
	})
}
