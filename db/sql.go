package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	_ "github.com/lib/pq" // PostgreSQL driver

	"hanzo.ai/commerce/util/nscontext"
)

// SQLDBConfig holds configuration for a PostgreSQL database
type SQLDBConfig struct {
	// DSN is the connection string
	// Format: postgres://user:pass@host:port/dbname?sslmode=disable
	DSN string

	// Config for connection pool
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
	ConnMaxIdleTime time.Duration

	// QueryTimeout for queries
	QueryTimeout time.Duration

	// TenantID for multi-tenant isolation
	TenantID string

	// TenantType is "user" or "org"
	TenantType string

	// Schema for tenant isolation (optional)
	// If set, uses PostgreSQL schemas for multi-tenancy via explicit schema
	// qualification ("<schema>"."<table>") rather than mutating connection-level
	// search_path. Validated fail-closed against SQL injection.
	Schema string

	// SharedPool indicates that the *sql.DB handed to NewSQLDBOn is owned
	// by the host and shared across multiple tenant schemas. When true:
	//   - Schema is required and strictly validated fail-closed.
	//   - All runtime statements explicitly qualify tables with "<schema>"."<table>".
	//   - Migration scopes DDL via transaction-local SET LOCAL search_path.
	//   - Close() never closes the underlying shared *sql.DB.
	SharedPool bool

	// TenantColumn names the column of _entities that holds a row's tenant. The
	// zero value is "tenant_id", the shared store's. A store a host keeps for one
	// tenant (NewSQLDBOn) uses "namespace", which is what the SQLite store
	// calls it: the two stores are one shape, so a tenant's file can be moved to
	// the server as it is.
	TenantColumn string

	// EnableVectorSearch enables pgvector extension
	EnableVectorSearch bool

	// VectorDimensions for embeddings
	VectorDimensions int

	// SkipMigrate skips the schema initialization / advisory-locked migration
	// transaction on open when the caller knows the schema and credential guard
	// trigger are already populated (e.g. CLOUD_SKIP_BOOT_MIGRATE=1).
	SkipMigrate bool
}

const maxPGIdentLen = 63

// validatePGSchema strictly validates a PostgreSQL schema identifier fail-closed:
// non-empty, <= 63 ASCII bytes matching ^[A-Za-z_][A-Za-z0-9_]*$, and never a
// reserved PostgreSQL system schema (pg_* or information_schema).
func validatePGSchema(schema string) error {
	if schema == "" {
		return fmt.Errorf("%w: empty schema name", ErrInvalidSchema)
	}
	if len(schema) > maxPGIdentLen {
		return fmt.Errorf("%w: length %d exceeds PostgreSQL max %d", ErrInvalidSchema, len(schema), maxPGIdentLen)
	}
	for i := 0; i < len(schema); i++ {
		c := schema[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if !isLetter {
				return fmt.Errorf("%w: schema must start with ASCII letter or underscore", ErrInvalidSchema)
			}
			continue
		}
		if !isLetter && !isDigit {
			return fmt.Errorf("%w: schema contains disallowed byte 0x%02x", ErrInvalidSchema, c)
		}
	}
	lower := strings.ToLower(schema)
	if strings.HasPrefix(lower, "pg_") || lower == "information_schema" {
		return fmt.Errorf("%w: reserved system schema %q", ErrInvalidSchema, schema)
	}
	return nil
}

// quotePGSchema validates schema fail-closed and returns it double-quoted.
func quotePGSchema(schema string) (string, error) {
	if err := validatePGSchema(schema); err != nil {
		return "", err
	}
	return `"` + schema + `"`, nil
}

// SQLDB implements the DB interface using PostgreSQL
type SQLDB struct {
	config *SQLDBConfig
	db     *sql.DB
	mu     sync.RWMutex
	closed bool

	// tenantCol is the column of _entities that holds a row's tenant.
	tenantCol string

	// schema and quotedSchema are populated when explicit schema qualification is active.
	schema       string
	quotedSchema string
	// sharedPool is true when db is a host-owned shared pool (Close must NOT close db).
	sharedPool bool

	// Pre-rendered SQL for hot-path operations (schema-qualified when quotedSchema != "").
	sqlGet string
	sqlPut string
	sqlDel string

	// Prepared statements for hot-path operations (dedicated-pool mode only).
	// Every one is tenant-scoped on the composite key (id, kind, tenant_id).
	stmtGet *sql.Stmt // Get: (id, kind, tenant_id)
	stmtPut *sql.Stmt // Upsert: ON CONFLICT (id, kind, tenant_id)
	stmtDel *sql.Stmt // Soft-delete: (id, kind, tenant_id)
}

