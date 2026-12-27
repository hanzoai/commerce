package db

// PropertyLoadSaver-compatible serialization for SQLite and Postgres.
//
// The old Cloud Datastore used PropertyLoadSaver which serialized ALL exported
// struct fields using Go field names as property keys, regardless of json tags.
// Filter("Claims.OrganizationName=", v) matched property "Claims.OrganizationName".
//
// Our SQLite/Postgres backends store entities as JSON. To maintain compatibility
// with the query builder's toJSONFieldName() (which converts PascalCase → camelCase),
// we serialize using camelCase Go field names as JSON keys instead of json tags.
//
// This means:
//   - Filter("Email=", v) → json_extract(data, '$.email') — matches stored key "email" ✓
//   - Filter("Claims.OrganizationName=", v) → '$.claims.organizationName' — not '$.claims.org' ✓
//   - Fields with json:"-" ARE stored (unless datastore:"-") ✓
//   - Fields with datastore:"-" are NOT stored ✓
//   - Types implementing json.Marshaler preserve their serialization (time.Time, etc.) ✓

import (
	"bytes"
	"encoding"
	"encoding/json"
	"encoding/json/jsontext"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unsafe"
)

var (
	jsonMarshalerType   = reflect.TypeOf((*json.Marshaler)(nil)).Elem()
	jsonUnmarshalerType = reflect.TypeOf((*json.Unmarshaler)(nil)).Elem()
	textMarshalerType   = reflect.TypeOf((*encoding.TextMarshaler)(nil)).Elem()
	textUnmarshalerType = reflect.TypeOf((*encoding.TextUnmarshaler)(nil)).Elem()
	timeType            = reflect.TypeOf(time.Time{})
	stringSliceType     = reflect.TypeOf([]string(nil))
	mapStringStringType = reflect.TypeOf(map[string]string(nil))
	mapStringInt64Type  = reflect.TypeOf(map[string]int64(nil))

	structCodecCache sync.Map // map[reflect.Type]*structCodec
)

const maxPooledBufCap = 64 * 1024

type encoderPoolItem struct {
	buf bytes.Buffer
	enc *jsontext.Encoder
}

type decoderPoolItem struct {
	r   bytes.Reader
	dec *jsontext.Decoder
}

var (
	encoderPool = sync.Pool{
		New: func() any {
			it := &encoderPoolItem{}
			it.buf.Grow(512)
			it.enc = jsontext.NewEncoder(&it.buf)
			return it
		},
	}
	decoderPool = sync.Pool{
		New: func() any {
			it := &decoderPoolItem{}
			it.dec = jsontext.NewDecoder(&it.r)
			return it
		},
	}
)

type fieldCodec struct {
	index            int
	camelName        string
	jsonTag          string
	datastoreSkip    bool
	anonymous        bool
	ft               reflect.Type
	isPtr            bool
	baseType         reflect.Type
	isRecursive      bool
	isSliceRecursive bool
	sliceElemType    reflect.Type
	sliceElemIsPtr   bool
}

type flatField struct {
	index            []int
	fastIdx          int // >= 0 when len(index) == 1 and no pointer embed
	hasPtrParent     bool
	camelName        string
	jsonTag          string
	jsonOmitEmpty    bool
	jsonStringOpt    bool
	datastoreSkip    bool
	shadowedPrimary  bool // another field wins this camelName
	legacyBlocked    bool // jsonTag is empty, equals camelName, or is claimed by a primary key
	ft               reflect.Type
	isPtr            bool
	baseType         reflect.Type
	baseKind         reflect.Kind
	isTime           bool
	isMarshaler      bool
	isUnmarshaler    bool
	isTextMarshaler  bool
	isTextUnmarshaler bool
	isBytes          bool
	isRecursive      bool
	isSliceRecursive bool
	sliceElemType    reflect.Type
	sliceElemIsPtr   bool
	isMapRecursive   bool
	isStringSlice    bool
	isStringMap      bool
	isInt64Map       bool
}

type fieldLookup struct {
	idx       int
	isPrimary bool
	// altIdx handles the rare case where one field's camelName equals another
	// field's jsonTag (e.g. Integration.Disabled and Disabled_).
	altIdx int
}

type structCodec struct {
	fields             []fieldCodec
	flat               []flatField
	byName             map[string]fieldLookup
	hasCustomMarshaler bool
	complexLegacy      bool
}

func getStructCodec(t reflect.Type) *structCodec {
	if cached, ok := structCodecCache.Load(t); ok {
		return cached.(*structCodec)
	}
	sc := buildStructCodec(t)
	actual, _ := structCodecCache.LoadOrStore(t, sc)
	return actual.(*structCodec)
}

