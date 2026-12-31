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
	"sync"
	"time"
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
	index             []int
	fastIdx           int // >= 0 when len(index) == 1 and no pointer embed
	hasPtrParent      bool
	camelName         string
	jsonTag           string
	jsonOmitEmpty     bool
	jsonStringOpt     bool
	datastoreSkip     bool
	shadowedPrimary   bool // another field wins this camelName
	legacyBlocked     bool // jsonTag is empty, equals camelName, or is claimed by a primary key
	ft                reflect.Type
	isPtr             bool
	baseType          reflect.Type
	baseKind          reflect.Kind
	isTime            bool
	isMarshaler       bool
	isUnmarshaler     bool
	isTextMarshaler   bool
	isTextUnmarshaler bool
	isBytes           bool
	isRecursive       bool
	isSliceRecursive  bool
	sliceElemType     reflect.Type
	sliceElemIsPtr    bool
	isMapRecursive    bool
	isStringSlice     bool
	isStringMap       bool
	isInt64Map        bool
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
		// A row read into a map is the row.
		return json.Unmarshal(data, dst)
	}

	if p, ok := dst.(interface{ Preset() }); ok {
		p.Preset()
	}

	item := decoderPool.Get().(*decoderPoolItem)
	item.r.Reset(data)
	item.dec.Reset(&item.r)
	err := decodeStructFromJSON(item.dec, v)
	decoderPool.Put(item)
	return err
}
