// Copyright (c) 2014-present Hanzo AI, Inc.
// Licensed under MIT OR Apache-2.0. See LICENSE-MIT and LICENSE-APACHE.

package db

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestPostgresQuery_OrderByPhysicalKeyAndKeysetStart(t *testing.T) {
	q := (&postgresQuery{kind: "billing-invoice"}).
		Order("-CreatedAt").
		Order("-__key__").
		Start(KeysetCursor("2026-12-31T23:59:59Z", "inv_042")).
		Limit(51).(*postgresQuery)

	sqlStr, args := q.buildSQL("hanzo")
	if !strings.Contains(sqlStr, "ORDER BY data->>'createdAt' DESC, id DESC") {
		t.Fatalf("expected physical id DESC tie-breaker, got SQL: %s", sqlStr)
	}
	if strings.Contains(sqlStr, "data->>'__key__'") {
		t.Fatalf("must never sort by JSON data->>'__key__', got SQL: %s", sqlStr)
	}
	if !strings.Contains(sqlStr, "AND (data->>'createdAt', id) < ($3, $4)") {
		t.Fatalf("expected bound tuple keyset seek, got SQL: %s", sqlStr)
	}
	if strings.Contains(sqlStr, "OFFSET") {
		t.Fatalf("keyset cursor query must not emit OFFSET, got SQL: %s", sqlStr)
	}
	if len(args) != 4 || args[0] != "billing-invoice" || args[1] != "hanzo" || args[2] != "2026-12-31T23:59:59Z" || args[3] != "inv_042" {
		t.Fatalf("unexpected bound args: %#v", args)
	}
}

func TestPostgresQuery_StartHonorsLegacyOffsetCursor(t *testing.T) {
	cur, err := DecodeCursor("100")
	if err != nil {
		t.Fatalf("DecodeCursor: %v", err)
	}
	q := (&postgresQuery{kind: "billing-invoice"}).
		Order("-CreatedAt").
		Start(cur).
		Limit(50).(*postgresQuery)

	sqlStr, _ := q.buildSQL("hanzo")
	if !strings.Contains(sqlStr, "LIMIT 50 OFFSET 100") {
		t.Fatalf("expected legacy offset cursor to emit OFFSET 100, got SQL: %s", sqlStr)
	}
}

func TestPostgresSchemaDDL_IncludesEntitiesPageIndex(t *testing.T) {
	pdb := &PostgresDB{tenantCol: "tenant_id"}
	joined := strings.Join(pdb.schemaDDL(), "\n")
	if !strings.Contains(joined, "idx_entities_tenant_kind_created_id") ||
		!strings.Contains(joined, "(tenant_id, kind, (data->>'createdAt') DESC, id DESC) WHERE deleted = FALSE") {
		t.Fatalf("schemaDDL missing composite pagination index:\n%s", joined)
	}
	nsdb := &PostgresDB{tenantCol: "namespace"}
	if !strings.Contains(strings.Join(nsdb.schemaDDL(), "\n"), "(namespace, kind, (data->>'createdAt') DESC, id DESC) WHERE deleted = FALSE") {
		t.Fatalf("namespace-scoped schemaDDL did not rewrite tenant_id -> namespace")
	}
}

func TestSQLiteQuery_KeysetPaginationAcrossIdenticalTimestamps(t *testing.T) {
	sdb, err := NewSQLiteDB(&SQLiteDBConfig{
		Path:       filepath.Join(t.TempDir(), "keyset.db"),
		TenantID:   "hanzo",
		TenantType: "org",
	})
	if err != nil {
		t.Fatalf("NewSQLiteDB: %v", err)
	}
	defer sdb.Close()

	type row struct {
		CreatedAt string `json:"createdAt"`
		Label     string `json:"label"`
	}
	ctx := context.Background()
	// Insert 12 rows including ties on identical timestamps.
	for i := 0; i < 12; i++ {
		ts := fmt.Sprintf("2026-12-%02dT12:00:00Z", 10+i/3)
		id := fmt.Sprintf("inv_%02d", i)
		k := sdb.NewKey("billing-invoice", id, 0, nil)
		if _, err := sdb.Put(ctx, k, &row{CreatedAt: ts, Label: id}); err != nil {
			t.Fatalf("put %s: %v", id, err)
		}
	}

	var seen []string
	var cur Cursor
	for page := 0; page < 10; page++ {
		q := sdb.Query("billing-invoice").Order("-CreatedAt").Order("-__key__").Limit(5)
		if cur != nil {
			q = q.Start(cur)
		}
		var batch []*row
		keys, err := q.GetAll(ctx, &batch)
		if err != nil {
			t.Fatalf("page %d: %v", page, err)
		}
		if len(batch) == 0 {
			break
		}
		for i, r := range batch {
			seen = append(seen, keys[i].StringID())
			_ = r
		}
		last := batch[len(batch)-1]
		lastID := keys[len(keys)-1].StringID()
		cur = KeysetCursor(last.CreatedAt, lastID)
	}

	if len(seen) != 12 {
		t.Fatalf("paged %d rows, want 12: %v", len(seen), seen)
	}
	uniq := map[string]bool{}
	for _, id := range seen {
		if uniq[id] {
			t.Fatalf("duplicate row %q in keyset pagination: %v", id, seen)
		}
		uniq[id] = true
	}
	// Verify descending (createdAt, id) order: inv_11 first, inv_00 last.
	if seen[0] != "inv_11" || seen[len(seen)-1] != "inv_00" {
		t.Fatalf("unexpected keyset order: first=%q last=%q all=%v", seen[0], seen[len(seen)-1], seen)
	}
}
