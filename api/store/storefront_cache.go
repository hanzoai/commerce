// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/collection"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/util/json/http"
)

const storeCatalogCacheTTL = 30 * time.Second

// StoreSearchItemDTO is one compact entry in the storefront catalog search index.
type StoreSearchItemDTO struct {
	ID       string   `json:"id"`
	Title    string   `json:"t"`
	Handle   string   `json:"h"`
	SKU      string   `json:"s,omitempty"`
	Price    float64  `json:"p"`
	Orig     float64  `json:"o,omitempty"`
	Currency string   `json:"c"`
	Thumb    string   `json:"img,omitempty"`
	CollID   string   `json:"cid,omitempty"`
	Coll     string   `json:"col,omitempty"`
	CatID    string   `json:"cat,omitempty"`
	CatH     string   `json:"ch,omitempty"`
	VarID    string   `json:"vid,omitempty"`
	Created  string   `json:"cr,omitempty"`
	Tags     []string `json:"tg,omitempty"`
}

type storeSearchItemDTO = StoreSearchItemDTO

type storeCatalogSnap struct {
	expiresAt      time.Time
	orgKey         string
	catalogVersion string
	regions        []StoreRegionDTO
	fallbackCur    string
	prods          []*product.Product
	varsByProd     map[string][]*variant.Variant
	prodColls      map[string][]string
	collSlugByID   map[string]string
	collTitleByID  map[string]string
	searchIndex    []StoreSearchItemDTO
}

var (
	storeCatalogMu    sync.RWMutex
	storeCatalogCache = map[string]*storeCatalogSnap{}
	storeCatalogGroup singleflight.Group
)

// InvalidateStoreCatalogCache clears the in-memory storefront snapshot for an org (or all orgs if empty).
func InvalidateStoreCatalogCache(orgKey string) {
	storeCatalogMu.Lock()
	defer storeCatalogMu.Unlock()
	if orgKey == "" {
		storeCatalogCache = map[string]*storeCatalogSnap{}
		return
	}
	delete(storeCatalogCache, orgKey)
}

// setStorefrontCacheHeaders enforces tenant-safe HTTP caching:
//   - Authenticated requests (Authorization header or session cookie) receive Cache-Control: no-store.
//   - Publishable-key storefront catalog reads receive private caching + Vary over all tenant/locale dimensions
//     so a shared CDN can never serve one tenant response to another tenant.
//   - Emits a strong ETag derived from org_id + catalog_version + host + query + currency + locale.
//
// Returns true if the client already has the current ETag (304 Not Modified written).
// StorefrontCatalogETag derives the strong ETag for a storefront catalog response
// from tenant identity, catalog version, and request dimensions.
func StorefrontCatalogETag(orgKey, catalogVersion, host, path, q, regionID, collectionID, categoryID, limit, offset, order, acceptLang string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(orgKey))
	_, _ = h.Write([]byte("|"))
	_, _ = h.Write([]byte(catalogVersion))
	_, _ = h.Write([]byte("|"))
	_, _ = h.Write([]byte(host))
	_, _ = h.Write([]byte("|"))
	_, _ = h.Write([]byte(path))
	_, _ = h.Write([]byte("|"))
	_, _ = h.Write([]byte(q))
	_, _ = h.Write([]byte("|"))
	_, _ = h.Write([]byte(regionID))
	_, _ = h.Write([]byte("|"))
	_, _ = h.Write([]byte(collectionID))
	_, _ = h.Write([]byte("|"))
	_, _ = h.Write([]byte(categoryID))
	_, _ = h.Write([]byte("|"))
	_, _ = h.Write([]byte(limit))
	_, _ = h.Write([]byte("|"))
	_, _ = h.Write([]byte(offset))
	_, _ = h.Write([]byte("|"))
	_, _ = h.Write([]byte(order))
	_, _ = h.Write([]byte("|"))
	_, _ = h.Write([]byte(acceptLang))
	return `"` + hex.EncodeToString(h.Sum(nil))[:24] + `"`
}