func buildStructCodec(t reflect.Type) *structCodec {
	n := t.NumField()
	fields := make([]fieldCodec, 0, n)
	for i := 0; i < n; i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		ft := f.Type
		isPtr := ft.Kind() == reflect.Ptr
		baseType := ft
		if isPtr {
			baseType = ft.Elem()
		}
		fc := fieldCodec{
			index:         i,
			camelName:     dbLcFirst(f.Name),
			jsonTag:       jsonName(f),
			datastoreSkip: f.Tag.Get("datastore") == "-",
			anonymous:     f.Anonymous,
			ft:            ft,
			isPtr:         isPtr,
			baseType:      baseType,
			isRecursive:   dbIsRecursiveElem(baseType),
		}
		if baseType.Kind() == reflect.Slice && dbIsRecursiveElem(baseType.Elem()) {
			fc.isSliceRecursive = true
			elemType := baseType.Elem()
			if elemType.Kind() == reflect.Ptr {
				fc.sliceElemIsPtr = true
				elemType = elemType.Elem()
			}
			fc.sliceElemType = elemType
		}
		fields = append(fields, fc)
	}

	sc := &structCodec{
		fields:             fields,
		hasCustomMarshaler: typeImplementsMarshaler(t),
	}
	if sc.hasCustomMarshaler {
		sc.complexLegacy = true
	}

	var flat []flatField
	var flatten func(cur reflect.Type, prefix []int, ptrParent bool)
	flatten = func(cur reflect.Type, prefix []int, ptrParent bool) {
		nf := cur.NumField()
		for i := 0; i < nf; i++ {
			f := cur.Field(i)
			if !f.IsExported() {
				continue
			}
			idxPath := make([]int, len(prefix)+1)
			copy(idxPath, prefix)
			idxPath[len(prefix)] = i

			ft := f.Type
			isPtr := ft.Kind() == reflect.Ptr
			baseType := ft
			if isPtr {
				baseType = ft.Elem()
			}
			dsSkip := f.Tag.Get("datastore") == "-"
			if f.Anonymous && baseType.Kind() == reflect.Struct && !dsSkip {
				if f.Tag.Get("json") != "" {
					sc.complexLegacy = true
				}
				flatten(baseType, idxPath, ptrParent || isPtr)
				continue
			}

			jTag, jOmit, jStr := parseJSONTag(f)
			if jStr {
				sc.complexLegacy = true
			}

			baseKind := baseType.Kind()
			isMarsh := typeImplementsMarshaler(ft) || typeImplementsMarshaler(baseType)
			isUnmarsh := typeImplementsUnmarshaler(ft) || typeImplementsUnmarshaler(baseType)
			isTextMarsh := typeImplementsTextMarshaler(ft) || typeImplementsTextMarshaler(baseType)
			isTextUnmarsh := typeImplementsTextUnmarshaler(ft) || typeImplementsTextUnmarshaler(baseType)

			ff := flatField{
				index:             idxPath,
				fastIdx:           -1,
				hasPtrParent:      ptrParent,
				camelName:         dbLcFirst(f.Name),
				jsonTag:           jTag,
				jsonOmitEmpty:     jOmit,
				jsonStringOpt:     jStr,
				datastoreSkip:     dsSkip,
				ft:                ft,
				isPtr:             isPtr,
				baseType:          baseType,
				baseKind:          baseKind,
				isTime:            baseType == timeType,
				isMarshaler:       isMarsh,
				isUnmarshaler:     isUnmarsh,
				isTextMarshaler:   isTextMarsh,
				isTextUnmarshaler: isTextUnmarsh,
				isBytes:           baseKind == reflect.Slice && baseType.Elem().Kind() == reflect.Uint8 && !isMarsh,
				isRecursive:       dbIsRecursiveElem(baseType),
				isMapRecursive:    baseKind == reflect.Map && dbIsRecursiveElem(baseType.Elem()),
				isStringSlice:     baseType == stringSliceType,
				isStringMap:       baseType == mapStringStringType,
				isInt64Map:        baseType == mapStringInt64Type,
			}
			if len(idxPath) == 1 && !ptrParent {
				ff.fastIdx = idxPath[0]
			}
			if baseKind == reflect.Slice && dbIsRecursiveElem(baseType.Elem()) {
				ff.isSliceRecursive = true
				elemType := baseType.Elem()
				if elemType.Kind() == reflect.Ptr {
					ff.sliceElemIsPtr = true
					elemType = elemType.Elem()
				}
				ff.sliceElemType = elemType
			}
			flat = append(flat, ff)
		}
	}
	flatten(t, nil, false)

	// Resolve shadowing for camelName in struct declaration order (later overwrites
	// earlier, matching dbStructToMap).
	primaryOwner := make(map[string]int, len(flat))
	for i := range flat {
		ff := &flat[i]
		if ff.datastoreSkip {
			continue
		}
		if prev, exists := primaryOwner[ff.camelName]; exists {
			if flat[i].hasPtrParent && !flat[prev].hasPtrParent {
				// Later pointer embed could dynamically shadow earlier field.
				sc.complexLegacy = true
			}
			flat[prev].shadowedPrimary = true
		}
		primaryOwner[ff.camelName] = i
	}

	// Build decode lookup table & mark legacyBlocked for encodeRow.
	byName := make(map[string]fieldLookup, len(flat)*2)
	for i := range flat {
		ff := &flat[i]
		if !ff.datastoreSkip && !ff.shadowedPrimary {
			byName[ff.camelName] = fieldLookup{idx: i, isPrimary: true, altIdx: -1}
		}
	}
	for i := range flat {
		ff := &flat[i]
		if ff.jsonTag == "" {
			ff.legacyBlocked = true
			continue
		}
		if !ff.datastoreSkip && ff.jsonTag == ff.camelName {
			ff.legacyBlocked = true
			continue
		}
		if _, claimed := primaryOwner[ff.jsonTag]; claimed {
			ff.legacyBlocked = true
			// Still allow decode fallback if key appears under jsonTag (e.g. Integration.Disabled_).
			if cur, ok := byName[ff.jsonTag]; ok && cur.idx != i && cur.altIdx == -1 {
				cur.altIdx = i
				byName[ff.jsonTag] = cur
			}
			continue
		}
		if _, exists := byName[ff.jsonTag]; !exists {
			byName[ff.jsonTag] = fieldLookup{idx: i, isPrimary: false, altIdx: -1}
		}
	}

	sc.flat = flat
	sc.byName = byName
	return sc
}

