package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"

	_ "github.com/lib/pq" // PostgreSQL driver
)

// Get retrieves an entity by key, scoped to the ctx tenant. A row written by
// another tenant with the SAME id+kind is invisible here (Red CRIT-2).
func (db *SQLDB) Get(ctx context.Context, key Key, dst interface{}) error {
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
func (db *SQLDB) Put(ctx context.Context, key Key, src interface{}) (Key, error) {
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
func (db *SQLDB) Swap(ctx context.Context, key Key, prev string, src interface{}) (bool, error) {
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
func (db *SQLDB) Delete(ctx context.Context, key Key) error {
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
func (db *SQLDB) GetMulti(ctx context.Context, keys []Key, dst interface{}) error {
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
	results := make(map[string][]byte, len(keys))
	for rows.Next() {
		var id string
		var data []byte
		if err := rows.Scan(&id, &data); err != nil {
			return err
		}
		results[id] = data
	}
	if err := rows.Err(); err != nil {
		return err
	}

	// Unmarshal into destination slice
	dstVal := reflect.ValueOf(dst)
	if dstVal.Kind() != reflect.Ptr || dstVal.Elem().Kind() != reflect.Slice {
		return errors.New("db: dst must be a pointer to a slice")
	}

	sliceVal := dstVal.Elem()
	elemType := sliceVal.Type().Elem()
	elemIsPtr := elemType.Kind() == reflect.Ptr
	baseType := elemType
	if elemIsPtr {
		baseType = elemType.Elem()
	}
	postLoad := getPostLoadInvoker(reflect.PointerTo(baseType))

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
			elem := reflect.New(baseType)
			if err := unmarshalForDB(data, elem.Interface()); err != nil {
				return err
			}
			if postLoad != nil {
				args := [2]reflect.Value{elem, postLoad.zeroArg}
				postLoad.fn.Call(args[:])
			}
			if elemIsPtr {
				sliceVal.Index(i).Set(elem)
			} else {
				sliceVal.Index(i).Set(elem.Elem())
			}
		}
		return nil
	}

	if sliceVal.Cap()-sliceVal.Len() < len(keys) {
		grown := reflect.MakeSlice(sliceVal.Type(), sliceVal.Len(), sliceVal.Len()+len(keys))
		reflect.Copy(grown, sliceVal)
		sliceVal = grown
	}

	for _, k := range keys {
		data, ok := results[k.Encode()]
		if !ok {
			sliceVal = reflect.Append(sliceVal, reflect.Zero(elemType))
			continue
		}

		elem := reflect.New(baseType)
		if err := unmarshalForDB(data, elem.Interface()); err != nil {
			return err
		}
		if postLoad != nil {
			args := [2]reflect.Value{elem, postLoad.zeroArg}
			postLoad.fn.Call(args[:])
		}
		if elemIsPtr {
			sliceVal = reflect.Append(sliceVal, elem)
		} else {
			sliceVal = reflect.Append(sliceVal, elem.Elem())
		}
	}

	dstVal.Elem().Set(sliceVal)
	return nil
}

// PutMulti stores multiple entities
func (db *SQLDB) PutMulti(ctx context.Context, keys []Key, src interface{}) ([]Key, error) {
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
func (db *SQLDB) DeleteMulti(ctx context.Context, keys []Key) error {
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
func (db *SQLDB) Query(kind string) Query {
	return &sqlQuery{
		db:       db,
		kind:     kind,
		tenantID: db.config.TenantID,
	}
}

// VectorSearch performs similarity search using pgvector
func (db *SQLDB) VectorSearch(ctx context.Context, opts *VectorSearchOptions) ([]VectorResult, error) {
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
func (db *SQLDB) PutVector(ctx context.Context, kind string, id string, vector []float32, metadata map[string]interface{}) error {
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
	// config tenant, so a shared SQLDB scoping by ctx stores it under the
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
func (db *SQLDB) NewKey(kind string, stringID string, intID int64, parent Key) Key {
	return &postgresKey{
		kind:      kind,
		stringID:  stringID,
		intID:     intID,
		parent:    parent,
		namespace: db.config.TenantID,
	}
}

// NewIncompleteKey creates a key that will be assigned an ID on Put
func (db *SQLDB) NewIncompleteKey(kind string, parent Key) Key {
	return &postgresKey{
		kind:       kind,
		parent:     parent,
		namespace:  db.config.TenantID,
		incomplete: true,
	}
}

// AllocateIDs pre-allocates entity IDs
func (db *SQLDB) AllocateIDs(kind string, parent Key, n int) ([]Key, error) {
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
func (db *SQLDB) RunInTransaction(ctx context.Context, fn func(tx Transaction) error, opts *TransactionOptions) error {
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
	db     *SQLDB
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
	return &sqlQuery{
		db:       t.db,
		kind:     kind,
		tenantID: t.tenant,
		tx:       t.tx,
	}
}
