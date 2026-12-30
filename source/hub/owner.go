// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package hub

import (
	"context"
	"errors"
	"slices"
)

// One owner per field, for a store that sells on Shopify:
//
//   - Shopify owns orders, payments, refunds, tax, shipping and stock on hand.
//     Commerce records them and takes no payment of its own.
//   - Commerce owns the shopper's sign-in (Hanzo IAM) and whose order it is.
//   - Commerce may write products with prices, stock, fulfilment, refunds,
//     discounts and marketing consent, and each kind is off until the store's
//     Writes names it. An ingest_only store can name none.
//
// Allows is the one test every write passes.

// Write kinds a store can switch on.
const (
	WriteProducts   = "products"
	WritePrices     = "prices"
	WriteStock      = "stock"
	WriteFulfilment = "fulfilment"
	WriteRefunds    = "refunds"
	WriteDiscounts  = "discounts"
	WriteMarketing  = "marketing"
)

// WriteKinds is every kind a store can switch on.
var WriteKinds = []string{WriteProducts, WritePrices, WriteStock, WriteFulfilment, WriteRefunds, WriteDiscounts, WriteMarketing}

// OpPixel installs the web pixel.
const OpPixel = "pixel.install"

// ErrBadWrite refuses a write kind that does not exist.
var ErrBadWrite = errors.New("source: unknown write kind")

// writeNeeds is what a Shopify store must have switched on for each operation.
// One mutation carries a product and its prices, so it needs both.
var writeNeeds = map[string][]string{
	OpProductUpsert:     {WriteProducts, WritePrices},
	OpProductDelete:     {WriteProducts},
	OpCollectionUpsert:  {WriteProducts},
	OpInventorySet:      {WriteStock},
	OpFulfillmentCreate: {WriteFulfilment},
	OpRefundCreate:      {WriteRefunds},
	OpCouponUpsert:      {WriteDiscounts},
	OpCustomerConsent:   {WriteMarketing},
	OpCampaignActivity:  {WriteMarketing},
	OpPixel:             {WriteMarketing},
}

// Allows reports whether Hanzo may perform op on s.
func Allows(s *StoreSource, op string) bool {
	if !CanPublish(s) {
		return false
	}
	if s.Provider != ProviderShopify {
		return true
	}
	need, known := writeNeeds[op]
	if !known {
		return false
	}
	for _, kind := range need {
		if !slices.Contains(s.Writes, kind) {
			return false
		}
	}
	return true
}

// SellsOnShopify reports whether s is where orgs's shoppers pay. It stays true
// after Shopify uninstalls the app: checkout then stops, it does not move to a
// native payment. Only the merchant's own disconnect releases the store.
func SellsOnShopify(s *StoreSource) bool {
	return s != nil && s.Provider == ProviderShopify &&
		(s.SyncMode == SyncIngestOnly || s.SyncMode == SyncBidirectional) &&
		s.Status != StatusDisconnected && s.Status != StatusUnlinked
}

// ShopifySellers is the org's stores whose checkout is Shopify's. An error
// means the answer is unknown, and the caller takes no payment.
func ShopifySellers(ctx context.Context, orgID string) ([]*StoreSource, error) {
	sources, err := ListSources(ctx, orgID)
	if errors.Is(err, ErrBadOrg) {
		return nil, nil // a reserved org connects no store
	}
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(sources, func(s *StoreSource) bool { return !SellsOnShopify(s) }), nil
}