func typeImplementsMarshaler(t reflect.Type) bool {
	return t.Implements(jsonMarshalerType) || reflect.PointerTo(t).Implements(jsonMarshalerType)
}

func typeImplementsUnmarshaler(t reflect.Type) bool {
	return t.Implements(jsonUnmarshalerType) || reflect.PointerTo(t).Implements(jsonUnmarshalerType)
}

func typeImplementsTextMarshaler(t reflect.Type) bool {
	return t.Implements(textMarshalerType) || reflect.PointerTo(t).Implements(textMarshalerType)
}

func typeImplementsTextUnmarshaler(t reflect.Type) bool {
	return t.Implements(textUnmarshalerType) || reflect.PointerTo(t).Implements(textUnmarshalerType)
}

// marshalForDB serializes a struct using camelCase Go field names as JSON keys.
func marshalForDB(src any) ([]byte, error) {
	v := dbDeref(reflect.ValueOf(src))
	if !v.IsValid() || v.Kind() != reflect.Struct {
		return json.Marshal(src)
	}
	return marshalStructStreaming(v, false)
}

// encodeRow is a row as Postgres stores it: this codec's keys — the camelCase Go
// field names every filter names and this codec reads — and, beside them, every
// key encoding/json gives the same value that those do not already hold. The
// second set is what an image before this codec read a Postgres row by (its json
// tags), so a row written now still reads there: a field whose tag is not its
// name (`Code_` tagged "code") is stored under both, a runtime field
// (datastore:"-") under its tag. Where the two name one key, this codec's value
// stands.
func encodeRow(src any) ([]byte, error) {
	v := dbDeref(reflect.ValueOf(src))
	if !v.IsValid() || v.Kind() != reflect.Struct {
		return json.Marshal(src)
	}
	sc := getStructCodec(v.Type())
	if sc.complexLegacy {
		return encodeRowLegacy(src)
	}
	return marshalStructStreaming(v, true)
}

func marshalStructStreaming(v reflect.Value, dualKeys bool) ([]byte, error) {
	item := encoderPool.Get().(*encoderPoolItem)
	item.buf.Reset()
	item.enc.Reset(&item.buf)

	err := encodeStructToJSON(item.enc, v, dualKeys)
	if err != nil {
		if item.buf.Cap() <= maxPooledBufCap {
			encoderPool.Put(item)
		}
		return nil, err
	}

	b := item.buf.Bytes()
	if len(b) > 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	out := make([]byte, len(b))
	copy(out, b)

	if item.buf.Cap() <= maxPooledBufCap {
		encoderPool.Put(item)
	}
	return out, nil
}

func encodeStructToJSON(enc *jsontext.Encoder, v reflect.Value, dualKeys bool) error {
	sc := getStructCodec(v.Type())
	if err := enc.WriteToken(jsontext.BeginObject); err != nil {
		return err
	}

	for i := range sc.flat {
		ff := &sc.flat[i]
		fv, ok := fieldValueForEncode(v, ff)
		if !ok {
			continue
		}

		// Primary key (camelCase Go field name).
		if !ff.datastoreSkip && !ff.shadowedPrimary {
			if err := enc.WriteToken(jsontext.String(ff.camelName)); err != nil {
				return err
			}
			if err := encodeFieldValueToJSON(enc, ff, fv, dualKeys); err != nil {
				return err
			}
		}

		// Secondary legacy key (encoding/json tag) for Postgres dual-key rows.
		if dualKeys && !ff.legacyBlocked {
			if ff.jsonOmitEmpty && isEmptyValue(fv) {
				continue
			}
			if err := enc.WriteToken(jsontext.String(ff.jsonTag)); err != nil {
				return err
			}
			// A datastore:"-" field or a distinctly-tagged struct/slice/map field
			// uses encoding/json tags verbatim in the legacy copy.
			if ff.datastoreSkip || ff.isRecursive || ff.isSliceRecursive || ff.isMapRecursive {
				if err := encodeLegacyValueToJSON(enc, ff, fv); err != nil {
					return err
				}
			} else {
				if err := encodeFieldValueToJSON(enc, ff, fv, false); err != nil {
					return err
				}
			}
		}
	}

	return enc.WriteToken(jsontext.EndObject)
}

func fieldValueForEncode(v reflect.Value, ff *flatField) (reflect.Value, bool) {
	if ff.fastIdx >= 0 {
		return v.Field(ff.fastIdx), true
	}
	cur := v
	for _, idx := range ff.index {
		if cur.Kind() == reflect.Ptr {
			if cur.IsNil() {
				return reflect.Value{}, false
			}
			cur = cur.Elem()
		}
		cur = cur.Field(idx)
	}
	return cur, true
}

