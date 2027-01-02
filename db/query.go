package db

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"hanzo.ai/commerce/util/nscontext"
)

// sqliteQuery implements the Query interface for SQLite
type sqliteQuery struct {
	db   *SQLiteDB
	tx   *sql.Tx // Optional transaction context
	kind string
	ns   string // namespace for scoping queries

	// Query state
	filters     []queryFilter
	orders      []queryOrder
	projections []string
	ancestor    Key
	limit       int
	offset      int
	distinct    bool
	keysOnly    bool
	startCursor *sqliteCursor
	endCursor   *sqliteCursor
}

type queryFilter struct {
	field string
	op    string
	value any
}

type queryOrder struct {
	field string
	desc  bool
}

// getNamespace extracts the namespace from context.
func getNamespace(ctx context.Context) string {
	return nscontext.GetNamespace(ctx)
}

type postLoadInvoker struct {
	fn      reflect.Value
	zeroArg reflect.Value
}

var postLoadCache sync.Map // map[reflect.Type]*postLoadInvoker (nil entry = no Load method)

func getPostLoadInvoker(t reflect.Type) *postLoadInvoker {
	if cached, ok := postLoadCache.Load(t); ok {
		return cached.(*postLoadInvoker)
	}
	var inv *postLoadInvoker
	if m, ok := t.MethodByName("Load"); ok {
		mt := m.Type
		// Method expression receiver is In(0), parameter is In(1).
		if mt.NumIn() == 2 && mt.NumOut() == 1 {
			inv = &postLoadInvoker{
				fn:      m.Func,
				zeroArg: reflect.Zero(mt.In(1)),
			}
		}
	}
	actual, _ := postLoadCache.LoadOrStore(t, inv)
	return actual.(*postLoadInvoker)
}

// callPostLoad calls Load(nil) on the entity if it implements a Load method.
// This is needed because unmarshalForDB populates raw storage fields (e.g. State_,
// Metadata_) but does not call the model's Load() deserialization hook which
// deserializes those raw fields into their typed counterparts (State, Metadata maps).
func callPostLoad(v reflect.Value) {
	if !v.IsValid() {
		return
	}
	if v.Kind() != reflect.Ptr {
		if v.CanAddr() {
			v = v.Addr()
		} else {
			return
		}
	}
	inv := getPostLoadInvoker(v.Type())
	if inv == nil {
		return
	}
	// Call Load with a nil/zero value for the parameter type.
	// Commerce's PropertyLoadSaver.Load([]Property) handles nil gracefully.
	args := [2]reflect.Value{v, inv.zeroArg}
	inv.fn.Call(args[:])
}

// Filter adds a filter condition (format: "field=", "field>", etc.)
func (q *sqliteQuery) Filter(filterStr string, value any) Query {
	// Parse filter string like "Field=" or "Field>="
	field, op := parseFilterString(filterStr)
	return q.FilterField(field, op, value)
}

// FilterField adds a filter with explicit operator
func (q *sqliteQuery) FilterField(fieldPath string, op string, value any) Query {
	newQ := q.clone()
	newQ.filters = append(newQ.filters, queryFilter{
		field: fieldPath,
		op:    normalizeOp(op),
		value: value,
	})
	return newQ
}

// Order adds ascending order
func (q *sqliteQuery) Order(fieldPath string) Query {
	newQ := q.clone()
	// Handle "-field" syntax for descending
	if strings.HasPrefix(fieldPath, "-") {
		newQ.orders = append(newQ.orders, queryOrder{
			field: strings.TrimPrefix(fieldPath, "-"),
			desc:  true,
		})
	} else {
		newQ.orders = append(newQ.orders, queryOrder{
			field: fieldPath,
			desc:  false,
		})
	}
	return newQ
}

// OrderDesc adds descending order
func (q *sqliteQuery) OrderDesc(fieldPath string) Query {
	newQ := q.clone()
	newQ.orders = append(newQ.orders, queryOrder{
		field: fieldPath,
		desc:  true,
	})
	return newQ
}

// Limit sets the maximum number of results
func (q *sqliteQuery) Limit(limit int) Query {
	newQ := q.clone()
	newQ.limit = limit
	return newQ
}

// Offset sets the number of results to skip
func (q *sqliteQuery) Offset(offset int) Query {
	newQ := q.clone()
	newQ.offset = offset
	return newQ
}

// Project specifies which fields to return
func (q *sqliteQuery) Project(fieldNames ...string) Query {
	newQ := q.clone()
	newQ.projections = append(newQ.projections, fieldNames...)
	return newQ
}

