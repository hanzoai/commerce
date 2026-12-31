package db

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"hanzo.ai/namespace"
	sqlitedrv "hanzo.ai/sqlite"
)

// OpenReadOnly opens one org's store under dataDir for a command that only reads
// it: the file must exist, no schema statement runs, nothing is created or
// migrated, and every write is refused. A store whose schema is not the one this
// build makes is refused, since opening it to serve would change it. masterKey is
// nil for an unencrypted store. The system store is org "system".
func OpenReadOnly(dataDir, org string, masterKey []byte) (DB, error) {
	path, err := StorePath(dataDir, org)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("db: no commerce store for %q: %w", org, err)
	}
	driver, dsn, err := readOnlyDSN(path, org, masterKey)
	if err != nil {
		return nil, err
	}
	// The DSN may carry the key, so it is in no error.
	h, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, fmt.Errorf("db: open store of %q (%d bytes)", org, info.Size())
	}
	if err := sameSchema(h); err != nil {
		h.Close()
		return nil, fmt.Errorf("db: store of %q: %w", org, err)
	}
	return &SQLiteDB{
		tenantKeys: tenantKeys(org),
		config:     &SQLiteDBConfig{Path: path, TenantID: org, TenantType: tenantOrg},
		readDB:     h,
		writeDB:    h,
		schemas:    map[string]*tableSchema{},
		encrypted:  masterKey != nil,
	}, nil
}

// StorePath is the file of an org's store under dataDir.
func StorePath(dataDir, org string) (string, error) {
	if !isSafeTenantID(org) {
		return "", fmt.Errorf("db: unsafe org id %q", org)
	}
	ns, err := tenantNamespace(tenantOrg, org)
	if err != nil {
		return "", err
	}
	return namespace.Path(dataDir, ns, tenantSubsystem)
}

// readOnlyDSN opens path read-only. With no write-ahead log beside it the file is
// the whole store and is opened immutable, which creates no file at all; with one,
// the log is part of the store and is read with it.
func readOnlyDSN(path, org string, masterKey []byte) (string, string, error) {
	var driver, dsn string
	if masterKey != nil {
		key, err := tenantKey(masterKey, tenantOrg, org)
		if err != nil {
			return "", "", err
		}
		defer zeroBytes(key)
		driver, dsn = "sqlite", sqlitedrv.DSN(path, key)+"&_query_only=1"
	} else {
		driver, dsn = "sqlite", sqlitedrv.PragmaDSN(path, []sqlitedrv.Pragma{
			{Name: "busy_timeout", Value: "10000"},
			{Name: "query_only", Value: "1"},
		})
	}
	dsn += "&mode=ro"
	// A running service keeps the log's file, even empty, so it is read as a log.
	if _, err := os.Stat(path + "-wal"); os.IsNotExist(err) {
		dsn += "&immutable=1"
	} else if err != nil {
		return "", "", fmt.Errorf("db: write-ahead log of %q: %w", org, err)
	}
	return driver, dsn, nil
}

// sameSchema refuses a store whose base schema differs from the one a new store
// of this build has. Commerce records no version number; the schema is what an
// open to serve would bring up to date.
func sameSchema(h *sql.DB) error {
	ref, err := sql.Open("sqlite", "file::memory:")
	if err != nil {
		return err
	}
	defer ref.Close()
	ref.SetMaxOpenConns(1)
	for _, stmt := range slices.Concat(baseSchemaDDL, sqliteGuardDDL()) {
		if _, err := ref.Exec(stmt); err != nil {
			return fmt.Errorf("reference schema: %w", err)
		}
	}
	want, err := schemaOf(ref)
	if err != nil {
		return err
	}
	got, err := schemaOf(h)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if got[name] != want[name] {
			return fmt.Errorf("%s differs: the store is of another version than this binary", name)
		}
	}
	return nil
}

// schemaOf is each object of a store by name: a table by its columns, a trigger
// by its text, an index by being there.
func schemaOf(h *sql.DB) (map[string]string, error) {
	ctx := context.Background()
	out := map[string]string{}
	rows, err := h.QueryContext(ctx, `SELECT type, name, COALESCE(sql, '') FROM sqlite_master`)
	if err != nil {
		return nil, fmt.Errorf("read schema: %w", err)
	}
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var kind, name, text string
		if err := rows.Scan(&kind, &name, &text); err != nil {
			return nil, err
		}
		switch kind {
		case "table":
			tables = append(tables, name)
		case "trigger":
			out[name] = strings.Join(strings.Fields(text), " ")
		default:
			out[name] = kind
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	for _, table := range tables {
		var cols string
		if err := h.QueryRowContext(ctx,
			`SELECT COALESCE(group_concat(name || ':' || type || ':' || pk, ','), '') FROM pragma_table_info(?)`, table,
		).Scan(&cols); err != nil {
			return nil, fmt.Errorf("read columns of %s: %w", table, err)
		}
		out[table] = cols
	}
	return out, nil
}