func (db *SQLDB) isClosed() bool {
	db.mu.RLock()
	c := db.closed
	db.mu.RUnlock()
	return c
}

func (db *SQLDB) entitiesTable() string {
	if db.quotedSchema != "" {
		return db.quotedSchema + `."_entities"`
	}
	return `_entities`
}

func (db *SQLDB) sequencesTable() string {
	if db.quotedSchema != "" {
		return db.quotedSchema + `."_sequences"`
	}
	return `_sequences`
}

func (db *SQLDB) vectorsTable() string {
	if db.quotedSchema != "" {
		return db.quotedSchema + `."_vectors"`
	}
	return `_vectors`
}

func (db *SQLDB) initQuerySQL() {
	ent := db.entitiesTable()
	db.sqlGet = db.q(`SELECT data FROM ` + ent + ` WHERE id = $1 AND kind = $2 AND tenant_id = $3 AND deleted = FALSE`)
	db.sqlPut = db.q(`
		INSERT INTO ` + ent + ` (id, kind, tenant_id, parent_id, data, updated_at)
		VALUES ($1, $2, $3, $4, $5, NOW())
		ON CONFLICT (id, kind, tenant_id) DO UPDATE SET
			parent_id = EXCLUDED.parent_id,
			data = EXCLUDED.data,
			updated_at = NOW()
	`)
	db.sqlDel = db.q(`UPDATE ` + ent + ` SET deleted = TRUE, updated_at = NOW() WHERE id = $1 AND kind = $2 AND tenant_id = $3`)
}

// tenantFor resolves the tenant scope for a Postgres operation: the request's
// ctx namespace (per-org isolation — the org == tenant) when present, else the
// DB's configured TenantID (the systemDB default, "system"). This mirrors the
// SQLite store, which scopes every row by the ctx namespace — so the SHARED
// Postgres store can never let org B read, list, or overwrite org A's rows
// (Red CRIT-2). Empty is a valid tenant value (the global/default partition).
func (db *SQLDB) tenantFor(ctx context.Context) string {
	if ns := nscontext.GetNamespace(ctx); ns != "" {
		return ns
	}
	if db.tenantCol == seamTenantColumn {
		// A file's rows are scoped by the namespace the request carried and by nothing
		// else: one written with none has none. The store that took the file's rows as
		// they were finds them under the same scope.
		return ""
	}
	return db.config.TenantID
}

// column is the name of the tenant column a config asks for.
func (c *SQLDBConfig) column() string {
	if c.TenantColumn != "" {
		return c.TenantColumn
	}
	return "tenant_id"
}

// q renders a statement over _entities with the tenant column this store keeps it in.
func (db *SQLDB) q(statement string) string {
	if db.tenantCol == "" || db.tenantCol == "tenant_id" {
		return statement
	}
	return strings.ReplaceAll(statement, "tenant_id", db.tenantCol)
}