func encodeFieldValueToJSON(enc *jsontext.Encoder, ff *flatField, fv reflect.Value, dualKeys bool) error {
	if ff.isPtr {
		if fv.IsNil() {
			return enc.WriteToken(jsontext.Null)
		}
		fv = fv.Elem()
	}

	if ff.isTime {
		return writeTimeValue(enc, fv)
	}

	if ff.isMarshaler || ff.isTextMarshaler {
		return writeFallbackMarshal(enc, fv)
	}

	if ff.isRecursive {
		return encodeStructToJSON(enc, fv, dualKeys)
	}

	if ff.isSliceRecursive {
		if fv.IsNil() {
			return enc.WriteToken(jsontext.Null)
		}
		if err := enc.WriteToken(jsontext.BeginArray); err != nil {
			return err
		}
		n := fv.Len()
		for j := 0; j < n; j++ {
			elem := fv.Index(j)
			if ff.sliceElemIsPtr {
				if elem.IsNil() {
					if err := enc.WriteToken(jsontext.Null); err != nil {
						return err
					}
					continue
				}
				elem = elem.Elem()
			}
			if err := encodeStructToJSON(enc, elem, dualKeys); err != nil {
				return err
			}
		}
		return enc.WriteToken(jsontext.EndArray)
	}

	if ff.isStringSlice {
		if fv.IsNil() {
			return enc.WriteToken(jsontext.Null)
		}
		if err := enc.WriteToken(jsontext.BeginArray); err != nil {
			return err
		}
		n := fv.Len()
		for j := 0; j < n; j++ {
			if err := enc.WriteToken(jsontext.String(fv.Index(j).String())); err != nil {
				return err
			}
		}
		return enc.WriteToken(jsontext.EndArray)
	}

	if ff.isStringMap {
		if fv.IsNil() {
			return enc.WriteToken(jsontext.Null)
		}
		if err := enc.WriteToken(jsontext.BeginObject); err != nil {
			return err
		}
		iter := fv.MapRange()
		for iter.Next() {
			if err := enc.WriteToken(jsontext.String(iter.Key().String())); err != nil {
				return err
			}
			if err := enc.WriteToken(jsontext.String(iter.Value().String())); err != nil {
				return err
			}
		}
		return enc.WriteToken(jsontext.EndObject)
	}

	if ff.isInt64Map {
		if fv.IsNil() {
			return enc.WriteToken(jsontext.Null)
		}
		if err := enc.WriteToken(jsontext.BeginObject); err != nil {
			return err
		}
		iter := fv.MapRange()
		for iter.Next() {
			if err := enc.WriteToken(jsontext.String(iter.Key().String())); err != nil {
				return err
			}
			if err := enc.WriteToken(jsontext.Int(iter.Value().Int())); err != nil {
				return err
			}
		}
		return enc.WriteToken(jsontext.EndObject)
	}

	if ff.isMapRecursive {
		if fv.IsNil() {
			return enc.WriteToken(jsontext.Null)
		}
		if err := enc.WriteToken(jsontext.BeginObject); err != nil {
			return err
		}
		iter := fv.MapRange()
		for iter.Next() {
			if err := enc.WriteToken(jsontext.String(iter.Key().String())); err != nil {
				return err
			}
			mv := iter.Value()
			if mv.Kind() == reflect.Ptr {
				if mv.IsNil() {
					if err := enc.WriteToken(jsontext.Null); err != nil {
						return err
					}
					continue
				}
				mv = mv.Elem()
			}
			if err := encodeStructToJSON(enc, mv, dualKeys); err != nil {
				return err
			}
		}
		return enc.WriteToken(jsontext.EndObject)
	}

	if ff.isBytes {
		return writeFallbackMarshal(enc, fv)
	}

	switch ff.baseKind {
	case reflect.String:
		return enc.WriteToken(jsontext.String(fv.String()))
	case reflect.Bool:
		return enc.WriteToken(jsontext.Bool(fv.Bool()))
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return enc.WriteToken(jsontext.Int(fv.Int()))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return enc.WriteToken(jsontext.Uint(fv.Uint()))
	case reflect.Float32, reflect.Float64:
		return enc.WriteToken(jsontext.Float(fv.Float()))
	case reflect.Interface:
		if fv.IsNil() {
			return enc.WriteToken(jsontext.Null)
		}
		return writeFallbackMarshal(enc, fv)
	default:
		return writeFallbackMarshal(enc, fv)
	}
}

func encodeLegacyValueToJSON(enc *jsontext.Encoder, ff *flatField, fv reflect.Value) error {
	if ff.isPtr {
		if fv.IsNil() {
			return enc.WriteToken(jsontext.Null)
		}
		fv = fv.Elem()
	}
	if ff.isTime {
		return writeTimeValue(enc, fv)
	}
	if !ff.isMarshaler && !ff.isTextMarshaler {
		switch ff.baseKind {
		case reflect.String:
			return enc.WriteToken(jsontext.String(fv.String()))
		case reflect.Bool:
			return enc.WriteToken(jsontext.Bool(fv.Bool()))
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return enc.WriteToken(jsontext.Int(fv.Int()))
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
			return enc.WriteToken(jsontext.Uint(fv.Uint()))
		case reflect.Float32, reflect.Float64:
			return enc.WriteToken(jsontext.Float(fv.Float()))
		}
	}
	return writeFallbackMarshal(enc, fv)
}

