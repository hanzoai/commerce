package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	// The "sqlite" driver is registered by github.com/hanzoai/sqlite (imported by
	// db/encryption.go) — mattn/SQLCipher under CGO, pure-Go modernc under
	// CGO_ENABLED=0. It is the ONE sqlite backend; commerce imports no mattn or
	// modernc driver directly. Open via encDriverDSN, never a raw driver name.
)

// SQLiteDBConfig holds configuration for a SQLite database
type SQLiteDBConfig struct {
	// Path to the SQLite database file
	Path string

	// Config for SQLite options
	Config SQLiteConfig

	// EnableVectorSearch enables sqlite-vec extension
	EnableVectorSearch bool

	// VectorDimensions for embeddings
	VectorDimensions int

	// TenantID for this database (userID or orgID)
	TenantID string

	// TenantType is "user" or "org"
	TenantType string

	// MasterKey is the 32-byte KMS-sourced master key. When non-nil the file is
	// opened SQLCipher-encrypted at rest, under a key DERIVED from it and this
	// tenant's namespace (cek.DeriveKey). Nil means unencrypted (dev/CI). Set once
	// by the Manager from COMMERCE_KMS_MASTER_KEY — see encryption.go.
	MasterKey []byte
}

// SQLiteDB implements the DB interface using SQLite
type SQLiteDB struct {
	// Key minting, shared verbatim with the registry-backed handle.
	tenantKeys

	config *SQLiteDBConfig

	// Concurrent connection for reads
	readDB *sql.DB

	// Serial connection for writes (prevents SQLITE_BUSY)
	writeDB *sql.DB

	// Prepared hot-path statements
	stmtGet       *sql.Stmt
	stmtGetNoKind *sql.Stmt
	stmtPut       *sql.Stmt
	stmtDel       *sql.Stmt

	// Mutex for write operations
	writeMu sync.Mutex

	// Schema cache
	schemas     map[string]*tableSchema
	schemasMu   sync.RWMutex
	schemaSetup sync.Once

	// Closed flag
	closed bool
	mu     sync.RWMutex

	// encrypted reports whether this file is SQLCipher-encrypted at rest.
	encrypted bool
}

// tableSchema holds cached schema information
type tableSchema struct {
	columns map[string]columnInfo
	indexes []string
}

type columnInfo struct {
	name       string
	sqlType    string
	primaryKey bool
	nullable   bool
}

// NewSQLiteDB creates a new SQLite database connection
func NewSQLiteDB(cfg *SQLiteDBConfig) (*SQLiteDB, error) {
	if cfg == nil {
		return nil, errors.New("db: SQLiteDBConfig is required")
	}

	// Ensure directory exists
	dir := filepath.Dir(cfg.Path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, fmt.Errorf("db: failed to create directory %s: %w", dir, err)
	}

	// Resolve the at-rest encryption key for this tenant. When a master key is
	// configured, derive this tenant's file key from it; otherwise key stays nil
	// and the file is opened as plaintext (dev/CI). Derivation is pure, but the
	// read and write connections MUST key the same file identically, so it is done
	// once here and reused for both.
	var key []byte
	if cfg.MasterKey != nil {
		k, err := tenantKey(cfg.MasterKey, cfg.TenantType, cfg.TenantID)
		if err != nil {
			return nil, fmt.Errorf("db: derive encryption key for tenant %q: %w", cfg.TenantID, err)
		}
		key = k
		defer zeroBytes(key) // SQLCipher copies the key into its own state at Open
	}

	driverName, dsn := encDriverDSN(cfg.Path, key, cfg.Config)

	// Open read connection (concurrent)
	readDB, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, fmt.Errorf("db: failed to open read connection: %w", err)
	}

	readDB.SetMaxOpenConns(cfg.Config.MaxOpenConns)
	readDB.SetMaxIdleConns(cfg.Config.MaxIdleConns)

	// Open write connection (single, serialized)
	writeDB, err := sql.Open(driverName, dsn)
	if err != nil {
		readDB.Close()
		return nil, fmt.Errorf("db: failed to open write connection: %w", err)
	}

	writeDB.SetMaxOpenConns(1)
	writeDB.SetMaxIdleConns(1)

	db := &SQLiteDB{
		tenantKeys: tenantKeys(cfg.TenantID),
		config:     cfg,
		readDB:     readDB,
		writeDB:    writeDB,
		schemas:    make(map[string]*tableSchema),
		encrypted:  key != nil,
	}

	// Initialize base schema
	if err := db.initSchema(); err != nil {
		db.Close()
		return nil, fmt.Errorf("db: failed to initialize schema: %w", err)
	}

	// Prepare hot-path statements (non-fatal fallback to ad-hoc exec if prepare fails)
	db.prepareStatements()

	// Load sqlite-vec if enabled
	if cfg.EnableVectorSearch {
		if err := db.initVectorSearch(); err != nil {
			// Non-fatal, just log and continue without vector search
			// In production, you'd want proper logging here
			fmt.Printf("Warning: sqlite-vec not available: %v\n", err)
		}
	}

	return db, nil
}

