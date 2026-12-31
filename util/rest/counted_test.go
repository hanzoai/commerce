package rest

import (
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/stockledger"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/util/json"
	"hanzo.ai/commerce/util/test/ae"
)

// Read an item, change something, save it back: only a changed count states one.
func TestSavingWhatWasReadStatesNoCount(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	db := datastore.New(ctx)

	v := variant.New(db)
	v.ProductId, v.SKU, v.Name = "p", "MADE-1", "Made to hand"
	if err := v.Create(); err != nil {
		t.Fatal(err)
	}
	load := func() *variant.Variant {
		got := variant.New(db)
		if err := got.GetById(v.Id()); err != nil {
			t.Fatal(err)
		}
		return got
	}
	save := func(change func(map[string]any), whole bool) (limit int, counted bool) {
		t.Helper()
		body := map[string]any{}
		if err := json.DecodeBytes(json.EncodeBytes(shown(load())), &body); err != nil {
			t.Fatal(err)
		}
		change(body)
		target := load()
		if !whole {
			// A full replacement starts from an empty record.
			target = variant.New(db)
			if err := target.SetKey(load().Key()); err != nil {
				t.Fatal(err)
			}
			if err := target.Replaces(); err != nil {
				t.Fatal(err)
			}
		}
		if err := decode(json.EncodeBytes(body), target); err != nil {
			t.Fatal(err)
		}
		if err := target.Update(); err != nil {
			t.Fatal(err)
		}
		got := load()
		return stockledger.Limit(got.StockLedger, got.Inventory, got.StockPolicy)
	}
	count := func(n int) func(map[string]any) { return func(b map[string]any) { b["inventory"] = n } }
	rename := func(b map[string]any) { b["name"] = "Renamed" }

	for _, whole := range []bool{true, false} {
		if _, counted := save(rename, whole); counted {
			t.Fatalf("whole=%v: renaming an item with no count counted it", whole)
		}
	}
	if limit, counted := save(count(0), true); !counted || limit != 0 {
		t.Fatalf("set to 0: limit %d, counted %v", limit, counted)
	}
	save(count(5), false)
	if limit, _ := save(rename, false); limit != 5 {
		t.Fatalf("renaming lost the count: %d", limit)
	}
	if limit, counted := save(count(0), false); !counted || limit != 0 {
		t.Fatalf("5 then 0: limit %d, counted %v", limit, counted)
	}
}

// A sold-out part the shop counts is read with its zero.
func TestASoldOutFinitePartIsReadWithItsCount(t *testing.T) {
	v := &variant.Variant{StockPolicy: stockledger.Finite}
	out := map[string]any{}
	if err := json.DecodeBytes(json.EncodeBytes(shown(v)), &out); err != nil {
		t.Fatal(err)
	}
	if n, ok := out["inventory"]; !ok || n != float64(0) {
		t.Fatalf("inventory %v, present %v", n, ok)
	}
}