// NewSQLDB creates a new PostgreSQL database connection
func NewSQLDB(cfg *SQLDBConfig) (*SQLDB, error) {
	if cfg == nil || cfg.DSN == "" {
		return nil, errors.New("db: SQLDBConfig with DSN is required")
	}

	var quotedSchema string
	if cfg.Schema != "" {
		var err error
		quotedSchema, err = quotePGSchema(cfg.Schema)
		if err != nil {
			return nil, err
		}
	}

	db, err := sql.Open("postgres", cfg.DSN)
	if err != nil {
		return nil, fmt.Errorf("db: failed to open postgres connection: %w", err)
	}

	// Configure connection pool
	if cfg.MaxOpenConns > 0 {
		db.SetMaxOpenConns(cfg.MaxOpenConns)
	} else {
		db.SetMaxOpenConns(4)
	}

	if cfg.MaxIdleConns > 0 {
		db.SetMaxIdleConns(cfg.MaxIdleConns)
	} else {
		db.SetMaxIdleConns(2)
	}

	if cfg.ConnMaxLifetime > 0 {
		db.SetConnMaxLifetime(cfg.ConnMaxLifetime)
	} else {
		db.SetConnMaxLifetime(30 * time.Minute)
	}

	if cfg.ConnMaxIdleTime > 0 {
		db.SetConnMaxIdleTime(cfg.ConnMaxIdleTime)
	} else {
		db.SetConnMaxIdleTime(5 * time.Minute)
	}

	// Test connection
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("db: failed to ping postgres: %w", err)
	}

	pdb := &SQLDB{
		config:       cfg,
		db:           db,
		tenantCol:    cfg.column(),
		schema:       cfg.Schema,
		quotedSchema: quotedSchema,
	}
	pdb.initQuerySQL()

	// Initialize schema
	if !cfg.SkipMigrate {
		if err := pdb.initSchema(); err != nil {
			db.Close()
			return nil, fmt.Errorf("db: failed to initialize schema: %w", err)
		}
	}

	// Initialize pgvector if enabled
	if cfg.EnableVectorSearch {
		if err := pdb.initVectorSearch(); err != nil {
			// Non-fatal, just log
			fmt.Printf("Warning: pgvector not available: %v\n", err)
		}
	}

	// Prepare hot-path statements
	if err := pdb.prepareStatements(); err != nil {
		db.Close()
		return nil, fmt.Errorf("db: failed to prepare statements: %w", err)
	}

	return pdb, nil
}

// prepareStatements creates prepared statements for frequently-executed queries.
// Every statement is tenant-scoped on the composite key (id, kind, tenant_id).
func (db *SQLDB) prepareStatements() error {
	var err error

	db.stmtGet, err = db.db.Prepare(db.sqlGet)
	if err != nil {
		return fmt.Errorf("prepare stmtGet: %w", err)
	}

	db.stmtPut, err = db.db.Prepare(db.sqlPut)
	if err != nil {
		return fmt.Errorf("prepare stmtPut: %w", err)
	}

	db.stmtDel, err = db.db.Prepare(db.sqlDel)
	if err != nil {
		return fmt.Errorf("prepare stmtDel: %w", err)
	}

	return nil
}

// initSchema creates the base tables. When Schema is set, it is validated and
// double-quoted, and DDL runs inside a transaction with transaction-local
// SET LOCAL search_path so connection-level session state is never mutated.
func (db *SQLDB) initSchema() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if db.quotedSchema != "" {
		if _, err := tx.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS `+db.quotedSchema); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SET LOCAL search_path = `+db.quotedSchema); err != nil {
			return err
		}
	}

	for _, stmt := range db.schemaDDL() {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}

	// The credential guard travels with the table it protects — see guard.go.
	for _, stmt := range sqlGuardDDL(db.tenantCol) {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("credential guard: %w", err)
		}
	}

	return tx.Commit()
}

