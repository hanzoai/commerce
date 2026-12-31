// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package shopify

import (
	"context"
	"net/http"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/payment"
	"hanzo.ai/commerce/source/hub"
)

// Overview is what the embedded app shows of the shop it is framed by: counts
// and totals of that shop's own source, and nothing that names a person.
type Overview struct {
	Shop      string     `json:"shop"`
	Connected bool       `json:"connected"`
	Mode      string     `json:"mode,omitempty"`
	Writes    []string   `json:"writes"`
	SyncedAt  *time.Time `json:"syncedAt,omitempty"`
	Backfill  string     `json:"backfill,omitempty"`
	Products  int        `json:"products"`
	Customers int        `json:"customers"`
	Sales     Sales      `json:"sales"`
	Pixel     bool       `json:"pixel"`
}

// Sales are the paid, non-test orders commerce holds for the shop.
type Sales struct {
	Orders int `json:"orders"`
	// FromStorefront are those that began as a cart of a Hanzo storefront.
	FromStorefront int `json:"fromStorefront"`
	// Net is what was paid less what was refunded, in minor units, by currency.
	Net map[string]int64 `json:"net"`
	// Days are orders by the day, in UTC, the shop took them.
	Days map[string]int `json:"days"`
}

func (s *Service) handleOverview(c *zip.Ctx) error {
	claims, _, err := s.verifyAppSession(c)
	if err != nil {
		return refuseSession(c, err)
	}
	if src, err := hub.LookupByShop(c.Context(), hub.ProviderShopify, claims.Shop); err == nil && src.Status == hub.StatusActive {
		if may, err := s.may(c.Context(), claims, src); err != nil || !may {
			return forbidden(c)
		}
	}
	out, err := s.overview(c.Context(), claims.Shop)
	if err != nil {
		return c.JSON(http.StatusServiceUnavailable, map[string]any{"message": "Could not read this store."})
	}
	return c.JSON(http.StatusOK, out)
}

func (s *Service) overview(ctx context.Context, shop string) (Overview, error) {
	out := Overview{Shop: shop, Writes: []string{}, Sales: Sales{Net: map[string]int64{}, Days: map[string]int{}}}
	src, err := hub.LookupByShop(ctx, hub.ProviderShopify, shop)
	if err != nil || src == nil || src.OrgId == "" || src.Status != hub.StatusActive {
		return out, nil // not connected is an answer
	}
	out.Connected, out.Mode, out.Backfill, out.Pixel = true, src.SyncMode, src.LastBackfillStatus, src.PixelExternalId != ""
	out.Writes = append(out.Writes, src.Writes...)
	out.Products, out.Customers = src.ProductsRead, src.CustomersRead
	if !src.LastSyncedAt.IsZero() {
		out.SyncedAt = &src.LastSyncedAt
	}
	db, err := hub.OrgDB(ctx, src.OrgId)
	if err != nil {
		return out, err
	}
	rows := []*order.Order{}
	if _, err := order.Query(db).Filter("StoreId=", src.SourceId).GetAll(&rows); err != nil {
		return out, err
	}
	for _, o := range rows {
		if o.Test || (o.PaymentStatus != payment.Paid && o.PaymentStatus != payment.Refunded) {
			continue
		}
		out.Sales.Orders++
		if at, ok := o.Metadata[hub.OrderTakenAt].(string); ok && len(at) >= len("2006-01-02") {
			out.Sales.Days[at[:len("2006-01-02")]]++
		}
		if o.CartId != "" {
			out.Sales.FromStorefront++
		}
		out.Sales.Net[string(o.Currency)] += int64(o.Total - o.Refunded)
	}
	return out, nil
}