// Distinct returns only distinct values
func (q *sqliteQuery) Distinct() Query {
	newQ := q.clone()
	newQ.distinct = true
	return newQ
}

// Ancestor filters by ancestor key
func (q *sqliteQuery) Ancestor(ancestor Key) Query {
	newQ := q.clone()
	newQ.ancestor = ancestor
	return newQ
}

// Start sets the cursor to start from
func (q *sqliteQuery) Start(cursor Cursor) Query {
	if cursor == nil {
		return q
	}
	newQ := q.clone()
	if c := parseCursorToken(cursor); c != nil {
		if c.keyset {
			newQ.startCursor = c
			newQ.offset = 0
		} else if c.offset > 0 {
			newQ.offset = c.offset
		}
	}
	return newQ
}

// End sets the cursor to end at
func (q *sqliteQuery) End(cursor Cursor) Query {
	newQ := q.clone()
	if c, ok := cursor.(*sqliteCursor); ok {
		newQ.endCursor = c
	}
	return newQ
}

// GetAll retrieves all matching entities
func (q *sqliteQuery) GetAll(ctx context.Context, dst any) ([]Key, error) {
	q.ns = getNamespace(ctx)

	if dst == nil {
		return q.Keys(ctx)
	}

	query, args := q.buildSQL()

	var rows *sql.Rows
	var err error

	if q.tx != nil {
		rows, err = q.tx.QueryContext(ctx, query, args...)
	} else {
		rows, err = q.db.readDB.QueryContext(ctx, query, args...)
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

		if intID, err2 := strconv.ParseInt(id, 10, 64); err2 == nil && intID > 0 {
			keys = append(keys, &sqliteKey{kind: q.kind, intID: intID, namespace: q.ns})
		} else {
			keys = append(keys, &sqliteKey{kind: q.kind, stringID: id, namespace: q.ns})
		}
	}

	dstVal.Elem().Set(sliceVal)
	return keys, rows.Err()
}

