package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// OpenPostgresReadOnly opens the shared PostgreSQL store at dsn for a command
// that only reads it, a replica or a copy. It runs no schema statement, so it
// creates and migrates nothing. It refuses unless the session itself cannot
// write, both of:
//
//   - transaction_read_only is on; and
//   - the server is in recovery (a standby), or the role is no superuser and
//     holds no INSERT, UPDATE, DELETE or TRUNCATE on any table of the schema.
//
// The caller makes the session so; nothing here sets it, which would make the
// check prove nothing.
func OpenPostgresReadOnly(dsn string) (DB, error) {
	h, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, errors.New("db: the PostgreSQL URL could not be read")
	}
	// One session, the one checked.
	h.SetMaxOpenConns(1)
	h.SetMaxIdleConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := cannotWrite(ctx, h); err != nil {
		h.Close()
		return nil, fmt.Errorf("db: %s", withoutPassword(err.Error(), dsn))
	}
	cfg := &PostgresDBConfig{DSN: dsn, TenantID: "system", TenantType: tenantOrg}
	store := &PostgresDB{config: cfg, db: h, tenantCol: cfg.column()}
	store.initQuerySQL()
	return store, nil
}

// cannotWrite is nil when the session of h cannot write the store.
func cannotWrite(ctx context.Context, h *sql.DB) error {
	var readOnly string
	var recovery, superuser, store bool
	if err := h.QueryRowContext(ctx, `SELECT current_setting('transaction_read_only'), pg_is_in_recovery(),
		(SELECT rolsuper FROM pg_roles WHERE rolname = current_user),
		to_regclass('_entities') IS NOT NULL`).Scan(&readOnly, &recovery, &superuser, &store); err != nil {
		return fmt.Errorf("the session could not be checked: %w", err)
	}
	if !store {
		return errors.New("no commerce store: there is no _entities table")
	}
	if readOnly != "on" {
		return errors.New("refused: transaction_read_only is off; connect to a standby, or with a read-only role whose default_transaction_read_only is on")
	}
	if recovery {
		return nil
	}
	if superuser {
		return errors.New("refused: the server is not in recovery and the role is a superuser, which can write")
	}
	var writable int
	if err := h.QueryRowContext(ctx, `SELECT count(*) FROM pg_tables, format('%I.%I', schemaname, tablename) AS t(name)
		WHERE schemaname = current_schema()
		AND (has_table_privilege(t.name, 'INSERT, UPDATE, DELETE, TRUNCATE') OR has_any_column_privilege(t.name, 'INSERT, UPDATE'))`,
	).Scan(&writable); err != nil {
		return fmt.Errorf("the role's rights could not be checked: %w", err)
	}
	if writable > 0 {
		return fmt.Errorf("refused: the server is not in recovery and the role can write %d table(s)", writable)
	}
	return nil
}

// withoutPassword is message with the password of dsn struck out.
func withoutPassword(message, dsn string) string {
	if u, err := url.Parse(dsn); err == nil && u.User != nil {
		if p, set := u.User.Password(); set && p != "" {
			return strings.ReplaceAll(message, p, "xxxxx")
		}
	}
	return message
}
