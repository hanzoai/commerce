package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "github.com/lib/pq" // PostgreSQL driver

	"hanzo.ai/commerce/util/nscontext"
)

// PostgresDBConfig holds configuration for a PostgreSQL database
type PostgresDBConfig struct {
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

	// SharedPool indicates that the *sql.DB handed to NewPostgresDBOn is owned
	// by the host and shared across multiple tenant schemas. When true:
	//   - Schema is required and strictly validated fail-closed.
	//   - All runtime statements explicitly qualify tables with "<schema>"."<table>".
	//   - Migration scopes DDL via transaction-local SET LOCAL search_path.
	//   - Close() never closes the underlying shared *sql.DB.
	SharedPool bool

	// TenantColumn names the column of _entities that holds a row's tenant. The
	// zero value is "tenant_id", the shared store's. A store a host keeps for one
	// tenant (NewPostgresDBOn) uses "namespace", which is what the SQLite store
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

// PostgresDB implements the DB interface using PostgreSQL
type PostgresDB struct {
	config *PostgresDBConfig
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

func (db *PostgresDB) isClosed() bool {
	db.mu.RLock()
	c := db.closed
	db.mu.RUnlock()
	return c
}

func (db *PostgresDB) entitiesTable() string {
	if db.quotedSchema != "" {
		return db.quotedSchema + `."_entities"`
	}
	return `_entities`
}

func (db *PostgresDB) sequencesTable() string {
	if db.quotedSchema != "" {
		return db.quotedSchema + `."_sequences"`
	}
	return `_sequences`
}

func (db *PostgresDB) vectorsTable() string {
	if db.quotedSchema != "" {
		return db.quotedSchema + `."_vectors"`
	}
	return `_vectors`
}

func (db *PostgresDB) initQuerySQL() {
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
func (db *PostgresDB) tenantFor(ctx context.Context) string {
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
func (c *PostgresDBConfig) column() string {
	if c.TenantColumn != "" {
		return c.TenantColumn
	}
	return "tenant_id"
}

// q renders a statement over _entities with the tenant column this store keeps it in.
func (db *PostgresDB) q(statement string) string {
	if db.tenantCol == "" || db.tenantCol == "tenant_id" {
		return statement
	}
	return strings.ReplaceAll(statement, "tenant_id", db.tenantCol)
}

// NewPostgresDB creates a new PostgreSQL database connection
func NewPostgresDB(cfg *PostgresDBConfig) (*PostgresDB, error) {
	if cfg == nil || cfg.DSN == "" {
		return nil, errors.New("db: PostgresDBConfig with DSN is required")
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

	pdb := &PostgresDB{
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
func (db *PostgresDB) prepareStatements() error {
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
func (db *PostgresDB) initSchema() error {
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
	for _, stmt := range postgresGuardDDL(db.tenantCol) {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("credential guard: %w", err)
		}
	}

	return tx.Commit()
}

// schemaDDL is the statements that make the store's tables and indexes, in order.
func (db *PostgresDB) schemaDDL() []string {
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
func (db *PostgresDB) NextSequence(ctx context.Context, name string) (uint64, error) {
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
func (db *PostgresDB) TenantsWithKind(ctx context.Context, kind string) ([]string, error) {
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
func (db *PostgresDB) Add(ctx context.Context, name string, delta int64) (int64, error) {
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
func (db *PostgresDB) initVectorSearch() error {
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
func (db *PostgresDB) TenantID() string {
	return db.config.TenantID
}

// TenantType returns "user" or "org"
func (db *PostgresDB) TenantType() string {
	return db.config.TenantType
}

// Close closes prepared statements and — when this PostgresDB owns its pool
// (SharedPool == false) — closes the underlying *sql.DB. In SharedPool mode
// the shared *sql.DB belongs to the host and is left open for other tenants.
func (db *PostgresDB) Close() error {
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

// Get retrieves an entity by key, scoped to the ctx tenant. A row written by
// another tenant with the SAME id+kind is invisible here (Red CRIT-2).
func (db *PostgresDB) Get(ctx context.Context, key Key, dst interface{}) error {
	if db.isClosed() {
		return ErrDatabaseClosed
	}
	if key == nil {
		return ErrInvalidKey
	}

	var row *sql.Row
	if db.stmtGet != nil {
		row = db.stmtGet.QueryRowContext(ctx, key.Encode(), key.Kind(), db.tenantFor(ctx))
	} else {
		row = db.db.QueryRowContext(ctx, db.sqlGet, key.Encode(), key.Kind(), db.tenantFor(ctx))
	}

	var data []byte
	if err := row.Scan(&data); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNoSuchEntity
		}
		return err
	}

	if err := unmarshalForDB(data, dst); err != nil {
		return err
	}
	callPostLoad(reflect.ValueOf(dst))
	return nil
}

// Put stores an entity
func (db *PostgresDB) Put(ctx context.Context, key Key, src interface{}) (Key, error) {
	if db.isClosed() {
		return nil, ErrDatabaseClosed
	}
	if key == nil {
		return nil, ErrInvalidKey
	}

	data, err := encodeRow(src)
	if err != nil {
		return nil, fmt.Errorf("db: failed to marshal entity: %w", err)
	}

	var parentID *string
	if p := key.Parent(); p != nil {
		id := p.Encode()
		parentID = &id
	}

	// tenant_id is NOT NULL and part of the composite PK — store the resolved
	// tenant string directly (never NULL). ON CONFLICT (id, kind, tenant_id)
	// then upserts only WITHIN this tenant.
	if db.stmtPut != nil {
		_, err = db.stmtPut.ExecContext(ctx, key.Encode(), key.Kind(), db.tenantFor(ctx), parentID, data)
	} else {
		_, err = db.db.ExecContext(ctx, db.sqlPut, key.Encode(), key.Kind(), db.tenantFor(ctx), parentID, data)
	}
	if err != nil {
		return nil, err
	}

	return key, nil
}

// Swap writes src under key only while the stored entity is the one the caller
// read (db.Swapper): its updatedAt still prev, or nothing stored when prev is "" —
// a deleted entity is nothing stored, so a swap writes it anew.
// One statement, so READ COMMITTED is enough: the row's update is the check.
func (db *PostgresDB) Swap(ctx context.Context, key Key, prev string, src interface{}) (bool, error) {
	if db.isClosed() {
		return false, ErrDatabaseClosed
	}
	if key == nil {
		return false, ErrInvalidKey
	}
	data, err := encodeRow(src)
	if err != nil {
		return false, fmt.Errorf("db: failed to marshal entity: %w", err)
	}
	var parentID *string
	if p := key.Parent(); p != nil {
		id := p.Encode()
		parentID = &id
	}
	ent := db.entitiesTable()
	var res sql.Result
	if prev == "" {
		res, err = db.db.ExecContext(ctx, db.q(`
			INSERT INTO `+ent+` AS _entities (id, kind, tenant_id, parent_id, data, updated_at)
			VALUES ($1, $2, $3, $4, $5, NOW())
			ON CONFLICT (id, kind, tenant_id) DO UPDATE SET
				parent_id = EXCLUDED.parent_id, data = EXCLUDED.data,
				updated_at = NOW(), deleted = FALSE
			WHERE _entities.deleted
		`), key.Encode(), key.Kind(), db.tenantFor(ctx), parentID, data)
	} else {
		res, err = db.db.ExecContext(ctx, db.q(`
			UPDATE `+ent+` SET parent_id = $4, data = $5, updated_at = NOW()
			WHERE id = $1 AND kind = $2 AND tenant_id = $3 AND NOT deleted
				AND data->>'updatedAt' = $6
		`), key.Encode(), key.Kind(), db.tenantFor(ctx), parentID, data, prev)
	}
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// Delete removes an entity (soft delete), scoped to the ctx tenant.
func (db *PostgresDB) Delete(ctx context.Context, key Key) error {
	if db.isClosed() {
		return ErrDatabaseClosed
	}
	if key == nil {
		return ErrInvalidKey
	}

	var err error
	if db.stmtDel != nil {
		_, err = db.stmtDel.ExecContext(ctx, key.Encode(), key.Kind(), db.tenantFor(ctx))
	} else {
		_, err = db.db.ExecContext(ctx, db.sqlDel, key.Encode(), key.Kind(), db.tenantFor(ctx))
	}
	return err
}

// GetMulti retrieves multiple entities
func (db *PostgresDB) GetMulti(ctx context.Context, keys []Key, dst interface{}) error {
	if db.isClosed() {
		return ErrDatabaseClosed
	}
	if len(keys) == 0 {
		return nil
	}

	// Build query with ANY
	ids := make([]string, len(keys))
	for i, k := range keys {
		ids[i] = k.Encode()
	}

	// Always tenant-scoped — a multi-get must not reach across tenants.
	query := db.q(`SELECT id, data FROM ` + db.entitiesTable() + ` WHERE id = ANY($1) AND tenant_id = $2 AND deleted = FALSE`)
	args := []interface{}{ids, db.tenantFor(ctx)}

	rows, err := db.db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()

	// Build result map
	results := make(map[string][]byte)
	for rows.Next() {
		var id string
		var data []byte
		if err := rows.Scan(&id, &data); err != nil {
			return err
		}
		results[id] = data
	}

	// Unmarshal into destination slice
	dstVal := reflect.ValueOf(dst)
	if dstVal.Kind() != reflect.Ptr || dstVal.Elem().Kind() != reflect.Slice {
		return errors.New("db: dst must be a pointer to a slice")
	}

	sliceVal := dstVal.Elem()
	elemType := sliceVal.Type().Elem()

	// A slice as long as the keys is filled in place, as SQLiteDB fills it: the
	// datastore layer allocates one that long and reads the answers from it, so
	// appending would leave its zero values first and the answers after them.
	if sliceVal.Len() == len(keys) {
		for i, k := range keys {
			data, ok := results[k.Encode()]
			if !ok {
				sliceVal.Index(i).Set(reflect.Zero(elemType))
				continue
			}
			elem := reflect.New(elemType.Elem())
			if err := unmarshalForDB(data, elem.Interface()); err != nil {
				return err
			}
			callPostLoad(elem)
			sliceVal.Index(i).Set(elem)
		}
		return nil
	}

	for _, k := range keys {
		data, ok := results[k.Encode()]
		if !ok {
			sliceVal = reflect.Append(sliceVal, reflect.Zero(elemType))
			continue
		}

		elem := reflect.New(elemType.Elem())
		if err := unmarshalForDB(data, elem.Interface()); err != nil {
			return err
		}
		callPostLoad(elem)
		sliceVal = reflect.Append(sliceVal, elem)
	}

	dstVal.Elem().Set(sliceVal)
	return nil
}

// PutMulti stores multiple entities
func (db *PostgresDB) PutMulti(ctx context.Context, keys []Key, src interface{}) ([]Key, error) {
	if db.isClosed() {
		return nil, ErrDatabaseClosed
	}
	if len(keys) == 0 {
		return keys, nil
	}

	srcVal := reflect.ValueOf(src)
	if srcVal.Kind() != reflect.Slice {
		return nil, errors.New("db: src must be a slice")
	}

	if srcVal.Len() != len(keys) {
		return nil, errors.New("db: keys and src must have same length")
	}

	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, db.sqlPut)
	if err != nil {
		return nil, err
	}
	defer stmt.Close()

	tenantID := db.tenantFor(ctx)

	for i, key := range keys {
		data, err := encodeRow(srcVal.Index(i).Interface())
		if err != nil {
			return nil, err
		}

		var parentID *string
		if p := key.Parent(); p != nil {
			id := p.Encode()
			parentID = &id
		}

		_, err = stmt.ExecContext(ctx, key.Encode(), key.Kind(), tenantID, parentID, data)
		if err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	return keys, nil
}

// DeleteMulti removes multiple entities
func (db *PostgresDB) DeleteMulti(ctx context.Context, keys []Key) error {
	if db.isClosed() {
		return ErrDatabaseClosed
	}
	if len(keys) == 0 {
		return nil
	}

	ids := make([]string, len(keys))
	for i, k := range keys {
		ids[i] = k.Encode()
	}

	// Always tenant-scoped — a multi-delete must not reach across tenants.
	query := db.q(`UPDATE ` + db.entitiesTable() + ` SET deleted = TRUE, updated_at = NOW() WHERE id = ANY($1) AND tenant_id = $2`)
	args := []interface{}{ids, db.tenantFor(ctx)}

	_, err := db.db.ExecContext(ctx, query, args...)
	return err
}

// Query returns a new query for the given kind
func (db *PostgresDB) Query(kind string) Query {
	return &postgresQuery{
		db:       db,
		kind:     kind,
		tenantID: db.config.TenantID,
	}
}

// VectorSearch performs similarity search using pgvector
func (db *PostgresDB) VectorSearch(ctx context.Context, opts *VectorSearchOptions) ([]VectorResult, error) {
	if db.isClosed() {
		return nil, ErrDatabaseClosed
	}
	if opts == nil || len(opts.Vector) == 0 {
		return nil, errors.New("db: VectorSearchOptions with Vector is required")
	}

	// Convert vector to PostgreSQL array format
	vectorStr := fmt.Sprintf("[%s]", floatsToString(opts.Vector))

	limit := opts.Limit
	if limit == 0 {
		limit = 10
	}

	// Build query using cosine distance
	query := `
		SELECT id, 1 - (embedding <=> $1::vector) as score, metadata
		FROM ` + db.vectorsTable() + `
		WHERE 1=1
	`
	args := []interface{}{vectorStr}
	argNum := 2

	if opts.Kind != "" {
		query += fmt.Sprintf(" AND kind = $%d", argNum)
		args = append(args, opts.Kind)
		argNum++
	}

	// tenantFor(ctx) so a namespaced request scopes vectors to ITS OWN tenant
	// (Red LOW-2), falling back to the instance's configured tenant. Vector search
	// is unreachable today (no handler wires it), but fixing it now means a future
	// wiring can never enumerate another tenant's vectors.
	if tenant := db.tenantFor(ctx); tenant != "" {
		query += fmt.Sprintf(" AND tenant_id = $%d", argNum)
		args = append(args, tenant)
		argNum++
	}

	if opts.MinScore > 0 {
		query += fmt.Sprintf(" AND 1 - (embedding <=> $1::vector) >= $%d", argNum)
		args = append(args, opts.MinScore)
		argNum++
	}

	query += fmt.Sprintf(" ORDER BY embedding <=> $1::vector LIMIT %d", limit)

	rows, err := db.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []VectorResult
	for rows.Next() {
		var r VectorResult
		var metadataJSON []byte

		if err := rows.Scan(&r.ID, &r.Score, &metadataJSON); err != nil {
			return nil, err
		}

		if len(metadataJSON) > 0 {
			json.Unmarshal(metadataJSON, &r.Metadata)
		}

		results = append(results, r)
	}

	return results, rows.Err()
}

// PutVector stores a vector embedding
func (db *PostgresDB) PutVector(ctx context.Context, kind string, id string, vector []float32, metadata map[string]interface{}) error {
	if db.isClosed() {
		return ErrDatabaseClosed
	}
	vectorStr := fmt.Sprintf("[%s]", floatsToString(vector))

	var metadataJSON []byte
	var err error
	if metadata != nil {
		metadataJSON, err = json.Marshal(metadata)
		if err != nil {
			return err
		}
	}

	// Tag the stored vector with the REQUEST tenant (Red LOW-2), not the static
	// config tenant, so a shared PostgresDB scoping by ctx stores it under the
	// right tenant.
	var tenantID *string
	if tenant := db.tenantFor(ctx); tenant != "" {
		tenantID = &tenant
	}

	_, err = db.db.ExecContext(ctx, `
		INSERT INTO `+db.vectorsTable()+` (id, kind, tenant_id, embedding, metadata, created_at)
		VALUES ($1, $2, $3, $4::vector, $5, NOW())
		ON CONFLICT (id) DO UPDATE SET
			embedding = EXCLUDED.embedding,
			metadata = EXCLUDED.metadata
	`, id, kind, tenantID, vectorStr, metadataJSON)

	return err
}

// NewKey creates a new key
func (db *PostgresDB) NewKey(kind string, stringID string, intID int64, parent Key) Key {
	return &postgresKey{
		kind:      kind,
		stringID:  stringID,
		intID:     intID,
		parent:    parent,
		namespace: db.config.TenantID,
	}
}

// NewIncompleteKey creates a key that will be assigned an ID on Put
func (db *PostgresDB) NewIncompleteKey(kind string, parent Key) Key {
	return &postgresKey{
		kind:       kind,
		parent:     parent,
		namespace:  db.config.TenantID,
		incomplete: true,
	}
}

// AllocateIDs pre-allocates entity IDs
func (db *PostgresDB) AllocateIDs(kind string, parent Key, n int) ([]Key, error) {
	keys := make([]Key, n)
	for i := 0; i < n; i++ {
		keys[i] = &postgresKey{
			kind:      kind,
			stringID:  generateID(),
			parent:    parent,
			namespace: db.config.TenantID,
		}
	}
	return keys, nil
}

// RunInTransaction executes a function within a transaction.
// Because every statement in postgresTransaction explicitly qualifies the tenant
// schema when Schema is set, aborted transactions, errors, cancellations, and
// timeouts leave zero session-level search_path state on the pooled connection.
func (db *PostgresDB) RunInTransaction(ctx context.Context, fn func(tx Transaction) error, opts *TransactionOptions) error {
	if db.isClosed() {
		return ErrDatabaseClosed
	}
	var sqlOpts *sql.TxOptions
	if opts != nil {
		sqlOpts = &sql.TxOptions{ReadOnly: opts.ReadOnly}
		switch opts.Isolation {
		case IsolationReadUncommitted:
			sqlOpts.Isolation = sql.LevelReadUncommitted
		case IsolationReadCommitted:
			sqlOpts.Isolation = sql.LevelReadCommitted
		case IsolationRepeatableRead:
			sqlOpts.Isolation = sql.LevelRepeatableRead
		case IsolationSerializable:
			sqlOpts.Isolation = sql.LevelSerializable
		}
	}

	sqlTx, err := db.db.BeginTx(ctx, sqlOpts)
	if err != nil {
		return err
	}
	defer sqlTx.Rollback()

	tx := &postgresTransaction{
		db:     db,
		tx:     sqlTx,
		tenant: db.tenantFor(ctx),
	}

	if err := fn(tx); err != nil {
		return err
	}

	return sqlTx.Commit()
}

// rowKey is the key of a row a query read, as the key it was written under: an
// id that is a positive integer was written by an integer key (Encode renders one
// in decimal), so it reads back as that integer key, and the model above encodes
// it to the same hashid its Create answered. The SQLite store reads ids the same
// way (sqliteIterator.Next). Read as a string key instead, a row loaded by query
// reported its decimal id where a row created or got by key reported its hashid,
// and a GetById of the decimal id missed the row.
func rowKey(kind, id, namespace string) *postgresKey {
	if n, err := strconv.ParseInt(id, 10, 64); err == nil && n > 0 {
		return &postgresKey{kind: kind, intID: n, namespace: namespace}
	}
	return &postgresKey{kind: kind, stringID: id, namespace: namespace}
}

// postgresKey implements the Key interface
type postgresKey struct {
	kind       string
	stringID   string
	intID      int64
	parent     Key
	namespace  string
	incomplete bool
}

func (k *postgresKey) Kind() string      { return k.kind }
func (k *postgresKey) StringID() string  { return k.stringID }
func (k *postgresKey) IntID() int64      { return k.intID }
func (k *postgresKey) Parent() Key       { return k.parent }
func (k *postgresKey) Namespace() string { return k.namespace }
func (k *postgresKey) Incomplete() bool  { return k.incomplete }

func (k *postgresKey) Encode() string {
	if k.stringID != "" {
		return k.stringID
	}
	if k.intID != 0 {
		return strconv.FormatInt(k.intID, 10)
	}
	if k.incomplete {
		k.stringID = generateID()
		k.incomplete = false
	}
	return k.stringID
}

func (k *postgresKey) Equal(other Key) bool {
	if other == nil {
		return false
	}
	return k.Kind() == other.Kind() && k.Encode() == other.Encode()
}

// postgresTransaction implements Transaction. tenant is resolved ONCE from the
// RunInTransaction ctx (the caller org) and scopes every op in the tx, so a
// transaction can never read or write across tenants (Red CRIT-2).
type postgresTransaction struct {
	db     *PostgresDB
	tx     *sql.Tx
	tenant string
}

func (t *postgresTransaction) Get(key Key, dst interface{}) error {
	row := t.tx.QueryRow(t.db.sqlGet, key.Encode(), key.Kind(), t.tenant)

	var data []byte
	if err := row.Scan(&data); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNoSuchEntity
		}
		return err
	}

	if err := unmarshalForDB(data, dst); err != nil {
		return err
	}
	callPostLoad(reflect.ValueOf(dst))
	return nil
}

func (t *postgresTransaction) Put(key Key, src interface{}) (Key, error) {
	data, err := encodeRow(src)
	if err != nil {
		return nil, err
	}

	var parentID *string
	if p := key.Parent(); p != nil {
		id := p.Encode()
		parentID = &id
	}

	_, err = t.tx.Exec(t.db.sqlPut, key.Encode(), key.Kind(), t.tenant, parentID, data)

	return key, err
}

func (t *postgresTransaction) Delete(key Key) error {
	_, err := t.tx.Exec(t.db.sqlDel, key.Encode(), key.Kind(), t.tenant)
	return err
}

func (t *postgresTransaction) Query(kind string) Query {
	return &postgresQuery{
		db:       t.db,
		kind:     kind,
		tenantID: t.tenant,
		tx:       t.tx,
	}
}

// postgresQuery implements Query for PostgreSQL
type postgresQuery struct {
	db       *PostgresDB
	tx       *sql.Tx
	kind     string
	tenantID string

	filters     []queryFilter
	orders      []queryOrder
	projections []string
	ancestor    Key
	limit       int
	offset      int
	distinct    bool
}

// tenantColumn is the column the query scopes by: the store's, tenant_id when it has none.
func (q *postgresQuery) tenantColumn() string {
	if q.db == nil || q.db.tenantCol == "" {
		return "tenant_id"
	}
	return q.db.tenantCol
}

func (q *postgresQuery) Filter(filterStr string, value interface{}) Query {
	field, op := parseFilterString(filterStr)
	return q.FilterField(field, op, value)
}

func (q *postgresQuery) FilterField(fieldPath string, op string, value interface{}) Query {
	newQ := q.clone()
	newQ.filters = append(newQ.filters, queryFilter{
		field: fieldPath,
		op:    normalizeOp(op),
		value: value,
	})
	return newQ
}

func (q *postgresQuery) Order(fieldPath string) Query {
	newQ := q.clone()
	if strings.HasPrefix(fieldPath, "-") {
		newQ.orders = append(newQ.orders, queryOrder{
			field: strings.TrimPrefix(fieldPath, "-"),
			desc:  true,
		})
	} else {
		newQ.orders = append(newQ.orders, queryOrder{field: fieldPath})
	}
	return newQ
}

func (q *postgresQuery) OrderDesc(fieldPath string) Query {
	newQ := q.clone()
	newQ.orders = append(newQ.orders, queryOrder{field: fieldPath, desc: true})
	return newQ
}

func (q *postgresQuery) Limit(limit int) Query {
	newQ := q.clone()
	newQ.limit = limit
	return newQ
}

func (q *postgresQuery) Offset(offset int) Query {
	newQ := q.clone()
	newQ.offset = offset
	return newQ
}

func (q *postgresQuery) Project(fieldNames ...string) Query {
	newQ := q.clone()
	newQ.projections = append(newQ.projections, fieldNames...)
	return newQ
}

func (q *postgresQuery) Distinct() Query {
	newQ := q.clone()
	newQ.distinct = true
	return newQ
}

func (q *postgresQuery) Ancestor(ancestor Key) Query {
	newQ := q.clone()
	newQ.ancestor = ancestor
	return newQ
}

func (q *postgresQuery) Start(cursor Cursor) Query {
	// PostgreSQL uses OFFSET for pagination
	return q
}

func (q *postgresQuery) End(cursor Cursor) Query {
	return q
}

func (q *postgresQuery) GetAll(ctx context.Context, dst interface{}) ([]Key, error) {
	query, args := q.buildSQL(q.db.tenantFor(ctx))

	var rows *sql.Rows
	var err error

	if q.tx != nil {
		rows, err = q.tx.QueryContext(ctx, query, args...)
	} else {
		rows, err = q.db.db.QueryContext(ctx, query, args...)
	}

	if err != nil {
		return nil, err
	}
	defer rows.Close()

	dstVal := reflect.ValueOf(dst)
	if dstVal.Kind() != reflect.Ptr || dstVal.Elem().Kind() != reflect.Slice {
		return nil, errors.New("db: dst must be a pointer to a slice")
	}

	sliceVal := dstVal.Elem()
	elemType := sliceVal.Type().Elem()
	isPointer := elemType.Kind() == reflect.Ptr
	if isPointer {
		elemType = elemType.Elem()
	}

	initCap := 0
	if q.limit > 0 {
		initCap = min(q.limit, 256)
		if sliceVal.Cap()-sliceVal.Len() < initCap {
			grown := reflect.MakeSlice(sliceVal.Type(), sliceVal.Len(), sliceVal.Len()+initCap)
			reflect.Copy(grown, sliceVal)
			sliceVal = grown
		}
	}
	postLoad := getPostLoadInvoker(reflect.PointerTo(elemType))

	var keys []Key
	if initCap > 0 {
		keys = make([]Key, 0, initCap)
	}
	for rows.Next() {
		var id string
		var data []byte

		if err := rows.Scan(&id, &data); err != nil {
			return nil, err
		}

		elem := reflect.New(elemType)
		if err := unmarshalForDB(data, elem.Interface()); err != nil {
			return nil, err
		}
		if postLoad != nil {
			args := [2]reflect.Value{elem, postLoad.zeroArg}
			postLoad.fn.Call(args[:])
		}

		if isPointer {
			sliceVal = reflect.Append(sliceVal, elem)
		} else {
			sliceVal = reflect.Append(sliceVal, elem.Elem())
		}

		keys = append(keys, rowKey(q.kind, id, q.tenantID))
	}

	dstVal.Elem().Set(sliceVal)
	return keys, rows.Err()
}

func (q *postgresQuery) First(ctx context.Context, dst interface{}) (Key, error) {
	limitedQ := q.Limit(1).(*postgresQuery)
	query, args := limitedQ.buildSQL(q.db.tenantFor(ctx))

	var row *sql.Row
	if q.tx != nil {
		row = q.tx.QueryRowContext(ctx, query, args...)
	} else {
		row = q.db.db.QueryRowContext(ctx, query, args...)
	}

	var id string
	var data []byte

	if err := row.Scan(&id, &data); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNoSuchEntity
		}
		return nil, err
	}

	if err := unmarshalForDB(data, dst); err != nil {
		return nil, err
	}
	callPostLoad(reflect.ValueOf(dst))

	return rowKey(q.kind, id, q.tenantID), nil
}

func (q *postgresQuery) entitiesTable() string {
	if q.db == nil {
		return "_entities"
	}
	return q.db.entitiesTable()
}

func (q *postgresQuery) Count(ctx context.Context) (int, error) {
	var sb strings.Builder
	sb.Grow(96 + len(q.filters)*48)
	sb.WriteString(`SELECT COUNT(*) FROM `)
	sb.WriteString(q.entitiesTable())
	sb.WriteString(` WHERE kind = $1 AND deleted = FALSE`)
	args := make([]interface{}, 1, 2+len(q.filters)+1)
	args[0] = q.kind
	args = q.appendWhere(&sb, q.db.tenantFor(ctx), args)

	var row *sql.Row
	if q.tx != nil {
		row = q.tx.QueryRowContext(ctx, sb.String(), args...)
	} else {
		row = q.db.db.QueryRowContext(ctx, sb.String(), args...)
	}

	var count int
	err := row.Scan(&count)
	return count, err
}

func (q *postgresQuery) Keys(ctx context.Context) ([]Key, error) {
	var sb strings.Builder
	sb.Grow(128 + len(q.filters)*48 + len(q.orders)*32)
	sb.WriteString(`SELECT id FROM `)
	sb.WriteString(q.entitiesTable())
	sb.WriteString(` WHERE kind = $1 AND deleted = FALSE`)
	args := make([]interface{}, 1, 2+len(q.filters)+1)
	args[0] = q.kind
	args = q.appendWhere(&sb, q.db.tenantFor(ctx), args)
	q.appendOrderBy(&sb)
	q.appendLimitOffset(&sb)

	var rows *sql.Rows
	var err error

	if q.tx != nil {
		rows, err = q.tx.QueryContext(ctx, sb.String(), args...)
	} else {
		rows, err = q.db.db.QueryContext(ctx, sb.String(), args...)
	}

	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var keys []Key
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		keys = append(keys, rowKey(q.kind, id, q.tenantID))
	}

	return keys, rows.Err()
}

func (q *postgresQuery) Run(ctx context.Context) Iterator {
	query, args := q.buildSQL(q.db.tenantFor(ctx))

	var rows *sql.Rows
	var err error

	if q.tx != nil {
		rows, err = q.tx.QueryContext(ctx, query, args...)
	} else {
		rows, err = q.db.db.QueryContext(ctx, query, args...)
	}

	return &postgresIterator{
		rows:      rows,
		err:       err,
		kind:      q.kind,
		namespace: q.tenantID,
	}
}

func (q *postgresQuery) buildSQL(tenant string) (string, []interface{}) {
	var sb strings.Builder
	sb.Grow(128 + len(q.filters)*48 + len(q.orders)*32)
	if q.distinct {
		sb.WriteString(`SELECT DISTINCT id, data FROM `)
	} else {
		sb.WriteString(`SELECT id, data FROM `)
	}
	sb.WriteString(q.entitiesTable())
	sb.WriteString(` WHERE kind = $1 AND deleted = FALSE`)

	args := make([]interface{}, 1, 2+len(q.filters)+1)
	args[0] = q.kind
	args = q.appendWhere(&sb, tenant, args)
	q.appendOrderBy(&sb)
	q.appendLimitOffset(&sb)
	return sb.String(), args
}

// buildWhere scopes the query to `tenant` — the caller org (per-org isolation),
// resolved from the request ctx by the executor. The tenant filter is ALWAYS
// applied (even for the empty/default tenant, which matches tenant_id = ”), so
// a list/count/keys scan can never enumerate another tenant's rows (Red CRIT-2).
func (q *postgresQuery) buildWhere(tenant string) (string, []interface{}) {
	var sb strings.Builder
	args := make([]interface{}, 0, 1+len(q.filters)+1)
	args = q.appendWhere(&sb, tenant, args)
	return sb.String(), args
}

func (q *postgresQuery) appendWhere(sb *strings.Builder, tenant string, args []interface{}) []interface{} {
	var numBuf [24]byte
	argNum := 2 // $1 is kind

	// Tenant filter — always present.
	sb.WriteString(" AND ")
	sb.WriteString(q.tenantColumn())
	sb.WriteString(" = $")
	sb.Write(strconv.AppendInt(numBuf[:0], int64(argNum), 10))
	args = append(args, tenant)
	argNum++

	// Ancestor filter
	if q.ancestor != nil {
		sb.WriteString(" AND parent_id = $")
		sb.Write(strconv.AppendInt(numBuf[:0], int64(argNum), 10))
		args = append(args, q.ancestor.Encode())
		argNum++
	}

	// Field filters using JSONB operators
	// Go Filter() calls use PascalCase field names (e.g., "DestinationKind"),
	// but JSON tags use camelCase (e.g., "destinationKind"). Convert first char to lower.
	for _, f := range q.filters {
		// A filter that cannot be expressed matches nothing. Dropping it would
		// WIDEN the result set, so an unrepresentable field fails closed.
		if !validFieldPath(f.field) {
			sb.WriteString(" AND 1 = 0")
			continue
		}
		jsonField := lowercaseFirst(f.field)
		// A false or a 0 matches a row that does not state the field, as SQLite's
		// does (sqliteQuery.buildWhere): a row written before this codec left a zero
		// out (omitempty).
		if f.op == "=" {
			switch v := f.value.(type) {
			case bool:
				if !v {
					sb.WriteString(" AND COALESCE(data->>'")
					sb.WriteString(jsonField)
					sb.WriteString("', 'false') = 'false'")
					continue
				}
			case int:
				if v == 0 {
					sb.WriteString(" AND COALESCE(data->>'")
					sb.WriteString(jsonField)
					sb.WriteString("', '0') = '0'")
					continue
				}
			}
		}
		arg := appendCompare(sb, jsonField, f.op, f.value, argNum)
		args = append(args, arg)
		argNum++
	}

	return args
}

func appendCompare(sb *strings.Builder, field, op string, v any, n int) any {
	var numBuf [24]byte
	if b, ok := v.(bool); ok {
		sb.WriteString(" AND data->>'")
		sb.WriteString(field)
		sb.WriteString("' ")
		sb.WriteString(op)
		sb.WriteString(" $")
		sb.Write(strconv.AppendInt(numBuf[:0], int64(n), 10))
		return strconv.FormatBool(b)
	}
	if num, ok := number(v); ok {
		sb.WriteString(" AND CASE WHEN jsonb_typeof(data->'")
		sb.WriteString(field)
		sb.WriteString("') = 'number' THEN (data->>'")
		sb.WriteString(field)
		sb.WriteString("')::numeric END ")
		sb.WriteString(op)
		sb.WriteString(" $")
		sb.Write(strconv.AppendInt(numBuf[:0], int64(n), 10))
		return num
	}
	sb.WriteString(" AND data->>'")
	sb.WriteString(field)
	sb.WriteString("' ")
	sb.WriteString(op)
	sb.WriteString(" $")
	sb.Write(strconv.AppendInt(numBuf[:0], int64(n), 10))
	return v
}

// compare is the condition that holds field against v, and the argument that carries
// v. data->>'f' is text, which pgx will not bind a number or a bool to, and which
// orders "10" before "9": a number compares as a number (a row whose field is not one
// reads NULL and matches nothing) and a bool as its text.
func compare(field, text, op string, v any, n int) (string, any) {
	if b, ok := v.(bool); ok {
		return fmt.Sprintf("%s %s $%d", text, op, n), strconv.FormatBool(b)
	}
	if num, ok := number(v); ok {
		return fmt.Sprintf("CASE WHEN jsonb_typeof(data->'%s') = 'number' THEN (%s)::numeric END %s $%d", field, text, op, n), num
	}
	return fmt.Sprintf("%s %s $%d", text, op, n), v
}

// number is v as int64 or float64 when it is a Go number, else false.
func number(v any) (any, bool) {
	switch x := v.(type) {
	case string, bool, nil:
		return nil, false
	case int:
		return int64(x), true
	case int64:
		return x, true
	case int32:
		return int64(x), true
	case int16:
		return int64(x), true
	case int8:
		return int64(x), true
	case uint:
		if uint64(x) <= math.MaxInt64 {
			return int64(x), true
		}
		return strconv.FormatUint(uint64(x), 10), true
	case uint64:
		if x <= math.MaxInt64 {
			return int64(x), true
		}
		return strconv.FormatUint(x, 10), true
	case uint32:
		return int64(x), true
	case uint16:
		return int64(x), true
	case uint8:
		return int64(x), true
	case float64:
		return x, true
	case float32:
		return float64(x), true
	}
	r := reflect.ValueOf(v)
	switch r.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return r.Int(), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if u := r.Uint(); u <= math.MaxInt64 {
			return int64(u), true
		}
		return strconv.FormatUint(r.Uint(), 10), true
	case reflect.Float32, reflect.Float64:
		return r.Float(), true
	}
	return nil, false
}

func (q *postgresQuery) buildOrderBy() string {
	var sb strings.Builder
	q.appendOrderBy(&sb)
	return sb.String()
}

func (q *postgresQuery) appendOrderBy(sb *strings.Builder) {
	if len(q.orders) == 0 {
		return
	}

	wrote := 0
	for _, o := range q.orders {
		// A rejected sort field is dropped rather than erroring; see the SQLite
		// buildOrderBy for why the sort order is safe to fall back on.
		if !validFieldPath(o.field) {
			continue
		}
		if wrote == 0 {
			sb.WriteString(" ORDER BY ")
		} else {
			sb.WriteString(", ")
		}
		sb.WriteString("data->>'")
		sb.WriteString(lowercaseFirst(o.field))
		if o.desc {
			sb.WriteString("' DESC")
		} else {
			sb.WriteString("' ASC")
		}
		wrote++
	}
}

func (q *postgresQuery) buildLimitOffset() string {
	var sb strings.Builder
	q.appendLimitOffset(&sb)
	return sb.String()
}

func (q *postgresQuery) appendLimitOffset(sb *strings.Builder) {
	var buf [24]byte
	if q.limit > 0 {
		sb.WriteString(" LIMIT ")
		sb.Write(strconv.AppendInt(buf[:0], int64(q.limit), 10))
	}
	if q.offset > 0 {
		sb.WriteString(" OFFSET ")
		sb.Write(strconv.AppendInt(buf[:0], int64(q.offset), 10))
	}
}

func (q *postgresQuery) clone() *postgresQuery {
	newQ := *q
	if len(q.filters) > 0 {
		newQ.filters = append(make([]queryFilter, 0, len(q.filters)+1), q.filters...)
	}
	if len(q.orders) > 0 {
		newQ.orders = append(make([]queryOrder, 0, len(q.orders)+1), q.orders...)
	}
	if len(q.projections) > 0 {
		newQ.projections = append(make([]string, 0, len(q.projections)+1), q.projections...)
	}
	return &newQ
}

// postgresIterator implements Iterator
type postgresIterator struct {
	rows      *sql.Rows
	err       error
	kind      string
	namespace string
	offset    int
}

func (it *postgresIterator) Next(dst interface{}) (Key, error) {
	if it.err != nil {
		return nil, it.err
	}

	if it.rows == nil || !it.rows.Next() {
		if it.rows != nil {
			if err := it.rows.Err(); err != nil {
				return nil, err
			}
		}
		return nil, ErrDone
	}

	var id string
	var data []byte

	if err := it.rows.Scan(&id, &data); err != nil {
		return nil, err
	}

	if err := unmarshalForDB(data, dst); err != nil {
		return nil, err
	}
	callPostLoad(reflect.ValueOf(dst))

	it.offset++

	return rowKey(it.kind, id, it.namespace), nil
}

func (it *postgresIterator) Cursor() (Cursor, error) {
	return &sqliteCursor{
		id:     strconv.Itoa(it.offset),
		offset: it.offset,
	}, nil
}

// Close releases the underlying *sql.Rows and returns its pooled connection to
// the pool. A caller that stops iterating before exhaustion (e.g. Query.First
// reads a single row on a Limit(1) query and never drains the iterator) MUST
// Close, or database/sql keeps the connection checked out until ConnMaxLifetime
// — a leak that starves MaxOpenConns and makes every subsequent query block in
// (*DB).conn until its context deadline.
func (it *postgresIterator) Close() error {
	if it.rows != nil {
		return it.rows.Close()
	}
	return nil
}

// floatsToString converts a float slice to comma-separated string
func floatsToString(v []float32) string {
	strs := make([]string, len(v))
	for i, f := range v {
		strs[i] = fmt.Sprintf("%f", f)
	}
	return strings.Join(strs, ",")
}
