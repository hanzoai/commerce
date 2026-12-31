package hub_test

import (
	"context"
	"errors"
	"testing"

	"hanzo.ai/commerce/models/inventory"
	"hanzo.ai/commerce/models/inventorylevel"
	"hanzo.ai/commerce/models/stockledger"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/source/hub"
	. "hanzo.ai/commerce/types"
	"hanzo.ai/commerce/util/test/ae"
)

func TestAStockReportKeepsAHoldAndReportsAnUnknownSKU(t *testing.T) {
	ae.NewContext()
	ctx := context.Background()
	const org = "stock-report"
	db, err := hub.OrgDB(ctx, org)
	if err != nil {
		t.Fatal(err)
	}
	it := inventory.New(db)
	it.SKU = "HELD-1"
	if err := it.Create(); err != nil {
		t.Fatal(err)
	}
	l := inventorylevel.New(db)
	l.InventoryItemId, l.LocationId, l.StockedQuantity, l.ReservedQuantity = it.Id(), "loc", 9, 2
	l.Metadata = Map{"holds": map[string]any{"order-1": 2}}
	if err := l.Create(); err != nil {
		t.Fatal(err)
	}

	e := hub.NewEngine()
	for range 2 { // A redelivered report changes nothing more.
		if n, err := e.SetSKUInventory(ctx, org, "", "HELD-1", 7); err != nil || n != 7 {
			t.Fatalf("set: %d %v", n, err)
		}
	}
	got := inventorylevel.New(db)
	if err := got.GetById(l.Id()); err != nil {
		t.Fatal(err)
	}
	holds, _ := got.Meta()["holds"].(map[string]any)
	if got.StockedQuantity != 7 || got.ReservedQuantity != 2 || len(holds) != 1 {
		t.Fatalf("level: stocked %d reserved %d holds %v", got.StockedQuantity, got.ReservedQuantity, got.Meta())
	}

	if _, err := e.SetSKUInventory(ctx, org, "", "NO-SUCH", 7); !errors.Is(err, hub.ErrUnknownSKU) {
		t.Fatalf("unknown sku: %v", err)
	}
}

func TestAHandMadeVariantSetToZeroSellsOut(t *testing.T) {
	ae.NewContext()
	ctx := context.Background()
	const org = "stock-hand"
	db, err := hub.OrgDB(ctx, org)
	if err != nil {
		t.Fatal(err)
	}
	v := variant.New(db)
	v.ProductId, v.SKU, v.Name, v.Inventory = "p", "HAND-1", "Hand", 5
	if err := v.Create(); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.NewEngine().SetSKUInventory(ctx, org, "", "HAND-1", 0); err != nil {
		t.Fatal(err)
	}
	got := variant.New(db)
	if err := got.GetById(v.Id()); err != nil {
		t.Fatal(err)
	}
	if limit, counted := stockledger.Limit(got.StockLedger, got.Inventory, got.StockPolicy); !counted || limit != 0 {
		t.Fatalf("limit %d, counted %v", limit, counted)
	}
}
