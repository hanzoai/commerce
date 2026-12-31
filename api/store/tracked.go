package store

import (
	"errors"
	"fmt"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/inventory"
	"hanzo.ai/commerce/models/inventorylevel"
	"hanzo.ai/commerce/models/mixin"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/stockledger"
	"hanzo.ai/commerce/models/variant"
)

// Tracking is what TrackStock decided for the records that stated nothing.
type Tracking struct {
	// Counted are the skus marked as counted: something shows a count was set.
	Counted []string
	// Undecided are the skus at zero with nothing to show either way. They are
	// left as they were, with no limit, for the shop's owner to decide: a count
	// set to sell out, or a policy of made_to_order.
	Undecided []string
}

// TrackStock records once, for stock written before the fact was stored, which
// records are counted. A record that names a policy, or is already marked, is
// left alone. It was counted if it has stock, if checkouts held or sold from its
// ledger, or if an inventory level exists for its sku. Running it again changes
// nothing. With apply false it only reports what it would mark.
func TrackStock(db *datastore.Datastore, apply bool) (Tracking, error) {
	var out Tracking
	levelled := map[string]bool{}
	items := make([]*inventory.InventoryItem, 0)
	if _, err := db.Query("inventoryitem").GetAll(&items); err != nil {
		return out, err
	}
	for _, it := range items {
		it.Init(db)
		ok, err := inventorylevel.Query(db).Filter("InventoryItemId=", it.Id()).GetAll(&[]*inventorylevel.InventoryLevel{})
		if err != nil {
			return out, err
		}
		levelled[it.SKU] = levelled[it.SKU] || len(ok) > 0
	}

	// decide marks one stored record; read returns it with its sku and the fields
	// that decide.
	type record interface {
		Swap() (bool, error)
	}
	decide := func(read func() (record, string, *string, int, string, error)) error {
		for range mixin.Rounds() {
			r, sku, ledger, stock, policy, err := read()
			if err != nil {
				return err
			}
			l := stockledger.Decode(*ledger)
			if policy != "" || l.Managed {
				return nil
			}
			if stock <= 0 && len(l.Holds) == 0 && len(l.Sold) == 0 && !levelled[sku] {
				out.Undecided = append(out.Undecided, sku)
				return nil
			}
			if !apply {
				out.Counted = append(out.Counted, sku)
				return nil
			}
			*ledger = stockledger.Track(*ledger)
			ok, err := r.Swap()
			if err != nil {
				return err
			}
			if ok {
				out.Counted = append(out.Counted, sku)
				return nil
			}
		}
		return errStockContention
	}

	var failed []error
	variants := make([]*variant.Variant, 0)
	if _, err := db.Query("variant").GetAll(&variants); err != nil {
		return out, err
	}
	for _, row := range variants {
		if err := decide(func() (record, string, *string, int, string, error) {
			v := variant.New(db)
			err := v.GetById(row.Id_)
			return v, v.SKU, &v.StockLedger, v.Inventory, v.StockPolicy, err
		}); err != nil {
			failed = append(failed, fmt.Errorf("variant %s: %w", row.Id_, err))
		}
	}
	products := make([]*product.Product, 0)
	if _, err := db.Query("product").GetAll(&products); err != nil {
		return out, err
	}
	for _, row := range products {
		if err := decide(func() (record, string, *string, int, string, error) {
			p := product.New(db)
			err := p.GetById(row.Id_)
			// A product with variants sells through them and keeps no count.
			policy := p.StockPolicy
			if len(p.Variants) > 0 {
				policy = stockledger.MadeToOrder
			}
			return p, p.SKU, &p.StockLedger, p.Inventory, policy, err
		}); err != nil {
			failed = append(failed, fmt.Errorf("product %s: %w", row.Id_, err))
		}
	}
	if apply {
		InvalidateStoreCatalogCache("")
	}
	return out, errors.Join(failed...)
}
