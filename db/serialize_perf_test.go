package db

import (
	"testing"
	"time"
)

type PerfEmbedded struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"createdAt"`
}

type PerfNested struct {
	Code_  string `json:"code"`
	Amount int64  `json:"amount"`
}

type PerfEntity struct {
	PerfEmbedded
	Name        string        `json:"name"`
	RuntimeOnly string        `datastore:"-" json:"runtimeOnly"`
	Meta        PerfNested    `json:"meta"`
	Items       []PerfNested  `json:"items"`
	PtrItems    []*PerfNested `json:"ptrItems"`
}

func TestSerializeCacheParity(t *testing.T) {
	now := time.Date(2026, 12, 10, 19, 30, 0, 0, time.UTC)
	src := &PerfEntity{
		PerfEmbedded: PerfEmbedded{ID: "org-1", CreatedAt: now},
		Name:         "hanzo",
		RuntimeOnly:  "skip-me",
		Meta:         PerfNested{Code_: "USD", Amount: 4200},
		Items:        []PerfNested{{Code_: "ETH", Amount: 100}},
		PtrItems:     []*PerfNested{{Code_: "USDC", Amount: 250}},
	}

	raw, err := marshalForDB(src)
	if err != nil {
		t.Fatalf("marshalForDB: %v", err)
	}

	var dst PerfEntity
	if err := unmarshalForDB(raw, &dst); err != nil {
		t.Fatalf("unmarshalForDB: %v", err)
	}
	if dst.ID != src.ID || !dst.CreatedAt.Equal(now) || dst.Name != "hanzo" {
		t.Fatalf("basic fields mismatch: got %+v", dst)
	}
	if dst.RuntimeOnly != "" {
		t.Fatalf("datastore:\"-\" field should not be marshaled, got %q", dst.RuntimeOnly)
	}
	if dst.Meta.Code_ != "USD" || dst.Meta.Amount != 4200 {
		t.Fatalf("nested struct mismatch: got %+v", dst.Meta)
	}
	if len(dst.Items) != 1 || dst.Items[0].Code_ != "ETH" || len(dst.PtrItems) != 1 || dst.PtrItems[0].Amount != 250 {
		t.Fatalf("slice fields mismatch: items=%+v ptrItems=%+v", dst.Items, dst.PtrItems)
	}

	// Legacy JSON-tag fallback for datastore:"-" and mismatched json tags.
	legacy := []byte(`{"id":"org-2","name":"lux","runtimeOnly":"from-legacy","meta":{"code":"BTC","amount":7}}`)
	var legacyDst PerfEntity
	if err := unmarshalForDB(legacy, &legacyDst); err != nil {
		t.Fatalf("unmarshalForDB legacy: %v", err)
	}
	if legacyDst.RuntimeOnly != "from-legacy" || legacyDst.Meta.Code_ != "BTC" {
		t.Fatalf("legacy fallback mismatch: got %+v", legacyDst)
	}
}

func BenchmarkUnmarshalForDB(b *testing.B) {
	now := time.Date(2026, 12, 10, 19, 30, 0, 0, time.UTC)
	src := &PerfEntity{
		PerfEmbedded: PerfEmbedded{ID: "org-1", CreatedAt: now},
		Name:         "hanzo",
		Meta:         PerfNested{Code_: "USD", Amount: 4200},
		Items:        []PerfNested{{Code_: "ETH", Amount: 100}, {Code_: "SOL", Amount: 200}},
		PtrItems:     []*PerfNested{{Code_: "USDC", Amount: 250}},
	}
	raw, err := marshalForDB(src)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var dst PerfEntity
		if err := unmarshalForDB(raw, &dst); err != nil {
			b.Fatal(err)
		}
	}
}