// First retrieves the first matching entity
func (q *sqliteQuery) First(ctx context.Context, dst any) (Key, error) {
	q.ns = getNamespace(ctx)

	limitedQ := q.Limit(1).(*sqliteQuery)
	query, args := limitedQ.buildSQL()

	var row *sql.Row
	if q.tx != nil {
		row = q.tx.QueryRowContext(ctx, query, args...)
	} else {
		row = q.db.readDB.QueryRowContext(ctx, query, args...)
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

	if intID, err2 := strconv.ParseInt(id, 10, 64); err2 == nil && intID > 0 {
		return &sqliteKey{kind: q.kind, intID: intID, namespace: q.ns}, nil
	}
	return &sqliteKey{kind: q.kind, stringID: id, namespace: q.ns}, nil
}

// Count returns the number of matching entities
func (q *sqliteQuery) Count(ctx context.Context) (int, error) {
	q.ns = getNamespace(ctx)

	var sb strings.Builder
	sb.Grow(96 + len(q.filters)*48)
	sb.WriteString(`SELECT COUNT(*) FROM _entities WHERE kind = ? AND namespace = ? AND deleted = 0`)
	args := make([]any, 2, 2+len(q.filters)+3)
	args[0] = q.kind
	args[1] = q.ns
	args = q.appendWhere(&sb, args)

	var row *sql.Row
	if q.tx != nil {
		row = q.tx.QueryRowContext(ctx, sb.String(), args...)
	} else {
		row = q.db.readDB.QueryRowContext(ctx, sb.String(), args...)
	}

	var count int
	err := row.Scan(&count)
	return count, err
}

// Keys returns only the keys of matching entities
func (q *sqliteQuery) Keys(ctx context.Context) ([]Key, error) {
	q.ns = getNamespace(ctx)

	var sb strings.Builder
	sb.Grow(128 + len(q.filters)*48 + len(q.orders)*40)
	sb.WriteString(`SELECT id FROM _entities WHERE kind = ? AND namespace = ? AND deleted = 0`)
	args := make([]any, 2, 2+len(q.filters)+3)
	args[0] = q.kind
	args[1] = q.ns
	args = q.appendWhere(&sb, args)
	q.appendOrderBy(&sb)
	q.appendLimitOffset(&sb)

	var rows *sql.Rows
	var err error

	if q.tx != nil {
		rows, err = q.tx.QueryContext(ctx, sb.String(), args...)
	} else {
		rows, err = q.db.readDB.QueryContext(ctx, sb.String(), args...)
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
		if intID, err2 := strconv.ParseInt(id, 10, 64); err2 == nil && intID > 0 {
			keys = append(keys, &sqliteKey{kind: q.kind, intID: intID, namespace: q.ns})
		} else {
			keys = append(keys, &sqliteKey{kind: q.kind, stringID: id, namespace: q.ns})
		}
	}

	return keys, rows.Err()
}

// Run returns an iterator over the results
func (q *sqliteQuery) Run(ctx context.Context) Iterator {
	q.ns = getNamespace(ctx)

	query, args := q.buildSQL()

	var rows *sql.Rows
	var err error

	if q.tx != nil {
		rows, err = q.tx.QueryContext(ctx, query, args...)
	} else {
		rows, err = q.db.readDB.QueryContext(ctx, query, args...)
	}

	return &sqliteIterator{
		rows:      rows,
		err:       err,
		kind:      q.kind,
		namespace: q.ns,
		offset:    0,
	}
}

// buildSQL constructs the SQL query
func (q *sqliteQuery) buildSQL() (string, []any) {
	var sb strings.Builder
	sb.Grow(128 + len(q.filters)*48 + len(q.orders)*40)
	if q.distinct {
		sb.WriteString(`SELECT DISTINCT id, data FROM _entities WHERE kind = ? AND namespace = ? AND deleted = 0`)
	} else {
		sb.WriteString(`SELECT id, data FROM _entities WHERE kind = ? AND namespace = ? AND deleted = 0`)
	}

	args := make([]any, 2, 2+len(q.filters)+3)
	args[0] = q.kind
	args[1] = q.ns
	args = q.appendWhere(&sb, args)
	q.appendOrderBy(&sb)
	q.appendLimitOffset(&sb)
	return sb.String(), args
}

// buildWhere constructs the WHERE clause
func (q *sqliteQuery) buildWhere() (string, []any) {
	var sb strings.Builder
	args := make([]any, 0, len(q.filters)+3)
	args = q.appendWhere(&sb, args)
	return sb.String(), args
}

func (q *sqliteQuery) appendWhere(sb *strings.Builder, args []any) []any {
	// Ancestor filter
	if q.ancestor != nil {
		sb.WriteString(" AND parent_id = ?")
		args = append(args, q.ancestor.Encode())
	}

	// Field filters - use JSON extraction
	for _, f := range q.filters {
		// A filter that cannot be expressed matches nothing. Dropping it would
		// WIDEN the result set — the opposite of what a filter is for — so an
		// unrepresentable field fails closed instead.
		if !validFieldPath(f.field) {
			sb.WriteString(" AND 1 = 0")
			continue
		}

		// Handle boolean false: omitempty fields may be absent (NULL in JSON),
		// so treat NULL as equivalent to false/0 for equality checks.
		if f.op == "=" {
			switch v := f.value.(type) {
			case bool:
				if !v {
					sb.WriteString(" AND COALESCE(json_extract(data, '$.")
					writeJSONFieldName(sb, f.field)
					sb.WriteString("'), 0) = ?")
					args = append(args, 0)
					continue
				}
			case int:
				if v == 0 {
					sb.WriteString(" AND COALESCE(json_extract(data, '$.")
					writeJSONFieldName(sb, f.field)
					sb.WriteString("'), 0) = ?")
					args = append(args, 0)
					continue
				}
			}
		}

		sb.WriteString(" AND json_extract(data, '$.")
		writeJSONFieldName(sb, f.field)
		sb.WriteString("') ")
		sb.WriteString(f.op)
		sb.WriteString(" ?")
		args = append(args, f.value)
	}

	// Cursor filters
	if q.startCursor != nil {
		if q.startCursor.keyset && q.hasCreatedAtIDDescOrder() {
			sb.WriteString(" AND (json_extract(data, '$.createdAt') < ? OR (json_extract(data, '$.createdAt') = ? AND id < ?))")
			args = append(args, q.startCursor.createdAt, q.startCursor.createdAt, q.startCursor.rowID)
		} else if q.startCursor.offset == 0 && q.startCursor.id != "" {
			sb.WriteString(" AND id >= ?")
			args = append(args, q.startCursor.id)
		}
	}
	if q.endCursor != nil {
		sb.WriteString(" AND id < ?")
		args = append(args, q.endCursor.id)
	}

	return args
}

func (q *sqliteQuery) hasCreatedAtIDDescOrder() bool {
	return len(q.orders) >= 2 &&
		strings.EqualFold(q.orders[0].field, "createdAt") && q.orders[0].desc &&
		q.orders[1].field == "__key__" && q.orders[1].desc
}

// buildOrderBy constructs the ORDER BY clause
func (q *sqliteQuery) buildOrderBy() string {
	var sb strings.Builder
	q.appendOrderBy(&sb)
	return sb.String()
}

func (q *sqliteQuery) appendOrderBy(sb *strings.Builder) {
	if len(q.orders) == 0 {
		sb.WriteString(" ORDER BY rowid ASC")
		return
	}

	wrote := 0
	for _, o := range q.orders {
		// A rejected sort field is dropped rather than erroring: the sort order
		// is presentation, and no caller sending a real field is affected —
		// they send Go struct field names, which are alphanumeric and pass.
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
			sb.WriteString("json_extract(data, '$.")
			writeJSONFieldName(sb, o.field)
			if o.desc {
				sb.WriteString("') DESC")
			} else {
				sb.WriteString("') ASC")
			}
		}
		wrote++
	}

	if wrote == 0 {
		sb.WriteString(" ORDER BY rowid ASC")
	}
}

