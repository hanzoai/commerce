package hub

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

var errStockContended = errors.New("source: stock changed under too many writers")

type swapper interface{ Swap() (bool, error) }

// rewrite reads a record, changes it and writes it only while it is still the one
// read, so a hold a checkout takes meanwhile is never written over.
func rewrite(read func() (swapper, error)) error {
	for range mixin.Rounds() {
		record, err := read()
		if err != nil {
			return err
		}
		if ok, err := record.Swap(); err != nil || ok {
			return err
		}
	}
	return errStockContended
}

// count is one sku's new quantity: the number reported, else the first stock found
// moved by delta, which every other record of the sku then takes.
type count struct {
	sku      string
	delta    int
	absolute bool
	quantity int
	found    bool
}

func (c *count) next(current int) int {
	if c.absolute || c.found {
		return c.quantity
	}
	return max(current+c.delta, 0)
}

func (c *count) settle(quantity int) {
	if !c.found {
		c.quantity, c.found = quantity, true
	}
}

// applySKUDelta writes a stock report to every record kept under sku. A record
// that could not be read or written fails the report, and so does a sku nothing
// is kept under: a report that changed nothing must not look like one that did.
func (e *Engine) applySKUDelta(orgDB *datastore.Datastore, sku string, delta int, absolute bool, absQty int) (int, []*product.Product, error) {
	c := &count{sku: sku, delta: delta, absolute: absolute, quantity: absQty}
	var failed []error
	matched := 0

	items := make([]*inventory.InventoryItem, 0)
	if _, err := orgDB.Query("inventoryitem").Filter("SKU=", sku).GetAll(&items); err != nil {
		failed = append(failed, err)
	}
	for _, it := range items {
		it.Init(orgDB)
		levels := make([]*inventorylevel.InventoryLevel, 0)
		if _, err := orgDB.Query("inventorylevel").Filter("InventoryItemId=", it.Id()).GetAll(&levels); err != nil {
			failed = append(failed, err)
		}
		for _, row := range levels {
			matched++
			var quantity int
			err := rewrite(func() (swapper, error) {
				l := inventorylevel.New(orgDB)
				if err := l.GetById(row.Id_); err != nil {
					return nil, err
				}
				// The stored metadata holds the checkouts' holds.
				l.Metadata = l.Meta()
				if absolute {
					quantity = absQty
				} else {
					quantity = max(l.StockedQuantity+delta, 0)
				}
				l.StockedQuantity = quantity
				return l, nil
			})
			if err != nil {
				failed = append(failed, fmt.Errorf("inventory level %s: %w", row.Id_, err))
				continue
			}
			c.settle(quantity)
		}
	}

	vars := make([]*variant.Variant, 0)
	if _, err := orgDB.Query("variant").Filter("SKU=", sku).GetAll(&vars); err != nil {
		failed = append(failed, err)
	}
	for _, row := range vars {
		matched++
		var quantity int
		err := rewrite(func() (swapper, error) {
			v := variant.New(orgDB)
			if err := v.GetById(row.Id_); err != nil {
				return nil, err
			}
			quantity = c.next(v.Inventory)
			v.Inventory, v.StockLedger = quantity, stockledger.Track(v.StockLedger)
			return v, nil
		})
		if err != nil {
			failed = append(failed, fmt.Errorf("variant %s: %w", row.Id_, err))
			continue
		}
		c.settle(quantity)
	}

	prods := make([]*product.Product, 0)
	if _, err := orgDB.Query("product").GetAll(&prods); err != nil {
		failed = append(failed, err)
	}
	touched := make([]*product.Product, 0)
	for _, row := range prods {
		if row == nil || !sells(row, sku) {
			continue
		}
		matched++
		var written *product.Product
		var quantity int
		err := rewrite(func() (swapper, error) {
			p := product.New(orgDB)
			if err := p.GetById(row.Id_); err != nil {
				return nil, err
			}
			written, quantity = p, c.quantity
			if len(p.Variants) == 0 {
				quantity = c.next(p.Inventory)
				p.Inventory, p.StockLedger = quantity, stockledger.Track(p.StockLedger)
				return p, nil
			}
			total := 0
			for _, pv := range p.Variants {
				if pv == nil {
					continue
				}
				if pv.SKU == sku {
					quantity = c.next(pv.Inventory)
					pv.Inventory, pv.Available = quantity, quantity > 0
				}
				total += pv.Inventory
			}
			p.Inventory = total
			return p, nil
		})
		if err != nil {
			failed = append(failed, fmt.Errorf("product %s: %w", row.Id_, err))
			continue
		}
		c.settle(quantity)
		touched = append(touched, written)
	}

	if matched == 0 && len(failed) == 0 {
		return 0, nil, ErrUnknownSKU
	}
	return c.quantity, touched, errors.Join(failed...)
}

// sells reports whether a product keeps stock under sku, itself or in a variant.
func sells(p *product.Product, sku string) bool {
	if len(p.Variants) == 0 {
		return p.SKU == sku
	}
	for _, v := range p.Variants {
		if v != nil && v.SKU == sku {
			return true
		}
	}
	return false
}