func writeTimeValue(enc *jsontext.Encoder, fv reflect.Value) error {
	var t time.Time
	if fv.CanAddr() {
		t = *(*time.Time)(fv.Addr().UnsafePointer())
	} else {
		t = fv.Interface().(time.Time)
	}
	if y := t.Year(); y >= 0 && y <= 9999 {
		var scratch [64]byte
		b := scratch[:0]
		b = append(b, '"')
		b = t.AppendFormat(b, time.RFC3339Nano)
		b = append(b, '"')
		return enc.WriteValue(b)
	}
	return writeFallbackMarshal(enc, fv)
}

func writeFallbackMarshal(enc *jsontext.Encoder, fv reflect.Value) error {
	if !fv.IsValid() {
		return enc.WriteToken(jsontext.Null)
	}
	b, err := json.Marshal(fv.Interface())
	if err != nil {
		return err
	}
	return enc.WriteValue(b)
}

func isEmptyValue(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return v.Len() == 0
	case reflect.Bool:
		return !v.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return v.Uint() == 0
	case reflect.Float32, reflect.Float64:
		return v.Float() == 0
	case reflect.Interface, reflect.Pointer:
		return v.IsNil()
	}
	return false
}

// unmarshalForDB deserializes JSON into a struct, matching camelCase Go field names
// (with fallback to json tags for legacy Postgres rows and datastore:"-" fields).
func unmarshalForDB(data []byte, dst any) error {
	v := dbDeref(reflect.ValueOf(dst))
	if !v.IsValid() || v.Kind() != reflect.Struct {
		var m map[string]json.RawMessage
		return json.Unmarshal(data, &m)
	}

	item := decoderPool.Get().(*decoderPoolItem)
	item.r.Reset(data)
	item.dec.Reset(&item.r)
	err := decodeStructFromJSON(item.dec, v)
	decoderPool.Put(item)
	return err
}

func decodeStructFromJSON(dec *jsontext.Decoder, v reflect.Value) error {
	switch dec.PeekKind() {
	case 'n':
		return dec.SkipValue()
	case '{':
		if _, err := dec.ReadToken(); err != nil {
			return err
		}
	default:
		// Trigger standard JSON error for invalid input.
		_, err := dec.ReadValue()
		if err != nil {
			return err
		}
		return &json.UnmarshalTypeError{Value: "non-object", Type: v.Type()}
	}

	sc := getStructCodec(v.Type())
	var seenPrimary uint64
	var seenExtra []bool
	if len(sc.flat) > 64 {
		seenExtra = make([]bool, len(sc.flat))
	}

	for dec.PeekKind() != '}' {
		rawKey, err := dec.ReadValue()
		if err != nil {
			return err
		}

		ref, ok := lookupFieldKey(sc, rawKey)
		if !ok {
			if err := dec.SkipValue(); err != nil {
				return err
			}
			continue
		}

		if dec.PeekKind() == 'n' {
			if err := dec.SkipValue(); err != nil {
				return err
			}
			continue
		}

		// Handle precedence: camelName (primary) always wins over jsonTag fallback.
		idx := ref.idx
		if !ref.isPrimary {
			if isFieldSeen(idx, seenPrimary, seenExtra) {
				if err := dec.SkipValue(); err != nil {
					return err
				}
				continue
			}
		} else {
			seenPrimary = markFieldSeen(idx, seenPrimary, seenExtra)
		}

		// Rare case: key matches primary field AND another field's jsonTag fallback.
		if ref.altIdx >= 0 && !isFieldSeen(ref.altIdx, seenPrimary, seenExtra) {
			rawVal, err := dec.ReadValue()
			if err != nil {
				return err
			}
			if fv := fieldValueForDecode(v, &sc.flat[idx]); fv.CanSet() {
				decodeRawIntoField(rawVal, &sc.flat[idx], fv)
			}
			if fv2 := fieldValueForDecode(v, &sc.flat[ref.altIdx]); fv2.CanSet() {
				decodeRawIntoField(rawVal, &sc.flat[ref.altIdx], fv2)
			}
			continue
		}

		ff := &sc.flat[idx]
		fv := fieldValueForDecode(v, ff)
		if !fv.CanSet() {
			if err := dec.SkipValue(); err != nil {
				return err
			}
			continue
		}

		if err := decodeFieldFromJSON(dec, ff, fv); err != nil {
			return err
		}
	}

	// Consume closing '}'.
	_, err := dec.ReadToken()
	return err
}

func lookupFieldKey(sc *structCodec, rawKey jsontext.Value) (fieldLookup, bool) {
	if len(rawKey) >= 2 && rawKey[0] == '"' && rawKey[len(rawKey)-1] == '"' {
		inner := rawKey[1 : len(rawKey)-1]
		if bytes.IndexByte(inner, '\\') == -1 {
			ref, ok := sc.byName[string(inner)]
			return ref, ok
		}
	}
	var key string
	if json.Unmarshal(rawKey, &key) != nil {
		return fieldLookup{}, false
	}
	ref, ok := sc.byName[key]
	return ref, ok
}

