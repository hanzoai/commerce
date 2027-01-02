// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

// storefront_core.go — value-taking, request-free storefront read projections.
//
// Both the module's own HTTP handlers (storefront.go, storefront_cache.go) and
// hanzoai/cloud's typed /v1/commerce/store/* operations call these functions so
// catalog filtering, price calculation, pagination, tenant namespacing, and
// snapshot caching have one single implementation.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/collection"
	"hanzo.ai/commerce/models/lineitem"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/productcategory"
	"hanzo.ai/commerce/models/shippingoption"
	"hanzo.ai/commerce/models/variant"
)

// StorefrontProductsQuery filters, sorts, and pages storefront products.
type StorefrontProductsQuery struct {
	RegionID      string
	Handle        string
	Q             string
	Order         string
	IDs           []string
	CollectionIDs []string
	CategoryIDs   []string
	Limit         int
	Offset        int
}

// StorefrontProductsResult is a page of storefront products plus cache metadata.
type StorefrontProductsResult struct {
	Products       []StoreProductDTO
	Count          int
	Limit          int
	Offset         int
	CatalogVersion string
	OrgKey         string
}

// StorefrontSearchIndexResult is the org's compact catalog search index plus cache metadata.
type StorefrontSearchIndexResult struct {
	Version string
	Count   int
	Items   []StoreSearchItemDTO
	OrgKey  string
}

// StorefrontRegions lists the org's sales regions (paged), falling back to a
// derived region from the org's store currency when no explicit regions exist.
func StorefrontRegions(ctx context.Context, org *organization.Organization, limit, offset int) ([]StoreRegionDTO, int, error) {
	limit, offset = NormalizePage(limit, offset)
	regions, _, err := loadStoreRegionsForOrg(ctx, org)
	if err != nil {
		return nil, 0, err
	}
	return paginateSlice(regions, limit, offset), len(regions), nil
}

// StorefrontRegion returns one storefront region by id inside org's namespace.
func StorefrontRegion(ctx context.Context, org *organization.Organization, id string) (*StoreRegionDTO, bool, error) {
	id = strings.TrimSpace(id)
	regions, _, err := loadStoreRegionsForOrg(ctx, org)
	if err != nil {
		return nil, false, err
	}
	for _, r := range regions {
		if r.ID == id {
			cp := r
			return &cp, true, nil
		}
	}
	return nil, false, nil
}

// StorefrontProducts filters, sorts, and pages published storefront products for org.
func StorefrontProducts(ctx context.Context, org *organization.Organization, q StorefrontProductsQuery) (StorefrontProductsResult, error) {
	snap, err := getStoreCatalogSnapForOrg(ctx, org)
	if err != nil {
		return StorefrontProductsResult{}, err
	}
	return filterAndPageProducts(snap, q), nil
}

