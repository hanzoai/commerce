package store

import (
	"slices"
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/lineitem"
	"hanzo.ai/commerce/models/stockledger"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/util/test/ae"
)

// A variant made by hand, set to 5 and then to 0, is sold out: an add is refused.
func TestAHandMadeCountIsStoredAndOldStockIsTrackedOnce(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	db := datastore.New(ctx)

	v := variant.New(db)
	v.ProductId, v.SKU, v.Name, v.Inventory = "p", "HAND-5", "Hand", 5
	if err := v.Create(); err != nil {
		t.Fatal(err)
	}
	stored := func(id string) *variant.Variant {
		t.Helper()
		got := variant.New(db)
		if err := got.GetById(id); err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := stored(v.Id())
	got.Inventory = 0
	if err := got.Update(); err != nil {
		t.Fatal(err)
	}
	li := &lineitem.LineItem{Variant: stored(v.Id())}
	if err := checkStockForOrder(li, 1, ""); err == nil {
		t.Fatal("an add of a variant counted down to zero was not refused")
	}

	// A full replacement keeps the fact, and stating zero states a count.
	put := variant.New(db)
	if err := put.SetKey(stored(v.Id()).Key()); err != nil {
		t.Fatal(err)
	}
	if err := put.Replaces(); err != nil {
		t.Fatal(err)
	}
	zero := variant.New(db)
	zero.Stated([]byte(`{"inventory":0}`), 0, false)
	for name, raw := range map[string]string{"replaced": put.StockLedger, "stated zero": zero.StockLedger} {
		if _, counted := stockledger.Limit(raw, 0, ""); !counted {
			t.Errorf("%s: not counted", name)
		}
	}

	// Records from before the fact was stored.
	old := func(sku string, sold int) *variant.Variant {
		o := variant.New(db)
		o.ProductId, o.SKU, o.Name = "p", sku, sku
		if err := o.Create(); err != nil {
			t.Fatal(err)
		}
		if sold > 0 {
			o.StockLedger = `{"s":["order-1"]}`
			if err := o.Put(); err != nil {
				t.Fatal(err)
			}
		}
		return o
	}
	old("OLD-SOLD", 1)
	old("OLD-NONE", 0)
	dry, err := TrackStock(db, false)
	if err != nil || !slices.Equal(dry.Counted, []string{"OLD-SOLD"}) {
		t.Fatalf("dry run: %+v %v", dry, err)
	}
	first, err := TrackStock(db, true)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(first.Counted, []string{"OLD-SOLD"}) || !slices.Equal(first.Undecided, []string{"OLD-NONE"}) {
		t.Fatalf("first run changed by the dry run: %+v", first)
	}
	again, err := TrackStock(db, true)
	if err != nil || len(again.Counted) != 0 {
		t.Fatalf("second run: %+v %v", again, err)
	}
}