func setStorefrontCacheHeaders(c *zip.Ctx, snap *storeCatalogSnap, maxAgeSec int) bool {
	c.SetHeader("Vary", "Host, x-publishable-api-key, Authorization, Accept-Encoding, Accept-Language")

	hasAuth := strings.TrimSpace(c.Header("Cookie")) != "" ||
		(!middleware.IsPublicStorefront(c) && strings.TrimSpace(c.Header("Authorization")) != "")
	if hasAuth {
		c.SetHeader("Cache-Control", "no-store, private")
		c.SetHeader("CDN-Cache-Control", "no-store")
		return false
	}

	c.SetHeader("Cache-Control", fmt.Sprintf("private, max-age=%d, stale-while-revalidate=60", maxAgeSec))
	c.SetHeader("CDN-Cache-Control", "no-store")

	if snap != nil {
		etag := StorefrontCatalogETag(
			snap.orgKey, snap.catalogVersion,
			c.Header("Host"), c.Path(),
			c.Query("q"), c.Query("region_id"), c.Query("collection_id"), c.Query("category_id"),
			c.Query("limit"), c.Query("offset"), c.Query("order"),
			c.Header("Accept-Language"),
		)
		c.SetHeader("ETag", etag)
		c.SetHeader("X-Catalog-Version", snap.catalogVersion)
		if inm := strings.TrimSpace(c.Header("If-None-Match")); inm != "" && inm == etag {
			_ = c.Bytes(304, nil)
			return true
		}
	}
	return false
}

func getStoreCatalogSnap(c *zip.Ctx) (*storeCatalogSnap, error) {
	return getStoreCatalogSnapForOrg(c.Context(), middleware.GetOrganization(c))
}

func getStoreCatalogSnapForOrg(ctx context.Context, org *organization.Organization) (*storeCatalogSnap, error) {
	if org == nil {
		return nil, fmt.Errorf("store: no organization")
	}
	cacheKey := ""
	if org.Id() != "" {
		cacheKey = org.Id() + "|" + org.Name
	}

	now := time.Now()
	if cacheKey != "" {
		storeCatalogMu.RLock()
		snap, ok := storeCatalogCache[cacheKey]
		storeCatalogMu.RUnlock()
		if ok && now.Before(snap.expiresAt) {
			return snap, nil
		}

		// Coalesce concurrent cache misses per org via singleflight so a TTL
		// expiry under storefront traffic never triggers a stampede of
		// parallel full-catalog scans.
		v, err, _ := storeCatalogGroup.Do(cacheKey, func() (any, error) {
			storeCatalogMu.RLock()
			cached, ok := storeCatalogCache[cacheKey]
			storeCatalogMu.RUnlock()
			if ok && time.Now().Before(cached.expiresAt) {
				return cached, nil
			}
			// Detach individual caller cancellation while preserving tenant
			// namespace values and bounding the shared load.
			loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			return loadStoreCatalogSnap(loadCtx, org, cacheKey)
		})
		if err != nil {
			return nil, err
		}
		return v.(*storeCatalogSnap), nil
	}

	return loadStoreCatalogSnap(ctx, org, cacheKey)
}