func isFieldSeen(idx int, mask uint64, extra []bool) bool {
	if idx < 64 {
		return mask&(uint64(1)<<uint(idx)) != 0
	}
	return extra[idx]
}

func markFieldSeen(idx int, mask uint64, extra []bool) uint64 {
	if idx < 64 {
		return mask | (uint64(1) << uint(idx))
	}
	extra[idx] = true
	return mask
}

func fieldValueForDecode(v reflect.Value, ff *flatField) reflect.Value {
	if ff.fastIdx >= 0 {
		return v.Field(ff.fastIdx)
	}
	cur := v
	for _, idx := range ff.index {
		if cur.Kind() == reflect.Ptr {
			if cur.IsNil() {
				cur.Set(reflect.New(cur.Type().Elem()))
			}
			cur = cur.Elem()
		}
		cur = cur.Field(idx)
	}
	return cur
}

func decodeFieldFromJSON(dec *jsontext.Decoder, ff *flatField, fv reflect.Value) error {
	kind := dec.PeekKind()

	if ff.isRecursive && kind == '{' {
		if ff.isPtr {
			if fv.IsNil() {
				fv.Set(reflect.New(ff.baseType))
			}
			return decodeStructFromJSON(dec, fv.Elem())
		}
		return decodeStructFromJSON(dec, fv)
	}

	if ff.isSliceRecursive && kind == '[' {
		if _, err := dec.ReadToken(); err != nil {
			return err
		}
		var slice reflect.Value
		if dec.PeekKind() == ']' {
			slice = reflect.MakeSlice(ff.baseType, 0, 0)
		} else {
			slice = reflect.MakeSlice(ff.baseType, 0, 4)
			for dec.PeekKind() != ']' {
				if dec.PeekKind() == '{' {
					if ff.sliceElemIsPtr {
						ptr := reflect.New(ff.sliceElemType)
						if err := decodeStructFromJSON(dec, ptr.Elem()); err != nil {
							return err
						}
						slice = reflect.Append(slice, ptr)
					} else {
						n := slice.Len()
						if n == slice.Cap() {
							newCap := n * 2
							if newCap == 0 {
								newCap = 4
							}
							grown := reflect.MakeSlice(ff.baseType, n+1, newCap)
							reflect.Copy(grown, slice)
							slice = grown
						} else {
							slice = slice.Slice(0, n+1)
						}
						if err := decodeStructFromJSON(dec, slice.Index(n)); err != nil {
							return err
						}
					}
				} else {
					if err := dec.SkipValue(); err != nil {
						return err
					}
					slice = reflect.Append(slice, reflect.Zero(ff.baseType.Elem()))
				}
			}
		}
		if _, err := dec.ReadToken(); err != nil {
			return err
		}
		if ff.isPtr {
			if fv.IsNil() {
				fv.Set(reflect.New(ff.baseType))
			}
			fv.Elem().Set(slice)
		} else {
			fv.Set(slice)
		}
		return nil
	}

	if ff.isTime && kind == '"' {
		rawVal, err := dec.ReadValue()
		if err != nil {
			return err
		}
		var t time.Time
		if t.UnmarshalJSON(rawVal) == nil {
			if ff.isPtr {
				if fv.IsNil() {
					fv.Set(reflect.New(timeType))
				}
				*(*time.Time)(fv.Elem().Addr().UnsafePointer()) = t
			} else if fv.CanAddr() {
				*(*time.Time)(fv.Addr().UnsafePointer()) = t
			}
		}
		return nil
	}

	if !ff.isUnmarshaler && !ff.isTextUnmarshaler {
		if ff.isStringSlice && !ff.isPtr && kind == '[' && fv.CanAddr() {
			if _, err := dec.ReadToken(); err != nil {
				return err
			}
			out := make([]string, 0, 4)
			for dec.PeekKind() != ']' {
				if dec.PeekKind() == '"' {
					s, err := readJSONString(dec)
					if err != nil {
						return err
					}
					out = append(out, s)
				} else {
					if err := dec.SkipValue(); err != nil {
						return err
					}
					out = append(out, "")
				}
			}
			if _, err := dec.ReadToken(); err != nil {
				return err
			}
			*(*[]string)(fv.Addr().UnsafePointer()) = out
			return nil
		}

		if ff.isStringMap && !ff.isPtr && kind == '{' && fv.CanAddr() {
			if _, err := dec.ReadToken(); err != nil {
				return err
			}
			m := make(map[string]string, 4)
			for dec.PeekKind() != '}' {
				k, err := readJSONString(dec)
				if err != nil {
					return err
				}
				if dec.PeekKind() == '"' {
					val, err := readJSONString(dec)
					if err != nil {
						return err
					}
					m[k] = val
				} else {
					if err := dec.SkipValue(); err != nil {
						return err
					}
				}
			}
			if _, err := dec.ReadToken(); err != nil {
				return err
			}
			*(*map[string]string)(fv.Addr().UnsafePointer()) = m
			return nil
		}

		if ff.isInt64Map && !ff.isPtr && kind == '{' && fv.CanAddr() {
			if _, err := dec.ReadToken(); err != nil {
				return err
			}
			m := make(map[string]int64, 4)
			for dec.PeekKind() != '}' {
				k, err := readJSONString(dec)
				if err != nil {
					return err
				}
				if dec.PeekKind() == '0' {
					rawNum, err := dec.ReadValue()
					if err != nil {
						return err
					}
					if n, perr := parseInt64Bytes(rawNum); perr == nil {
						m[k] = n
					}
				} else {
					if err := dec.SkipValue(); err != nil {
						return err
					}
				}
			}
			if _, err := dec.ReadToken(); err != nil {
				return err
			}
			*(*map[string]int64)(fv.Addr().UnsafePointer()) = m
			return nil
		}

		switch ff.baseKind {
		case reflect.String:
			if kind == '"' {
				s, err := readJSONString(dec)
				if err != nil {
					return err
				}
				setStringField(fv, ff, s)
				return nil
			}
		case reflect.Bool:
			if kind == 't' || kind == 'f' {
				if err := dec.SkipValue(); err != nil {
					return err
				}
				setBoolField(fv, ff, kind == 't')
				return nil
			}
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			if kind == '0' {
				rawNum, err := dec.ReadValue()
				if err != nil {
					return err
				}
				if n, perr := parseInt64Bytes(rawNum); perr == nil {
					setIntField(fv, ff, n)
				}
				return nil
			}
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
			if kind == '0' {
				rawNum, err := dec.ReadValue()
				if err != nil {
					return err
				}
				if u, perr := parseUint64Bytes(rawNum); perr == nil {
					setUintField(fv, ff, u)
				}
				return nil
			}
		case reflect.Float32, reflect.Float64:
			if kind == '0' {
				rawNum, err := dec.ReadValue()
				if err != nil {
					return err
				}
				if f, perr := parseFloat64Bytes(rawNum); perr == nil {
					setFloatField(fv, ff, f)
				}
				return nil
			}
		}
	}

	rawVal, err := dec.ReadValue()
	if err != nil {
		return err
	}
	if fv.CanAddr() {
		_ = json.Unmarshal(rawVal, fv.Addr().Interface())
	}
	return nil
}