// buildLimitOffset constructs the LIMIT/OFFSET clause
func (q *sqliteQuery) buildLimitOffset() string {
	var sb strings.Builder
	q.appendLimitOffset(&sb)
	return sb.String()
}

func (q *sqliteQuery) appendLimitOffset(sb *strings.Builder) {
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

// clone creates a copy of the query
func (q *sqliteQuery) clone() *sqliteQuery {
	newQ := *q
	if len(q.filters) > 0 {
		newQ.filters = slices.Clone(q.filters)
	}
	if len(q.orders) > 0 {
		newQ.orders = slices.Clone(q.orders)
	}
	if len(q.projections) > 0 {
		newQ.projections = slices.Clone(q.projections)
	}
	return &newQ
}

func writeJSONFieldName(sb *strings.Builder, field string) {
	start := 0
	for start < len(field) {
		end := strings.IndexByte(field[start:], '.')
		var seg string
		if end == -1 {
			seg = field[start:]
			start = len(field)
		} else {
			seg = field[start : start+end]
			start += end + 1
		}
		if len(seg) > 0 {
			b := seg[0]
			if b >= 'A' && b <= 'Z' {
				sb.WriteByte(b + ('a' - 'A'))
				sb.WriteString(seg[1:])
			} else if b < 0x80 {
				sb.WriteString(seg)
			} else {
				sb.WriteString(lowercaseFirst(seg))
			}
		}
		if end != -1 {
			sb.WriteByte('.')
		}
	}
}

// toJSONFieldName converts a Go struct field name (PascalCase) to its JSON
// equivalent (camelCase) by lowercasing the first letter of each path segment.
// This is needed because Go's json.Marshal uses the json struct tag (camelCase)
// when serializing, but callers use Go field names (PascalCase) in Filter/Order
// calls. Handles nested paths like "Account.TransactionHash".
func toJSONFieldName(field string) string {
	if field == "" {
		return field
	}
	if strings.IndexByte(field, '.') == -1 {
		return lowercaseFirst(field)
	}
	var sb strings.Builder
	sb.Grow(len(field))
	writeJSONFieldName(&sb, field)
	return sb.String()
}

func lowercaseFirst(s string) string {
	if s == "" {
		return s
	}
	if b := s[0]; b < 0x80 {
		if b >= 'A' && b <= 'Z' {
			buf := []byte(s)
			buf[0] = b + ('a' - 'A')
			return string(buf)
		}
		return s
	}
	runes := []rune(s)
	runes[0] = unicode.ToLower(runes[0])
	return string(runes)
}

// parseFilterString parses "Field=" or "Field =" into field and operator
func parseFilterString(s string) (field, op string) {
	n := len(s)
	if n >= 2 {
		switch s[n-2:] {
		case ">=", "<=", "!=":
			return strings.TrimSpace(s[:n-2]), s[n-2:]
		}
	}
	if n >= 1 {
		switch s[n-1] {
		case '=', '>', '<':
			return strings.TrimSpace(s[:n-1]), s[n-1:]
		}
	}
	return strings.TrimSpace(s), "="
}

// A field path is an IDENTIFIER. Both backends concatenate it into the JSON
// path inside a single-quoted SQL literal — json_extract(data, '$.<path>') for
// SQLite, data->>'<path>' for Postgres — and there is no bindable position
// there, so a whitelist is the only thing that can protect it.
//
// Nothing else in the chain does. toJSONFieldName is not a guard: it lowercases
// the first rune of each dot-segment and returns everything else untouched, so
// an ALL-LOWERCASE payload passes through it byte for byte and a single quote
// closes the literal. The two values sitting beside the field in queryFilter
// are already safe — the operator goes through normalizeOp's switch, the value
// is bound — which is exactly why the field being unchecked was easy to miss.
//
// The shape accepted is a Go struct field path, which is what every caller
// actually sends: an identifier, optionally dotted ("Account.TransactionHash"),
// plus the leading-underscore form the datastore key filter uses ("__key__").
//
// Equivalent to `^[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z0-9_]+)*$` and len(s) <= 128.
func validFieldPath(s string) bool {
	n := len(s)
	if n == 0 || n > 128 {
		return false
	}
	c := s[0]
	if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_') {
		return false
	}
	prevDot := false
	for i := 1; i < n; i++ {
		c = s[i]
		if c == '.' {
			if prevDot || i == n-1 {
				return false
			}
			prevDot = true
			continue
		}
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
		prevDot = false
	}
	return true
}

