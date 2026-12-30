// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package hub

import (
	"context"
	"errors"
	"net"
	"net/url"
	"slices"

	"hanzo.ai/outbound"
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
	WriteConsent    = "consent"
)

// WriteKinds is every kind a store can switch on.
var WriteKinds = []string{WriteProducts, WritePrices, WriteStock, WriteFulfilment, WriteRefunds, WriteDiscounts, WriteMarketing, WriteConsent}

// OpPixel installs the web pixel.
const OpPixel = "pixel.install"

// ErrBadWrite refuses a write kind that does not exist.
var ErrBadWrite = errors.New("source: unknown write kind")

// writeNeeds is what a Shopify store must have switched on for each operation.
// A product write needs either kind: the driver sends only what is switched on,
// and creating a product needs both.
var writeNeeds = map[string][]string{
	OpProductUpsert:     {WriteProducts, WritePrices},
	OpProductDelete:     {WriteProducts},
	OpCollectionUpsert:  {WriteProducts},
	OpInventorySet:      {WriteStock},
	OpFulfillmentCreate: {WriteFulfilment},
	OpRefundCreate:      {WriteRefunds},
	OpCouponUpsert:      {WriteDiscounts},
	OpCampaignActivity:  {WriteMarketing},
	OpCustomerConsent:   {WriteConsent},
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
	has := func(kind string) bool { return slices.Contains(s.Writes, kind) }
	if op == OpProductUpsert {
		return slices.ContainsFunc(need, has)
	}
	return !slices.ContainsFunc(need, func(k string) bool { return !has(k) })
}

// SellsOnShopify reports whether s is where the org's shoppers pay. It stays
// true through an uninstall and a disconnect: checkout then stops. Only staff
// choosing another way to pay (ReleaseCheckout) ends it.
func SellsOnShopify(s *StoreSource) bool {
	return s != nil && s.Provider == ProviderShopify && s.Sold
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

// Reason is what a tenant is told about a failed delivery. A failure to reach
// an address names what that address resolved to, which would map this
// network for whoever chose it, so only the server's log keeps it.
func Reason(err error) string {
	var op *net.OpError
	var dns *net.DNSError
	var at *url.Error
	if errors.Is(err, outbound.ErrRefused) || errors.As(err, &op) || errors.As(err, &dns) || errors.As(err, &at) {
		return "the store's address could not be reached"
	}
	return err.Error()
}