func decodeRawIntoField(rawVal jsontext.Value, ff *flatField, fv reflect.Value) {
	item := decoderPool.Get().(*decoderPoolItem)
	item.r.Reset(rawVal)
	item.dec.Reset(&item.r)
	_ = decodeFieldFromJSON(item.dec, ff, fv)
	decoderPool.Put(item)
}

func readJSONString(dec *jsontext.Decoder) (string, error) {
	raw, err := dec.ReadValue()
	if err != nil {
		return "", err
	}
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		inner := raw[1 : len(raw)-1]
		if bytes.IndexByte(inner, '\\') == -1 {
			return string(inner), nil
		}
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", err
	}
	return s, nil
}

func parseInt64Bytes(b []byte) (int64, error) {
	return strconv.ParseInt(unsafe.String(unsafe.SliceData(b), len(b)), 10, 64)
}

func parseUint64Bytes(b []byte) (uint64, error) {
	return strconv.ParseUint(unsafe.String(unsafe.SliceData(b), len(b)), 10, 64)
}

func parseFloat64Bytes(b []byte) (float64, error) {
	return strconv.ParseFloat(unsafe.String(unsafe.SliceData(b), len(b)), 64)
}

func setStringField(fv reflect.Value, ff *flatField, s string) {
	if ff.isPtr {
		if fv.IsNil() {
			fv.Set(reflect.New(ff.baseType))
		}
		fv.Elem().SetString(s)
		return
	}
	fv.SetString(s)
}

func setBoolField(fv reflect.Value, ff *flatField, b bool) {
	if ff.isPtr {
		if fv.IsNil() {
			fv.Set(reflect.New(ff.baseType))
		}
		fv.Elem().SetBool(b)
		return
	}
	fv.SetBool(b)
}

func setIntField(fv reflect.Value, ff *flatField, n int64) {
	if ff.isPtr {
		if fv.IsNil() {
			fv.Set(reflect.New(ff.baseType))
		}
		if !fv.Elem().OverflowInt(n) {
			fv.Elem().SetInt(n)
		}
		return
	}
	if !fv.OverflowInt(n) {
		fv.SetInt(n)
	}
}

func setUintField(fv reflect.Value, ff *flatField, u uint64) {
	if ff.isPtr {
		if fv.IsNil() {
			fv.Set(reflect.New(ff.baseType))
		}
		if !fv.Elem().OverflowUint(u) {
			fv.Elem().SetUint(u)
		}
		return
	}
	if !fv.OverflowUint(u) {
		fv.SetUint(u)
	}
}

func setFloatField(fv reflect.Value, ff *flatField, f float64) {
	if ff.isPtr {
		if fv.IsNil() {
			fv.Set(reflect.New(ff.baseType))
		}
		if !fv.Elem().OverflowFloat(f) {
			fv.Elem().SetFloat(f)
		}
		return
	}
	if !fv.OverflowFloat(f) {
		fv.SetFloat(f)
	}
}