// normalizeOp converts operators to SQL
func normalizeOp(op string) string {
	switch op {
	case "=", "==":
		return "="
	case "!=", "<>":
		return "!="
	case ">", ">=", "<", "<=":
		return op
	default:
		return "="
	}
}

// sqliteIterator implements Iterator
type sqliteIterator struct {
	rows      *sql.Rows
	err       error
	kind      string
	namespace string
	offset    int
}

func (it *sqliteIterator) Next(dst any) (Key, error) {
	if it.err != nil {
		return nil, it.err
	}

	if it.rows == nil {
		return nil, ErrDone
	}

	if !it.rows.Next() {
		if err := it.rows.Err(); err != nil {
			return nil, err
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

	if intID, err2 := strconv.ParseInt(id, 10, 64); err2 == nil && intID > 0 {
		return &sqliteKey{kind: it.kind, intID: intID, namespace: it.namespace}, nil
	}
	return &sqliteKey{kind: it.kind, stringID: id, namespace: it.namespace}, nil
}

func (it *sqliteIterator) Cursor() (Cursor, error) {
	if it.rows == nil {
		return nil, errors.New("db: iterator not initialized")
	}
	return &sqliteCursor{
		id:     strconv.Itoa(it.offset),
		offset: it.offset,
	}, nil
}

// Close releases the underlying *sql.Rows (see postgresIterator.Close): a
// partially-consumed iterator (Query.First) must be closed or the pooled
// connection leaks.
func (it *sqliteIterator) Close() error {
	if it.rows != nil {
		return it.rows.Close()
	}
	return nil
}

// sqliteCursor implements Cursor for both legacy offset and keyset tuple seeks.
type sqliteCursor struct {
	id        string
	offset    int
	keyset    bool
	createdAt string
	rowID     string
}

func (c *sqliteCursor) String() string {
	return c.id
}

// KeysetCursor constructs a bound keyset cursor for (-CreatedAt, -__key__)
// pagination against _entities.
func KeysetCursor(createdAt, rowID string) Cursor {
	tok := "ks:" + createdAt + "|" + rowID
	return &sqliteCursor{
		id:        tok,
		keyset:    true,
		createdAt: createdAt,
		rowID:     rowID,
	}
}

func parseCursorToken(c Cursor) *sqliteCursor {
	if c == nil {
		return nil
	}
	if sc, ok := c.(*sqliteCursor); ok {
		if sc.keyset || sc.offset > 0 {
			return sc
		}
	}
	s := strings.TrimSpace(c.String())
	if s == "" {
		return nil
	}
	if strings.HasPrefix(s, "ks:") {
		rest := strings.TrimPrefix(s, "ks:")
		if sep := strings.LastIndexByte(rest, '|'); sep > 0 && sep < len(rest)-1 {
			return &sqliteCursor{
				id:        s,
				keyset:    true,
				createdAt: rest[:sep],
				rowID:     rest[sep+1:],
			}
		}
		return nil
	}
	if n, err := strconv.Atoi(s); err == nil && n > 0 {
		return &sqliteCursor{id: s, offset: n}
	}
	return nil
}

// DecodeCursor parses a cursor string (keyset "ks:<createdAt>|<id>" or legacy offset).
func DecodeCursor(s string) (Cursor, error) {
	if sc := parseCursorToken(&sqliteCursor{id: s}); sc != nil {
		return sc, nil
	}
	return &sqliteCursor{id: s}, nil
}
