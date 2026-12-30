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
	"encoding/json"
	"encoding/json/jsontext"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unsafe"
)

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
