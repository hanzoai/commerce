package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"

	_ "github.com/lib/pq" // PostgreSQL driver
)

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
	startCursor *sqliteCursor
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
	if cursor == nil {
		return q
	}
	newQ := q.clone()
	if sc := parseCursorToken(cursor); sc != nil {
		if sc.keyset {
			newQ.startCursor = sc
			newQ.offset = 0
		} else if sc.offset > 0 {
			newQ.offset = sc.offset
		}
	}
	return newQ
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

	// Bound tuple keyset seek for (-CreatedAt, -__key__) queries matching
	// idx_entities_tenant_kind_created_id.
	if q.startCursor != nil && q.startCursor.keyset && q.hasCreatedAtIDDescOrder() {
		sb.WriteString(" AND (data->>'createdAt', id) < ($")
		sb.Write(strconv.AppendInt(numBuf[:0], int64(argNum), 10))
		sb.WriteString(", $")
		sb.Write(strconv.AppendInt(numBuf[:0], int64(argNum+1), 10))
		sb.WriteByte(')')
		args = append(args, q.startCursor.createdAt, q.startCursor.rowID)
		argNum += 2
	}

	return args
}

func (q *postgresQuery) hasCreatedAtIDDescOrder() bool {
	return len(q.orders) >= 2 &&
		strings.EqualFold(q.orders[0].field, "createdAt") && q.orders[0].desc &&
		q.orders[1].field == "__key__" && q.orders[1].desc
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
		if o.field == "__key__" {
			if o.desc {
				sb.WriteString("id DESC")
			} else {
				sb.WriteString("id ASC")
			}
		} else {
			sb.WriteString("data->>'")
			sb.WriteString(lowercaseFirst(o.field))
			if o.desc {
				sb.WriteString("' DESC")
			} else {
				sb.WriteString("' ASC")
			}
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