// baseSchemaDDL is the tenant store's base schema, applied on create. It is the
// ONE definition of what a fresh tenant store contains.
var baseSchemaDDL = []string{
	`CREATE TABLE IF NOT EXISTS _metadata (
		key TEXT PRIMARY KEY,
		value TEXT,
		updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
	)`,
	`CREATE TABLE IF NOT EXISTS _entities (
		id TEXT NOT NULL,
		kind TEXT NOT NULL,
		namespace TEXT NOT NULL DEFAULT '',
		parent_id TEXT,
		data JSON NOT NULL,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		deleted INTEGER DEFAULT 0,
		PRIMARY KEY (id, kind, namespace)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_entities_kind ON _entities(kind)`,
	`CREATE INDEX IF NOT EXISTS idx_entities_ns ON _entities(namespace)`,
	`CREATE INDEX IF NOT EXISTS idx_entities_parent ON _entities(parent_id)`,
	`CREATE INDEX IF NOT EXISTS idx_entities_deleted ON _entities(deleted)`,
	`CREATE INDEX IF NOT EXISTS idx_entities_ns_kind_id ON _entities (namespace, kind, id) WHERE deleted = 0`,
	`CREATE INDEX IF NOT EXISTS idx_entities_ns_kind_parent ON _entities (namespace, kind, parent_id) WHERE deleted = 0 AND parent_id IS NOT NULL`,
	// The named-counter table. See db.Sequencer.
	sequenceDDL,
}

// initSchema creates the base tables.
func (db *SQLiteDB) initSchema() error {
	db.writeMu.Lock()
	defer db.writeMu.Unlock()

	for _, stmt := range baseSchemaDDL {
		if _, err := db.writeDB.Exec(stmt); err != nil {
			return err
		}
	}
	// The credential guard travels with the table it protects — see guard.go.
	for _, stmt := range sqliteGuardDDL() {
		if _, err := db.writeDB.Exec(stmt); err != nil {
			return fmt.Errorf("credential guard: %w", err)
		}
	}
	return nil
}

// initVectorSearch initializes sqlite-vec extension
func (db *SQLiteDB) initVectorSearch() error {
	db.writeMu.Lock()
	defer db.writeMu.Unlock()

	// Try to load sqlite-vec extension
	// This requires the extension to be installed on the system
	_, err := db.writeDB.Exec(`SELECT load_extension('vec0')`)
	if err != nil {
		// Try alternative paths
		paths := []string{
			"vec0",
			"/usr/local/lib/sqlite-vec/vec0",
			"/usr/lib/sqlite-vec/vec0",
		}

		var loadErr error
		for _, path := range paths {
			_, loadErr = db.writeDB.Exec(fmt.Sprintf(`SELECT load_extension('%s')`, path))
			if loadErr == nil {
				break
			}
		}

		if loadErr != nil {
			return fmt.Errorf("failed to load sqlite-vec: %w", loadErr)
		}
	}

	// Create vectors table
	dims := db.config.VectorDimensions
	if dims == 0 {
		dims = 1536 // Default to OpenAI ada-002
	}

	_, err = db.writeDB.Exec(fmt.Sprintf(`
		CREATE VIRTUAL TABLE IF NOT EXISTS _vectors USING vec0(
			id TEXT PRIMARY KEY,
			kind TEXT,
			embedding FLOAT[%d],
			metadata JSON
		)
	`, dims))
	if err != nil {
		return fmt.Errorf("failed to create vectors table: %w", err)
	}

	return nil
}

// TenantID returns the tenant identifier
func (db *SQLiteDB) TenantID() string {
	return db.config.TenantID
}

// TenantType returns "user" or "org"
func (db *SQLiteDB) TenantType() string {
	return db.config.TenantType
}

// Encrypted reports whether this tenant file is SQLCipher-encrypted at rest.
func (db *SQLiteDB) Encrypted() bool {
	return db.encrypted
}

// prepareStatements prepares frequently-executed SQLite statements once at open.
func (db *SQLiteDB) prepareStatements() {
	if s, err := db.readDB.Prepare(`SELECT data FROM _entities WHERE id = ? AND kind = ? AND namespace = ? AND deleted = 0`); err == nil {
		db.stmtGet = s
	}
	if s, err := db.readDB.Prepare(`SELECT data FROM _entities WHERE id = ? AND namespace = ? AND deleted = 0 LIMIT 1`); err == nil {
		db.stmtGetNoKind = s
	}
	if s, err := db.writeDB.Prepare(`
		INSERT INTO _entities (id, kind, namespace, parent_id, data, updated_at)
		VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(id, kind, namespace) DO UPDATE SET
			parent_id = excluded.parent_id,
			data = excluded.data, updated_at = CURRENT_TIMESTAMP
	`); err == nil {
		db.stmtPut = s
	}
	if s, err := db.writeDB.Prepare(`
		UPDATE _entities SET deleted = 1, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND kind = ? AND namespace = ?
	`); err == nil {
		db.stmtDel = s
	}
}