func parseJSONTag(f reflect.StructField) (name string, omitEmpty bool, stringOpt bool) {
	tag := f.Tag.Get("json")
	if tag == "-" {
		return "", false, false
	}
	n, opts, _ := strings.Cut(tag, ",")
	if n == "" {
		n = f.Name
	}
	for opts != "" {
		var opt string
		opt, opts, _ = strings.Cut(opts, ",")
		switch opt {
		case "omitempty", "omitzero":
			omitEmpty = true
		case "string":
			stringOpt = true
		}
	}
	return n, omitEmpty, stringOpt
}

// jsonName is the key encoding/json names a field by: its json tag's name, the
// field's own name when the tag names none, "" for a field json leaves out.
func jsonName(f reflect.StructField) string {
	tag := f.Tag.Get("json")
	if tag == "-" {
		return ""
	}
	if name, _, _ := strings.Cut(tag, ","); name != "" {
		return name
	}
	return f.Name
}

// Legacy fallback for structs with custom MarshalJSON, tagged anonymous embeds,
// or ,string tag options.
func encodeRowLegacy(src any) ([]byte, error) {
	m := dbStructToMap(reflect.ValueOf(src))
	if m == nil {
		return json.Marshal(src)
	}
	if legacy, err := json.Marshal(src); err == nil {
		var old map[string]any
		if exact(legacy, &old) == nil {
			union(m, old)
		}
	}
	return json.Marshal(m)
}

func dbStructToMap(v reflect.Value) map[string]any {
	v = dbDeref(v)
	if !v.IsValid() || v.Kind() != reflect.Struct {
		return nil
	}

	sc := getStructCodec(v.Type())
	result := make(map[string]any, len(sc.fields))

	for i := range sc.fields {
		fc := &sc.fields[i]
		if fc.datastoreSkip {
			continue
		}
		fv := v.Field(fc.index)
		if fc.anonymous {
			sub := dbStructToMap(fv)
			for k, val := range sub {
				result[k] = val
			}
			continue
		}
		result[fc.camelName] = dbToVal(fv)
	}

	return result
}

func dbToVal(v reflect.Value) any {
	if v.Kind() == reflect.Ptr || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}

	if dbImplementsMarshaler(v) {
		return v.Interface()
	}

	switch v.Kind() {
	case reflect.Struct:
		return dbStructToMap(v)
	case reflect.Slice:
		if v.IsNil() {
			return nil
		}
		if dbIsRecursiveElem(v.Type().Elem()) {
			out := make([]any, v.Len())
			for i := 0; i < v.Len(); i++ {
				out[i] = dbToVal(v.Index(i))
			}
			return out
		}
		return v.Interface()
	case reflect.Map:
		if v.IsNil() {
			return nil
		}
		if dbIsRecursiveElem(v.Type().Elem()) {
			out := make(map[string]any)
			for _, k := range v.MapKeys() {
				out[k.String()] = dbToVal(v.MapIndex(k))
			}
			return out
		}
		return v.Interface()
	default:
		if !v.IsValid() {
			return nil
		}
		return v.Interface()
	}
}

func exact(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	return d.Decode(v)
}

func union(m map[string]any, old map[string]any) bool {
	added := false
	for k, ov := range old {
		mv, held := m[k]
		if !held {
			m[k], added = ov, true
			continue
		}
		switch o := ov.(type) {
		case map[string]any:
			if mm, ok := asObject(mv); ok && union(mm, o) {
				m[k], added = mm, true
			}
		case []any:
			ml, ok := asList(mv)
			if !ok || len(ml) != len(o) {
				continue
			}
			grew := false
			for i := range ml {
				om, ook := o[i].(map[string]any)
				mm, mok := asObject(ml[i])
				if ook && mok && union(mm, om) {
					ml[i], grew = mm, true
				}
			}
			if grew {
				m[k], added = ml, true
			}
		}
	}
	return added
}

func asObject(v any) (map[string]any, bool) {
	if m, ok := v.(map[string]any); ok {
		return m, true
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	var m map[string]any
	if exact(b, &m) != nil || m == nil {
		return nil, false
	}
	return m, true
}

func asList(v any) ([]any, bool) {
	if l, ok := v.([]any); ok {
		return l, true
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	var l []any
	if exact(b, &l) != nil || l == nil {
		return nil, false
	}
	return l, true
}

func dbImplementsMarshaler(v reflect.Value) bool {
	if !v.IsValid() {
		return false
	}
	t := v.Type()
	if t.Implements(jsonMarshalerType) {
		return true
	}
	if v.CanAddr() && reflect.PtrTo(t).Implements(jsonMarshalerType) {
		return true
	}
	return false
}

// dbIsRecursiveElem returns true if the element type is a struct that
// doesn't implement json.Marshaler (needs recursive Go-name serialization).
func dbIsRecursiveElem(t reflect.Type) bool {
	if t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return false
	}
	if t.Implements(jsonMarshalerType) || reflect.PtrTo(t).Implements(jsonMarshalerType) {
		return false
	}
	return true
}

// dbLcFirst lowercases the first rune of a string.
func dbLcFirst(s string) string {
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
	r := []rune(s)
	r[0] = unicode.ToLower(r[0])
	return string(r)
}

// dbDeref dereferences pointer values.
func dbDeref(v reflect.Value) reflect.Value {
	for v.Kind() == reflect.Ptr {
		if v.IsNil() {
			return v
		}
		v = v.Elem()
	}
	return v
}