// schemaDDL is the statements that make the store's tables and indexes, in order.
func (db *SQLDB) schemaDDL() []string {
	return []string{
		// Create metadata table
		`CREATE TABLE IF NOT EXISTS _metadata (
			key TEXT PRIMARY KEY,
			value TEXT,
			updated_at TIMESTAMPTZ DEFAULT NOW()
		)`,

		// Create generic entity storage table with JSONB.
		//
		// The PRIMARY KEY is COMPOSITE (id, kind, tenant_id): the same entity id in
		// two different tenants is two distinct rows, so org B's write can never
		// overwrite org A's row, and the ON CONFLICT upsert only ever collides
		// within one tenant. tenant_id is NOT NULL DEFAULT '' so it can participate
		// in the key (a NULL column can't be a reliable PK member). This mirrors the
		// SQLite store's (id, kind, namespace) key — one canonical multi-tenant
		// shape across both backends (Red CRIT-2).
		db.q(`CREATE TABLE IF NOT EXISTS _entities (
			id TEXT NOT NULL,
			kind TEXT NOT NULL,
			tenant_id TEXT NOT NULL DEFAULT '',
			parent_id TEXT,
			data JSONB NOT NULL,
			created_at TIMESTAMPTZ DEFAULT NOW(),
			updated_at TIMESTAMPTZ DEFAULT NOW(),
			deleted BOOLEAN DEFAULT FALSE,
			PRIMARY KEY (id, kind, tenant_id)
		)`),

		// Create indexes
		`CREATE INDEX IF NOT EXISTS idx_entities_kind ON _entities(kind)`,
		db.q(`CREATE INDEX IF NOT EXISTS idx_entities_tenant ON _entities(tenant_id)`),
		`CREATE INDEX IF NOT EXISTS idx_entities_parent ON _entities(parent_id)`,
		`CREATE INDEX IF NOT EXISTS idx_entities_deleted ON _entities(deleted)`,
		db.q(`CREATE INDEX IF NOT EXISTS idx_entities_tenant_kind_created_id ON _entities (tenant_id, kind, (data->>'createdAt') DESC, id DESC) WHERE deleted = FALSE`),
		db.q(`CREATE INDEX IF NOT EXISTS idx_entities_tenant_kind_parent ON _entities (tenant_id, kind, parent_id) WHERE deleted = FALSE AND parent_id IS NOT NULL`),
		db.q(`CREATE INDEX IF NOT EXISTS idx_entities_kind_tenant_live ON _entities (kind, tenant_id) WHERE deleted = FALSE AND tenant_id <> ''`),
		`CREATE INDEX IF NOT EXISTS idx_entities_data ON _entities USING GIN (data)`,

		// The named-counter table. See db.Sequencer.
		//
		// It is deliberately NOT keyed by tenant_id, unlike _entities. A counter's
		// scope is whatever its NAME says it is, and the one this was built for —
		// the destination tag on a pooled XRPL custody account — is shared by every
		// org, because the account is. Adding tenant_id to the key would silently
		// hand two orgs the same tag for the same address.
		sequenceDDL,
	}
}

// NextSequence atomically increments the named counter and returns its new
// value, starting at 0. See db.Sequencer for why this primitive exists.
//
// It is ONE statement, and that is the whole guarantee. The upsert either
// inserts the row at 0 or increments the row already there; on conflict
// Postgres takes a row lock and re-evaluates DO UPDATE against the newest
// committed version, so concurrent executions queue on that row and each
// returns a distinct value. No value is ever read into Go and written back, so
// there is no window in which two callers can both see N.
//
// That holds at READ COMMITTED, which is what this pool runs — it does NOT
// depend on an isolation level nobody sets, and it holds across replicas
// because they share the row.
func (db *SQLDB) NextSequence(ctx context.Context, name string) (uint64, error) {
	if db.isClosed() {
		return 0, ErrDatabaseClosed
	}
	if name == "" {
		return 0, fmt.Errorf("db: sequence name is empty")
	}

	var value int64
	err := db.db.QueryRowContext(ctx, `
		INSERT INTO `+db.sequencesTable()+` AS _sequences (name, value) VALUES ($1, 0)
		ON CONFLICT (name) DO UPDATE SET value = _sequences.value + 1
		RETURNING value
	`, name).Scan(&value)
	if err != nil {
		return 0, fmt.Errorf("db: allocate from sequence %q: %w", name, err)
	}
	if value < 0 {
		return 0, fmt.Errorf("db: sequence %q overflowed", name)
	}
	return uint64(value), nil
}

// TenantsWithKind returns the distinct non-empty tenant IDs that currently hold
// at least one live (non-deleted) entity of kind. Used by cross-tenant background
// sweeps (e.g. crypto deposit watcher) so they query only active tenants instead
// of deserializing and scanning every organization on every tick.
func (db *SQLDB) TenantsWithKind(ctx context.Context, kind string) ([]string, error) {
	if db.isClosed() {
		return nil, ErrDatabaseClosed
	}
	if kind == "" {
		return nil, fmt.Errorf("db: kind is empty")
	}
	rows, err := db.db.QueryContext(ctx, db.q(`
		SELECT DISTINCT tenant_id FROM `+db.entitiesTable()+`
		WHERE kind = $1 AND deleted = FALSE AND tenant_id <> ''
		ORDER BY tenant_id
	`), kind)
	if err != nil {
		return nil, fmt.Errorf("db: list tenants with kind %q: %w", kind, err)
	}
	defer rows.Close()

	var tenants []string
	for rows.Next() {
		var tid string
		if err := rows.Scan(&tid); err != nil {
			return nil, fmt.Errorf("db: scan tenant_id for kind %q: %w", kind, err)
		}
		tenants = append(tenants, tid)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("db: iterate tenants with kind %q: %w", kind, err)
	}
	return tenants, nil
}

