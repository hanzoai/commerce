package mixin_test

import (
	"encoding/json"
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/util/test/ae"
)

// A record read by a query, wired to the store and written back is the record
// that was there: Init must not lay a model's defaults over stored values.
func TestAQueriedRecordWrittenBackIsUnchanged(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()
	db := datastore.New(ctx)
	stored := func(v any) string {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		delete(m, "updatedAt")
		raw, _ = json.Marshal(m)
		return string(raw)
	}

	v := variant.New(db)
	v.ProductId, v.SKU, v.Name, v.Price, v.Currency = "p1", "SKU-1", "Gloss", 4000, "eur"
	v.Inventory, v.StockPolicy, v.Available, v.Sold = 9, "finite", true, 3
	v.Options = []variant.Option{{Name: "Finish", Value: "Gloss"}}
	v.Image.Url = "https://example.com/a.png"
	if err := v.Create(); err != nil {
		t.Fatal(err)
	}
	p := product.New(db)
	p.Name, p.Slug, p.SKU, p.Price, p.Currency = "Bonnet", "bonnet", "SKU-1", 4000, "eur"
	p.Options = []*product.Option{{Name: "Finish", Values: []string{"Gloss"}}}
	p.Variants = []*variant.Variant{v}
	p.Taxable = false
	if err := p.Create(); err != nil {
		t.Fatal(err)
	}

	read := func() (*variant.Variant, *product.Product) {
		t.Helper()
		gv, gp := variant.New(db), product.New(db)
		if err := gv.GetById(v.Id()); err != nil {
			t.Fatal(err)
		}
		if err := gp.GetById(p.Id()); err != nil {
			t.Fatal(err)
		}
		return gv, gp
	}
	wantV, wantP := read()

	vs, ps := []*variant.Variant{}, []*product.Product{}
	if _, err := variant.Query(db).Filter("SKU=", "SKU-1").GetAll(&vs); err != nil || len(vs) != 1 {
		t.Fatalf("query variants: %d %v", len(vs), err)
	}
	if _, err := product.Query(db).Filter("SKU=", "SKU-1").GetAll(&ps); err != nil || len(ps) != 1 {
		t.Fatalf("query products: %d %v", len(ps), err)
	}
	for _, row := range vs {
		row.Init(db)
		if err := row.SetKey(row.Id_); err != nil {
			t.Fatal(err)
		}
		if err := row.Put(); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range ps {
		row.Init(db)
		if err := row.SetKey(row.Id_); err != nil {
			t.Fatal(err)
		}
		if err := row.Put(); err != nil {
			t.Fatal(err)
		}
	}

	gotV, gotP := read()
	if a, b := stored(wantV), stored(gotV); a != b {
		t.Errorf("variant changed:\n was %s\n now %s", a, b)
	}
	if a, b := stored(wantP), stored(gotP); a != b {
		t.Errorf("product changed:\n was %s\n now %s", a, b)
	}
}