// Close closes the database connections
func (db *SQLiteDB) Close() error {
	db.mu.Lock()
	defer db.mu.Unlock()

	if db.closed {
		return nil
	}
	db.closed = true

	for _, s := range []*sql.Stmt{db.stmtGet, db.stmtGetNoKind, db.stmtPut, db.stmtDel} {
		if s != nil {
			s.Close()
		}
	}

	var errs []error
	if err := db.readDB.Close(); err != nil {
		errs = append(errs, err)
	}
	if err := db.writeDB.Close(); err != nil {
		errs = append(errs, err)
	}

	if len(errs) > 0 {
		return errs[0]
	}
	return nil
}

// Get retrieves an entity by key
func (db *SQLiteDB) Get(ctx context.Context, key Key, dst any) error {
	if key == nil {
		return ErrInvalidKey
	}

	ns := getNamespace(ctx)

	var row *sql.Row
	if key.Kind() == "" {
		// Kind-less fallback: search by just ID and namespace
		if db.stmtGetNoKind != nil {
			row = db.stmtGetNoKind.QueryRowContext(ctx, key.Encode(), ns)
		} else {
			row = db.readDB.QueryRowContext(ctx,
				`SELECT data FROM _entities WHERE id = ? AND namespace = ? AND deleted = 0 LIMIT 1`,
				key.Encode(), ns)
		}
	} else {
		if db.stmtGet != nil {
			row = db.stmtGet.QueryRowContext(ctx, key.Encode(), key.Kind(), ns)
		} else {
			row = db.readDB.QueryRowContext(ctx,
				`SELECT data FROM _entities WHERE id = ? AND kind = ? AND namespace = ? AND deleted = 0`,
				key.Encode(), key.Kind(), ns)
		}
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
func (db *SQLiteDB) Put(ctx context.Context, key Key, src any) (Key, error) {
	if key == nil {
		return nil, ErrInvalidKey
	}

	data, err := marshalForDB(src)
	if err != nil {
		return nil, fmt.Errorf("db: failed to marshal entity: %w", err)
	}

	var parentID *string
	if p := key.Parent(); p != nil {
		id := p.Encode()
		parentID = &id
	}

	ns := getNamespace(ctx)

	db.writeMu.Lock()
	defer db.writeMu.Unlock()

	if db.stmtPut != nil {
		_, err = db.stmtPut.ExecContext(ctx, key.Encode(), key.Kind(), ns, parentID, data)
	} else {
		_, err = db.writeDB.ExecContext(ctx, `
			INSERT INTO _entities (id, kind, namespace, parent_id, data, updated_at)
			VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
			ON CONFLICT(id, kind, namespace) DO UPDATE SET
				parent_id = excluded.parent_id,
				data = excluded.data, updated_at = CURRENT_TIMESTAMP
		`, key.Encode(), key.Kind(), ns, parentID, data)
	}

	if err != nil {
		return nil, err
	}

	return key, nil
}

// Swap writes src under key only while the stored entity is the one the caller
// read (db.Swapper): its updatedAt still prev, or nothing stored when prev is "" —
// a deleted entity is nothing stored, so a swap writes it anew.
func (db *SQLiteDB) Swap(ctx context.Context, key Key, prev string, src any) (bool, error) {
	if key == nil {
		return false, ErrInvalidKey
	}
	data, err := marshalForDB(src)
	if err != nil {
		return false, fmt.Errorf("db: failed to marshal entity: %w", err)
	}
	var parentID *string
	if p := key.Parent(); p != nil {
		id := p.Encode()
		parentID = &id
	}
	ns := getNamespace(ctx)

	db.writeMu.Lock()
	defer db.writeMu.Unlock()

	var res sql.Result
	if prev == "" {
		res, err = db.writeDB.ExecContext(ctx, `
			INSERT INTO _entities (id, kind, namespace, parent_id, data, updated_at)
			VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
			ON CONFLICT(id, kind, namespace) DO UPDATE SET
				parent_id = excluded.parent_id, data = excluded.data,
				updated_at = CURRENT_TIMESTAMP, deleted = 0
			WHERE _entities.deleted = 1
		`, key.Encode(), key.Kind(), ns, parentID, data)
	} else {
		res, err = db.writeDB.ExecContext(ctx, `
			UPDATE _entities SET parent_id = ?, data = ?, updated_at = CURRENT_TIMESTAMP
			WHERE id = ? AND kind = ? AND namespace = ? AND deleted = 0
				AND json_extract(data, '$.updatedAt') = ?
		`, parentID, data, key.Encode(), key.Kind(), ns, prev)
	}
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// Delete removes an entity (soft delete)
func (db *SQLiteDB) Delete(ctx context.Context, key Key) error {
	if key == nil {
		return ErrInvalidKey
	}

	ns := getNamespace(ctx)

	db.writeMu.Lock()
	defer db.writeMu.Unlock()

	var err error
	if db.stmtDel != nil {
		_, err = db.stmtDel.ExecContext(ctx, key.Encode(), key.Kind(), ns)
	} else {
		_, err = db.writeDB.ExecContext(ctx, `
			UPDATE _entities SET deleted = 1, updated_at = CURRENT_TIMESTAMP
			WHERE id = ? AND kind = ? AND namespace = ?
		`, key.Encode(), key.Kind(), ns)
	}

	return err
}