func loadStoreCatalogSnap(ctx context.Context, org *organization.Organization, cacheKey string) (*storeCatalogSnap, error) {
	now := time.Now()
	db := datastore.NewNamespaced(org.Namespaced(ctx))
	regions, fallbackCur, _ := loadStoreRegionsForOrg(ctx, org)

	prods := make([]*product.Product, 0)
	if _, err := product.Query(db).GetAll(&prods); err != nil {
		return nil, err
	}

	allVars := make([]*variant.Variant, 0)
	_, _ = variant.Query(db).GetAll(&allVars)
	varsByProd := map[string][]*variant.Variant{}
	for _, v := range allVars {
		if v != nil && !v.Deleted && v.ProductId != "" {
			varsByProd[v.ProductId] = append(varsByProd[v.ProductId], v)
		}
	}

	colls := make([]*collection.Collection, 0)
	_, _ = collection.Query(db).GetAll(&colls)
	prodColls := map[string][]string{}
	collSlugByID := map[string]string{}
	collTitleByID := map[string]string{}
	for _, co := range colls {
		if co == nil || co.Deleted {
			continue
		}
		collSlugByID[co.Id()] = co.Slug
		collTitleByID[co.Id()] = co.Name
		for _, pid := range co.ProductIds {
			prodColls[pid] = append(prodColls[pid], co.Id())
		}
	}

	items := make([]storeSearchItemDTO, 0, len(prods))
	verHash := sha256.New()
	_, _ = verHash.Write([]byte(cacheKey))
	for _, p := range prods {
		if p == nil || p.Deleted || p.Hidden {
			continue
		}
		cid := ""
		catID := ""
		catH := ""
		if p.Metadata != nil {
			if s, ok := p.Metadata["collection_id"].(string); ok && s != "" {
				cid = s
			}
			if s, ok := p.Metadata["category_id"].(string); ok && s != "" {
				catID = s
			}
			if s, ok := p.Metadata["category_handle"].(string); ok && s != "" {
				catH = s
			}
		}
		if cid == "" && len(prodColls[p.Id()]) > 0 {
			cid = prodColls[p.Id()][0]
		}
		vs := varsByProd[p.Id()]
		if len(vs) == 0 && len(p.Variants) > 0 {
			vs = p.Variants
		}
		dto := projectProduct(p, vs, cid, fallbackCur)
		price := 0.0
		orig := 0.0
		cur := fallbackCur
		vid := ""
		sku := p.SKU
		if len(dto.Variants) > 0 {
			v0 := dto.Variants[0]
			vid = v0.ID
			if sku == "" {
				sku = v0.SKU
			}
			if v0.CalculatedPrice != nil {
				price = v0.CalculatedPrice.CalculatedAmount
				if v0.CalculatedPrice.OriginalAmount > price {
					orig = v0.CalculatedPrice.OriginalAmount
				}
				if v0.CalculatedPrice.CurrencyCode != "" {
					cur = v0.CalculatedPrice.CurrencyCode
				}
			}
		}
		if cur == "" {
			cur = "eur"
		}
		var tags []string
		for _, tg := range dto.Tags {
			if val := strings.TrimSpace(tg["value"]); val != "" {
				tags = append(tags, val)
			}
		}
		items = append(items, storeSearchItemDTO{
			ID:       dto.ID,
			Title:    dto.Title,
			Handle:   dto.Handle,
			SKU:      sku,
			Price:    price,
			Orig:     orig,
			Currency: cur,
			Thumb:    dto.Thumbnail,
			CollID:   cid,
			Coll:     collTitleByID[cid],
			CatID:    catID,
			CatH:     catH,
			VarID:    vid,
			Created:  dto.CreatedAt,
			Tags:     tags,
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Created > items[j].Created })
	for _, it := range items {
		_, _ = fmt.Fprintf(verHash, "|%s:%s:%.2f:%s", it.ID, it.Handle, it.Price, it.Created)
	}
	catVer := hex.EncodeToString(verHash.Sum(nil))[:16]

	snap := &storeCatalogSnap{
		expiresAt:      now.Add(storeCatalogCacheTTL),
		orgKey:         cacheKey,
		catalogVersion: catVer,
		regions:        regions,
		fallbackCur:    fallbackCur,
		prods:          prods,
		varsByProd:     varsByProd,
		prodColls:      prodColls,
		collSlugByID:   collSlugByID,
		collTitleByID:  collTitleByID,
		searchIndex:    items,
	}

	if cacheKey != "" && len(prods) > 0 {
		storeCatalogMu.Lock()
		storeCatalogCache[cacheKey] = snap
		storeCatalogMu.Unlock()
	}
	return snap, nil
}

func getStoreSearchIndex(c *zip.Ctx) error {
	snap, err := getStoreCatalogSnap(c)
	if err != nil {
		return http.Fail(c, 500, "Failed to build search index", err)
	}
	if setStorefrontCacheHeaders(c, snap, 60) {
		return nil
	}
	return http.Render(c, 200, map[string]any{
		"version": snap.catalogVersion,
		"count":   len(snap.searchIndex),
		"items":   snap.searchIndex,
	})
}
