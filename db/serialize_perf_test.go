package db

import (
	"encoding/json"
	"strings"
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

type EdgeBase struct {
	Shadow string `json:"shadow"`
	BaseID string `json:"baseId"`
}

type edgeEntity struct {
	EdgeBase
	Shadow    string            `json:"shadow"`
	Secret    []byte            `json:"secret,omitempty"`
	Tags      []string          `json:"tags,omitempty"`
	NilTags   []string          `json:"nilTags,omitempty"`
	Counts    map[string]int64  `json:"counts,omitempty"`
	Labels    map[string]string `json:"labels,omitempty"`
	FloatVal  float64           `json:"floatVal"`
	UintVal   uint64            `json:"uintVal"`
	OptInt    *int              `json:"optInt,omitempty"`
	OptTime   *time.Time        `json:"optTime,omitempty"`
	Escaped   string            `json:"escaped"`
	OmitAlias string            `json:"omitAlias,omitempty"`
}

func TestSerializeEdgeCases(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 34, 56, 789000000, time.UTC)
	n := 42
	src := &edgeEntity{
		EdgeBase: EdgeBase{Shadow: "base", BaseID: "b-1"},
		Shadow:   "outer",
		Secret:   []byte{0x01, 0x02, 0xde, 0xad, 0xbe, 0xef},
		Tags:     []string{"a", "b\"c", "d\\e"},
		NilTags:  nil,
		Counts:   map[string]int64{"big": 9007199254740993, "neg": -7},
		Labels:   map[string]string{"k": "v<1>&2"},
		FloatVal: 123.456,
		UintVal:  1<<63 + 5,
		OptInt:   &n,
		OptTime:  &now,
		Escaped:  "line1\n\"quoted\" & <html>",
	}

	// marshalForDB round-trip
	raw, err := marshalForDB(src)
	if err != nil {
		t.Fatalf("marshalForDB: %v", err)
	}
	var dst edgeEntity
	if err := unmarshalForDB(raw, &dst); err != nil {
		t.Fatalf("unmarshalForDB: %v", err)
	}
	if dst.Shadow != "outer" || dst.BaseID != "b-1" ||
		string(dst.Secret) != string(src.Secret) ||
		len(dst.Tags) != 3 || dst.Tags[1] != "b\"c" || dst.Tags[2] != "d\\e" ||
		dst.NilTags != nil ||
		dst.Counts["big"] != 9007199254740993 || dst.Counts["neg"] != -7 ||
		dst.Labels["k"] != "v<1>&2" ||
		dst.FloatVal != 123.456 || dst.UintVal != 1<<63+5 ||
		dst.OptInt == nil || *dst.OptInt != 42 ||
		dst.OptTime == nil || !dst.OptTime.Equal(now) ||
		dst.Escaped != src.Escaped {
		t.Fatalf("marshalForDB round-trip mismatch:\ngot:  %+v\nwant: %+v\nraw:  %s", dst, *src, raw)
	}

	// encodeRow round-trip + json.Unmarshal parity
	pgRaw, err := encodeRow(src)
	if err != nil {
		t.Fatalf("encodeRow: %v", err)
	}
	var pgDst edgeEntity
	if err := unmarshalForDB(pgRaw, &pgDst); err != nil {
		t.Fatalf("unmarshalForDB(encodeRow): %v", err)
	}
	if pgDst.Shadow != "outer" || pgDst.Counts["big"] != 9007199254740993 || pgDst.Escaped != src.Escaped {
		t.Fatalf("encodeRow round-trip mismatch: %+v", pgDst)
	}
	var stdDst edgeEntity
	if err := json.Unmarshal(pgRaw, &stdDst); err != nil {
		t.Fatalf("json.Unmarshal(encodeRow): %v", err)
	}
	if stdDst.Shadow != "outer" || stdDst.Escaped != src.Escaped || string(stdDst.Secret) != string(src.Secret) {
		t.Fatalf("json.Unmarshal parity mismatch: %+v", stdDst)
	}

	// Escaped key in JSON input + primary precedence when jsonTag precedes camelName.
	escapedJSON := []byte(`{"code":"OLD","code_":"NEW","escaped":"ok\n\t\"x\"","big":9007199254740993}`)
	var r row
	if err := unmarshalForDB(escapedJSON, &r); err != nil {
		t.Fatalf("unmarshalForDB precedence: %v", err)
	}
	if r.Code_ != "NEW" || r.Big != 9007199254740993 {
		t.Fatalf("primary precedence failed: got %+v", r)
	}

	// Reverse order: camelName before jsonTag must still keep camelName.
	revJSON := []byte(`{"code_":"NEW","code":"OLD"}`)
	var r2 row
	if err := unmarshalForDB(revJSON, &r2); err != nil {
		t.Fatalf("unmarshalForDB reverse precedence: %v", err)
	}
	if r2.Code_ != "NEW" {
		t.Fatalf("reverse primary precedence failed: got %+v", r2)
	}
}

func TestValidFieldPathParity(t *testing.T) {
	valid := []string{"Email", "__key__", "Account.TransactionHash", "a", "_a1.b_2.C3", strings.Repeat("a", 128)}
	invalid := []string{"", "1abc", ".abc", "abc.", "a..b", "a'b", "a b", "a-b", "a$.b", strings.Repeat("a", 129)}
	for _, s := range valid {
		if !validFieldPath(s) {
			t.Errorf("validFieldPath(%q) = false, want true", s)
		}
	}
	for _, s := range invalid {
		if validFieldPath(s) {
			t.Errorf("validFieldPath(%q) = true, want false", s)
		}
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

func BenchmarkMarshalForDB(b *testing.B) {
	now := time.Date(2026, 12, 10, 19, 30, 0, 0, time.UTC)
	src := &PerfEntity{
		PerfEmbedded: PerfEmbedded{ID: "org-1", CreatedAt: now},
		Name:         "hanzo",
		Meta:         PerfNested{Code_: "USD", Amount: 4200},
		Items:        []PerfNested{{Code_: "ETH", Amount: 100}, {Code_: "SOL", Amount: 200}},
		PtrItems:     []*PerfNested{{Code_: "USDC", Amount: 250}},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := marshalForDB(src); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEncodeRow(b *testing.B) {
	in := sample()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := encodeRow(&in); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkUnmarshalForDB_Row(b *testing.B) {
	in := sample()
	raw, err := encodeRow(&in)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var dst row
		if err := unmarshalForDB(raw, &dst); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSQLiteQueryBuild(b *testing.B) {
	root := &sqliteKey{kind: "synckey", intID: 1, namespace: "hanzo"}
	base := &sqliteQuery{kind: "transaction", ns: "hanzo"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		q := base.Ancestor(root).
			Filter("Test=", false).
			Filter("SourceKind=", "iam-user").
			Filter("SourceId=", "hanzo/alice").
			Filter("Currency=", "usd").
			Order("-CreatedAt").
			Limit(50).(*sqliteQuery)
		_, _ = q.buildSQL()
	}
}

func BenchmarkPostgresQueryBuild(b *testing.B) {
	root := &postgresKey{kind: "synckey", intID: 1, namespace: "hanzo"}
	base := &postgresQuery{kind: "transaction", tenantID: "hanzo"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		q := base.Ancestor(root).
			Filter("Test=", false).
			Filter("SourceKind=", "iam-user").
			Filter("SourceId=", "hanzo/alice").
			Filter("Currency=", "usd").
			Order("-CreatedAt").
			Limit(50).(*postgresQuery)
		_, _ = q.buildSQL("hanzo")
	}
}