func filterAndPageProducts(snap *storeCatalogSnap, q StorefrontProductsQuery) StorefrontProductsResult {
	fallbackCur := snap.fallbackCur
	if reqRegion := strings.TrimSpace(q.RegionID); reqRegion != "" {
		for _, r := range snap.regions {
			if r.ID == reqRegion && r.CurrencyCode != "" {
				fallbackCur = r.CurrencyCode
				break
			}
		}
	}

	handleFilter := strings.TrimSpace(q.Handle)
	qFilter := strings.ToLower(strings.TrimSpace(q.Q))
	idFilters := q.IDs
	collFilters := q.CollectionIDs
	catFilters := q.CategoryIDs

	filtered := make([]StoreProductDTO, 0, len(snap.prods))
	for _, p := range snap.prods {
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
		allCids := snap.prodColls[p.Id()]
		if cid == "" && len(allCids) > 0 {
			cid = allCids[0]
		}
		if len(collFilters) > 0 {
			matched := containsAny(collFilters, cid)
			if !matched {
				for _, cID := range allCids {
					if containsAny(collFilters, cID) || containsAny(collFilters, snap.collSlugByID[cID]) {
						matched = true
						break
					}
				}
			}
			if !matched && cid != "" && containsAny(collFilters, snap.collSlugByID[cid]) {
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
			hay := strings.ToLower(p.Name + " " + p.Slug + " " + p.Description + " " + p.SKU + " " + p.Headline + " " + snap.collSlugByID[cid])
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
		vs := snap.varsByProd[p.Id()]
		if len(vs) == 0 && len(p.Variants) > 0 {
			vs = p.Variants
		}
		filtered = append(filtered, projectProduct(p, vs, cid, fallbackCur))
	}

	switch strings.TrimSpace(q.Order) {
	case "title":
		sort.Slice(filtered, func(i, j int) bool { return filtered[i].Title < filtered[j].Title })
	case "-title":
		sort.Slice(filtered, func(i, j int) bool { return filtered[i].Title > filtered[j].Title })
	case "created_at":
		sort.Slice(filtered, func(i, j int) bool { return filtered[i].CreatedAt < filtered[j].CreatedAt })
	default:
		sort.Slice(filtered, func(i, j int) bool { return filtered[i].CreatedAt > filtered[j].CreatedAt })
	}

	limit, offset := NormalizePage(q.Limit, q.Offset)
	page := paginateSlice(filtered, limit, offset)
	return StorefrontProductsResult{
		Products:       page,
		Count:          len(filtered),
		Limit:          limit,
		Offset:         offset,
		CatalogVersion: snap.catalogVersion,
		OrgKey:         snap.orgKey,
	}
}

// StorefrontProduct returns one visible product by id or slug inside org's namespace.
func StorefrontProduct(ctx context.Context, org *organization.Organization, id string) (*StoreProductDTO, bool, error) {
	if org == nil {
		return nil, false, fmt.Errorf("store: no organization")
	}
	id = strings.TrimSpace(id)
	db := datastore.NewNamespaced(org.Namespaced(ctx))
	_, fallbackCur, _ := loadStoreRegionsForOrg(ctx, org)

	// Fast path: direct primary-key / exact-slug lookup avoids scanning and
	// deserializing every product in the org on single-product detail pages.
	var matched *product.Product
	if id != "" {
		direct := product.New(db)
		if err := direct.GetById(id); err == nil {
			if direct.Deleted || direct.Hidden {
				return nil, false, nil
			}
			matched = direct
		} else if !errors.Is(err, datastore.ErrNoSuchEntity) {
			return nil, false, err
		}
	}
	if matched == nil {
		prods := make([]*product.Product, 0)
		if _, err := product.Query(db).GetAll(&prods); err != nil {
			return nil, false, err
		}
		for _, p := range prods {
			if p == nil || p.Deleted || p.Hidden {
				continue
			}
			if p.Id() == id || strings.EqualFold(p.Slug, id) {
				matched = p
				break
			}
		}
	}
	if matched == nil {
		return nil, false, nil
	}

	p := matched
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
	dto := projectProduct(p, vs, cid, fallbackCur)
	return &dto, true, nil
}

// StorefrontSearchIndex builds or returns the cached compact catalog search index for org.
func StorefrontSearchIndex(ctx context.Context, org *organization.Organization) (StorefrontSearchIndexResult, error) {
	snap, err := getStoreCatalogSnapForOrg(ctx, org)
	if err != nil {
		return StorefrontSearchIndexResult{}, err
	}
	items := snap.searchIndex
	if items == nil {
		items = []StoreSearchItemDTO{}
	}
	return StorefrontSearchIndexResult{
		Version: snap.catalogVersion,
		Count:   len(items),
		Items:   items,
		OrgKey:  snap.orgKey,
	}, nil
}

// StorefrontCollections lists product collections for org, optionally filtered by handle/id.
func StorefrontCollections(ctx context.Context, org *organization.Organization, handle string, limit, offset int) ([]StoreCollectionDTO, int, error) {
	if org == nil {
		return nil, 0, fmt.Errorf("store: no organization")
	}
	limit, offset = NormalizePage(limit, offset)
	db := datastore.NewNamespaced(org.Namespaced(ctx))
	rows := make([]*collection.Collection, 0)
	if _, err := collection.Query(db).GetAll(&rows); err != nil {
		return nil, 0, err
	}
	handleFilter := strings.TrimSpace(handle)
	out := make([]StoreCollectionDTO, 0, len(rows))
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
	return paginateSlice(out, limit, offset), len(out), nil
}

// StorefrontCollection returns one collection by id or slug inside org's namespace.
func StorefrontCollection(ctx context.Context, org *organization.Organization, id string) (*StoreCollectionDTO, bool, error) {
	if org == nil {
		return nil, false, fmt.Errorf("store: no organization")
	}
	id = strings.TrimSpace(id)
	db := datastore.NewNamespaced(org.Namespaced(ctx))

	// Fast path: direct primary-key / exact-slug lookup avoids full collection scan.
	if id != "" {
		direct := collection.New(db)
		if err := direct.GetById(id); err == nil {
			if direct.Deleted {
				return nil, false, nil
			}
			dto := projectCollection(direct)
			return &dto, true, nil
		} else if !errors.Is(err, datastore.ErrNoSuchEntity) {
			return nil, false, err
		}
	}

	rows := make([]*collection.Collection, 0)
	if _, err := collection.Query(db).GetAll(&rows); err != nil {
		return nil, false, err
	}
	for _, co := range rows {
		if co == nil || co.Deleted {
			continue
		}
		if co.Id() == id || strings.EqualFold(co.Slug, id) {
			dto := projectCollection(co)
			return &dto, true, nil
		}
	}
	return nil, false, nil
}

// StorefrontCategories lists active non-internal product categories for org.
func StorefrontCategories(ctx context.Context, org *organization.Organization, handle string, limit, offset int) ([]StoreCategoryDTO, int, error) {
	if org == nil {
		return nil, 0, fmt.Errorf("store: no organization")
	}
	limit, offset = NormalizePage(limit, offset)
	db := datastore.NewNamespaced(org.Namespaced(ctx))
	rows := make([]*productcategory.ProductCategory, 0)
	if _, err := productcategory.Query(db).GetAll(&rows); err != nil {
		return nil, 0, err
	}
	handleFilter := strings.TrimSpace(handle)
	out := make([]StoreCategoryDTO, 0, len(rows))
	for _, cat := range rows {
		if cat == nil || cat.Deleted || cat.IsInternal || !cat.IsActive {
			continue
		}
		if handleFilter != "" && !strings.EqualFold(cat.Handle, handleFilter) && cat.Id() != handleFilter {
			continue
		}
		var meta map[string]any
		if len(cat.Metadata) > 0 {
			meta = publicMetadata(cat.Metadata)
		}
		out = append(out, StoreCategoryDTO{
			ID:               cat.Id(),
			Name:             cat.Name,
			Handle:           cat.Handle,
			Description:      cat.Description,
			ParentCategoryID: cat.ParentId,
			Rank:             cat.Rank,
			CategoryChildren: []StoreCategoryDTO{},
			Metadata:         meta,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Rank < out[j].Rank })
	return paginateSlice(out, limit, offset), len(out), nil
}

// StorefrontVariant returns one variant by id inside org's namespace.
func StorefrontVariant(ctx context.Context, org *organization.Organization, id string) (*StoreVariantDTO, bool, error) {
	if org == nil {
		return nil, false, fmt.Errorf("store: no organization")
	}
	id = strings.TrimSpace(id)
	db := datastore.NewNamespaced(org.Namespaced(ctx))
	_, fallbackCur, _ := loadStoreRegionsForOrg(ctx, org)

	v := variant.New(db)
	if err := v.GetById(id); err == nil && !v.Deleted {
		// Never expose variants belonging to hidden or deleted products.
		var optIDByName map[string]string
		var parent *product.Product
		if v.ProductId != "" {
			parent = product.New(db)
			if perr := parent.GetById(v.ProductId); perr != nil || parent.Deleted || parent.Hidden {
				return nil, false, nil
			}
			_, optIDByName = projectProductOptions(parent)
		}
		cur := string(v.Currency)
		if cur == "" {
			cur = fallbackCur
		}
		if cur == "" {
			cur = "eur"
		}
		_, tracked := stockOf(&lineitem.LineItem{Variant: v, Product: parent})
		return &StoreVariantDTO{
			ID:                v.Id(),
			Title:             v.Name,
			SKU:               v.SKU,
			InventoryQuantity: v.Inventory,
			ManageInventory:   tracked,
			Options:           projectVariantOptions(v, optIDByName),
			CalculatedPrice: &StoreCalculatedPrice{
				CalculatedAmount: majorAmount(v.Price, cur),
				OriginalAmount:   majorAmount(v.Price, cur),
				CurrencyCode:     cur,
				CalculatedPrice:  StoreCalculatedPriceDetail{PriceListType: "default"},
			},
		}, true, nil
	}
	return nil, false, nil
}

// StorefrontLocales derives the storefront locales from org's configured regions.
func StorefrontLocales(ctx context.Context, org *organization.Organization) ([]StoreLocaleDTO, error) {
	if org == nil {
		return nil, fmt.Errorf("store: no organization")
	}
	regions, _, _ := loadStoreRegionsForOrg(ctx, org)
	locales := make([]StoreLocaleDTO, 0, 2)
	seen := map[string]bool{}
	add := func(code, name string) {
		if !seen[code] {
			seen[code] = true
			locales = append(locales, StoreLocaleDTO{Code: code, Name: name})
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
	return locales, nil
}

// StorefrontPaymentProviders returns the enabled payment providers for org's storefront.
// Only merchant-owned credentials (never Hanzo's platform billing keys) enable a provider.
func StorefrontPaymentProviders(ctx context.Context, org *organization.Organization) ([]StorePaymentProviderDTO, error) {
	if org == nil {
		return nil, fmt.Errorf("store: no organization")
	}
	providers := make([]StorePaymentProviderDTO, 0, 2)
	// A way to pay is offered only where checkout can complete and the org has
	// its own keys: otherwise a shopper could be charged for an order that is
	// refused, or place one nobody pays for.
	if !payable(ctx, org) || resolveStripeKeysForSession(ctx, org).SecretKey == "" {
		return providers, nil
	}
	providers = append(providers, StorePaymentProviderDTO{ID: paymentProviderStripe, IsEnabled: true})
	return providers, nil
}

// StorefrontShippingOptions lists non-deleted shipping options for org in major units.
func StorefrontShippingOptions(ctx context.Context, org *organization.Organization) ([]StoreShippingOptionDTO, error) {
	if org == nil {
		return nil, fmt.Errorf("store: no organization")
	}
	db := datastore.NewNamespaced(org.Namespaced(ctx))
	_, fallbackCur, _ := loadStoreRegionsForOrg(ctx, org)
	rows := make([]*shippingoption.ShippingOption, 0)
	if _, err := shippingoption.Query(db).GetAll(&rows); err != nil {
		return nil, err
	}
	out := make([]StoreShippingOptionDTO, 0, len(rows))
	for _, so := range rows {
		if so == nil || so.Deleted {
			continue
		}
		out = append(out, StoreShippingOptionDTO{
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
	return out, nil
}
