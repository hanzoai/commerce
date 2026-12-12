// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package store

import (
	"errors"
	"fmt"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/lineitem"
	"hanzo.ai/commerce/models/mixin"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/stockledger"
	"hanzo.ai/commerce/models/variant"
)

var errStockContention = errors.New("stock changed under too many writers, try again")

// stockOf is the quantity left to sell of a resolved line and whether it is
// counted at all: a made-to-order line has no limit.
func stockOf(li *lineitem.LineItem) (limit int, managed bool) {
	switch {
	case li.Variant != nil:
		pol := li.Variant.StockPolicy
		if pol == "" && li.Product != nil {
			pol = li.Product.StockPolicy
		}
		return stockledger.Limit(li.Variant.StockLedger, li.Variant.Inventory, pol)
	case li.Product != nil:
		return stockledger.Limit(li.Product.StockLedger, li.Product.Inventory, li.Product.StockPolicy)
	}
	return 0, false
}

// checkStockForOrder validates qty against remaining stock plus any hold already
// owned by orderID so retrying an uncertain checkout for the last unit in stock
// does not fail with 409 out_of_stock against its own hold.
func checkStockForOrder(li *lineitem.LineItem, qty int, orderID string) error {
	limit, managed := stockOf(li)
	if !managed {
		return nil
	}
	if orderID != "" {
		var raw string
		if li.Variant != nil {
			raw = li.Variant.StockLedger
		} else if li.Product != nil {
			raw = li.Product.StockLedger
		}
		hid := holdID(orderID, *li)
		l := stockledger.Decode(raw)
		if h, ok := l.Holds[hid]; ok {
			limit += h.Qty
		} else {
			for _, s := range l.Sold {
				if s == hid {
					limit += qty
					break
				}
			}
		}
	}
	if qty > limit {
		return fmt.Errorf("only %d in stock", limit)
	}
	return nil
}

// swapLineStock applies f to the inventory and ledger of the entity a line sells
// (its variant, else its product) as one swap of that entity: it lands only while
// the entity is still the one read, so two workers cannot both take the last
// unit, and a hold is taken or returned with its count in a single write.
func swapLineStock(db *datastore.Datastore, li lineitem.LineItem, f func(raw string, inv int, policy string) (string, int, error)) error {
	for range mixin.Rounds() {
		if li.VariantId != "" {
			v := variant.New(db)
			if err := v.GetById(li.VariantId); err == nil && v.Key().Kind() == v.Kind() {
				pol := v.StockPolicy
				if pol == "" && li.Product != nil {
					pol = li.Product.StockPolicy
				}
				raw, inv, err := f(v.StockLedger, v.Inventory, pol)
				if err != nil {
					return err
				}
				if raw == v.StockLedger && inv == v.Inventory {
					return nil
				}
				v.StockLedger, v.Inventory = raw, inv
				ok, err := v.Swap()
				if err != nil {
					return err
				}
				if ok {
					InvalidateStoreCatalogCache("")
					return nil
				}
				continue
			}
		}
		p := product.New(db)
		if err := p.GetById(li.ProductId); err != nil || p.Key().Kind() != p.Kind() {
			return errors.New("stock: line sells nothing in this store")
		}
		raw, inv, err := f(p.StockLedger, p.Inventory, p.StockPolicy)
		if err != nil {
			return err
		}
		if raw == p.StockLedger && inv == p.Inventory {
			return nil
		}
		p.StockLedger, p.Inventory = raw, inv
		ok, err := p.Swap()
		if err != nil {
			return err
		}
		if ok {
			InvalidateStoreCatalogCache("")
			return nil
		}
	}
	return errStockContention
}

// holdLine holds qty of a line under id until expires (unix seconds). A made to
// order line holds nothing. The same id again changes nothing.
func holdLine(db *datastore.Datastore, li lineitem.LineItem, id string, qty int, now, expires int64) error {
	return swapLineStock(db, li, func(raw string, inv int, pol string) (string, int, error) {
		r, i, _, err := stockledger.Reserve(raw, inv, pol, id, qty, now, expires)
		return r, i, err
	})
}

// sellLine makes the hold under id a sale: the stock stays taken.
func sellLine(db *datastore.Datastore, li lineitem.LineItem, id string) error {
	return swapLineStock(db, li, func(raw string, inv int, _ string) (string, int, error) {
		return stockledger.Commit(raw, id), inv, nil
	})
}

// returnLine gives the hold under id back to stock.
func returnLine(db *datastore.Datastore, li lineitem.LineItem, id string) error {
	return swapLineStock(db, li, func(raw string, inv int, _ string) (string, int, error) {
		r, i := stockledger.Release(raw, inv, id)
		return r, i, nil
	})
}