// Add atomically adds delta to the named total and returns the new total. See
// db.Counter. One statement, as NextSequence is: on conflict Postgres row-locks
// and re-evaluates DO UPDATE against the newest committed value, so concurrent
// additions queue on the row and each returns its own total, at READ COMMITTED
// and across replicas.
func (db *SQLDB) Add(ctx context.Context, name string, delta int64) (int64, error) {
	if db.isClosed() {
		return 0, ErrDatabaseClosed
	}
	if name == "" {
		return 0, fmt.Errorf("db: counter name is empty")
	}

	var value int64
	err := db.db.QueryRowContext(ctx, `
		INSERT INTO `+db.sequencesTable()+` AS _sequences (name, value) VALUES ($1, $2)
		ON CONFLICT (name) DO UPDATE SET value = _sequences.value + EXCLUDED.value
		RETURNING value
	`, name, delta).Scan(&value)
	if err != nil {
		return 0, fmt.Errorf("db: add to counter %q: %w", name, err)
	}
	return value, nil
}

// initVectorSearch initializes pgvector extension
func (db *SQLDB) initVectorSearch() error {
	// Enable pgvector extension
	_, err := db.db.Exec(`CREATE EXTENSION IF NOT EXISTS vector`)
	if err != nil {
		return fmt.Errorf("failed to create vector extension: %w", err)
	}

	dims := db.config.VectorDimensions
	if dims == 0 {
		dims = 1536 // Default to OpenAI ada-002
	}

	vecTbl := db.vectorsTable()
	// Create vectors table
	_, err = db.db.Exec(fmt.Sprintf(`
		CREATE TABLE IF NOT EXISTS %s (
			id TEXT PRIMARY KEY,
			kind TEXT NOT NULL,
			tenant_id TEXT,
			embedding vector(%d),
			metadata JSONB,
			created_at TIMESTAMPTZ DEFAULT NOW()
		)
	`, vecTbl, dims))
	if err != nil {
		return fmt.Errorf("failed to create vectors table: %w", err)
	}

	// Create index for approximate nearest neighbor search
	_, err = db.db.Exec(fmt.Sprintf(`
		CREATE INDEX IF NOT EXISTS idx_vectors_embedding ON %s
		USING ivfflat (embedding vector_cosine_ops) WITH (lists = 100)
	`, vecTbl))
	if err != nil {
		// IVFFlat requires data, try HNSW instead
		_, err = db.db.Exec(fmt.Sprintf(`
			CREATE INDEX IF NOT EXISTS idx_vectors_embedding ON %s
			USING hnsw (embedding vector_cosine_ops)
		`, vecTbl))
		if err != nil {
			// Non-fatal, just slower searches
			fmt.Printf("Warning: could not create vector index: %v\n", err)
		}
	}

	return nil
}

// TenantID returns the tenant identifier
func (db *SQLDB) TenantID() string {
	return db.config.TenantID
}

// TenantType returns "user" or "org"
func (db *SQLDB) TenantType() string {
	return db.config.TenantType
}

// Close closes prepared statements and — when this SQLDB owns its pool
// (SharedPool == false) — closes the underlying *sql.DB. In SharedPool mode
// the shared *sql.DB belongs to the host and is left open for other tenants.
func (db *SQLDB) Close() error {
	db.mu.Lock()
	defer db.mu.Unlock()

	if db.closed {
		return nil
	}
	db.closed = true

	// Close prepared statements
	for _, s := range []*sql.Stmt{
		db.stmtGet,
		db.stmtPut,
		db.stmtDel,
	} {
		if s != nil {
			s.Close()
		}
	}

	if db.sharedPool {
		return nil
	}
	return db.db.Close()
}
