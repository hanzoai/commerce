package stockledger

import "testing"

func TestReserveIsIdempotentAndBounded(t *testing.T) {
	raw, inv, held, err := Reserve("", 3, "", "h1", 2, 100, 200)
	if err != nil || !held || inv != 1 {
		t.Fatalf("first: inv=%d held=%v err=%v", inv, held, err)
	}
	raw, inv, _, err = Reserve(raw, inv, "", "h1", 2, 100, 200)
	if err != nil || inv != 1 {
		t.Fatalf("retry took stock again: inv=%d err=%v", inv, err)
	}
	if _, _, _, err = Reserve(raw, inv, "", "h2", 2, 100, 200); err != ErrInsufficient {
		t.Fatalf("over-hold: %v", err)
	}
}

func TestSoldOutStaysManaged(t *testing.T) {
	raw, inv, _, _ := Reserve("", 1, "", "h1", 1, 100, 200)
	if lim, managed := Limit(raw, inv, ""); !managed || lim != 0 {
		t.Fatalf("sold out must stay managed at 0, got %d %v", lim, managed)
	}
	if _, _, _, err := Reserve(raw, inv, "", "h2", 1, 100, 200); err != ErrInsufficient {
		t.Fatalf("sold-out reserve: %v", err)
	}
}

func TestUnmanagedTakesNoHold(t *testing.T) {
	_, inv, held, err := Reserve("", 0, "", "h1", 5, 100, 200)
	if err != nil || held || inv != 0 {
		t.Fatalf("made-to-order: inv=%d held=%v err=%v", inv, held, err)
	}
}

func TestExpiredHoldsReturnToStock(t *testing.T) {
	raw, inv, _, _ := Reserve("", 2, "", "h1", 2, 100, 150)
	_, inv, held, err := Reserve(raw, inv, "", "h2", 2, 151, 300)
	if err != nil || !held || inv != 0 {
		t.Fatalf("expired hold not reclaimed: inv=%d err=%v", inv, err)
	}
}

func TestCommitKeepsStockTakenReleaseGivesItBack(t *testing.T) {
	raw, inv, _, _ := Reserve("", 4, "", "h1", 3, 100, 200)
	if got := Commit(raw, "h1"); Held(got, "h1") || inv != 1 {
		t.Fatalf("commit: held=%v inv=%d", Held(got, "h1"), inv)
	}
	raw2, inv2 := Release(raw, inv, "h1")
	if inv2 != 4 || Held(raw2, "h1") {
		t.Fatalf("release: inv=%d", inv2)
	}
	if _, inv3 := Release(raw2, inv2, "h1"); inv3 != 4 {
		t.Fatalf("second release returned stock again: %d", inv3)
	}
}

func TestAHoldAfterTheSaleTakesNothing(t *testing.T) {
	raw, inv, _, _ := Reserve("", 3, "", "h1", 1, 100, 200)
	raw = Commit(raw, "h1")
	raw, inv2, held, err := Reserve(raw, inv, "", "h1", 1, 101, 300)
	if err != nil || !held || inv2 != inv || Held(raw, "h1") {
		t.Fatalf("a late hold took stock again: inv %d -> %d held=%v err=%v", inv, inv2, Held(raw, "h1"), err)
	}
}

func TestPolicy_FiniteSellsOutAndMadeToOrderNeverDoes(t *testing.T) {
	// Finite at zero is sold out, never inferred as made to order.
	if lim, managed := Limit("", 0, Finite); !managed || lim != 0 {
		t.Fatalf("finite at zero: %d %v", lim, managed)
	}
	if _, _, _, err := Reserve("", 0, Finite, "h1", 1, 100, 200); err != ErrInsufficient {
		t.Fatalf("finite at zero was sold: %v", err)
	}
	// Made to order has no limit and holds nothing, even with stock on the shelf.
	if _, managed := Limit("", 5, MadeToOrder); managed {
		t.Fatal("made to order counted")
	}
	raw, inv, held, err := Reserve("", 5, MadeToOrder, "h1", 50, 100, 200)
	if err != nil || held || raw != "" || inv != 5 {
		t.Fatalf("made to order: %q %d %v %v", raw, inv, held, err)
	}
	// Unstated keeps the inferred behaviour.
	if _, managed := Limit("", 0, ""); managed {
		t.Fatal("unstated and empty was counted")
	}
}
