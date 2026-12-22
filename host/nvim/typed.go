package nvim

import (
	"encoding"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Shougo/goda.vim/sdk"
)

// typed is v, a value of any type, as generic values for the msgpack codec:
// what sdk.Generic gives on the wire, without its JSON round trip, which
// costs much for long lists (the items of a completion). A v with something
// that is not simple in JSON (see direct) goes through sdk.Generic.
func typed(v any) (any, error) {
	if out, ok := direct(reflect.ValueOf(v), 0); ok {
		return out, nil
	}
	return sdk.Generic(v)
}

// maxDepth is how deep direct goes: a value deeper is left to
// encoding/json, which finds the cycles.
const maxDepth = 100

// direct converts v as encoding/json writes it. ok is false for what is left
// to it: the types with a method of their own for JSON, []byte (base64),
// the structs that structOf leaves, the maps whose keys are not strings, a
// key not in UTF-8 (two may become the same), and what is an error.
func direct(v reflect.Value, depth int) (_ any, ok bool) {
	if !v.IsValid() {
		return nil, true // nil
	}
	t := v.Type()
	if depth > maxDepth || t.PkgPath() != "" && marshals(t) {
		return nil, false
	}
	switch v.Kind() {
	case reflect.Bool:
		return v.Bool(), true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int(), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		// Past int64, a json.Number is a float for the codec.
		if n := v.Uint(); n > 1<<63-1 {
			return json.Number(strconv.FormatUint(n, 10)), true
		}
		return int64(v.Uint()), true
	case reflect.Float32, reflect.Float64:
		// The digits JSON writes: an integral float becomes an integer.
		// (NaN and the infinities are errors.)
		b, err := json.Marshal(v.Interface())
		return json.Number(b), err == nil
	case reflect.String:
		return validString(v.String()), true
	case reflect.Interface, reflect.Pointer:
		if v.IsNil() {
			return nil, true
		}
		return direct(v.Elem(), depth+1)
	case reflect.Slice:
		if v.IsNil() {
			return nil, true
		}
		if t.Elem().Kind() == reflect.Uint8 {
			return nil, false
		}
		return directList(v, depth)
	case reflect.Array:
		return directList(v, depth)
	case reflect.Map:
		return directMap(v, depth)
	case reflect.Struct:
		return directStruct(v, depth)
	}
	return nil, false
}

func directList(v reflect.Value, depth int) (any, bool) {
	out := make([]any, v.Len())
	for i := range out {
		e, ok := direct(v.Index(i), depth+1)
		if !ok {
			return nil, false
		}
		out[i] = e
	}
	return out, true
}

func directMap(v reflect.Value, depth int) (any, bool) {
	if k := v.Type().Key(); k.Kind() != reflect.String || k.PkgPath() != "" && marshals(k) {
		return nil, false
	}
	if v.IsNil() {
		return nil, true
	}
	out := make(map[string]any, v.Len())
	for it := v.MapRange(); it.Next(); {
		k := it.Key().String()
		e, ok := direct(it.Value(), depth+1)
		if !ok || !utf8.ValidString(k) {
			return nil, false
		}
		out[k] = e
	}
	return out, true
}

func directStruct(v reflect.Value, depth int) (any, bool) {
	s := structOf(v.Type())
	if !s.simple {
		return nil, false
	}
	out := make(map[string]any, len(s.fields))
	for _, f := range s.fields {
		e := v.Field(f.index)
		if f.omitEmpty && empty(e) {
			continue
		}
		g, ok := direct(e, depth+1)
		if !ok {
			return nil, false
		}
		out[f.name] = g
	}
	return out, true
}

// validString is s with U+FFFD for each byte not in UTF-8, as JSON has it.
func validString(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	return string([]rune(s))
}

// empty is what "omitempty" leaves out.
func empty(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return v.Len() == 0
	case reflect.Struct:
		return false
	}
	return v.IsZero()
}

// structType is how a struct is written: its fields, when it is simple.
type structType struct {
	simple bool
	fields []structField
}

type structField struct {
	index     int
	name      string
	omitEmpty bool
}

// structTypes and marshalers keep structOf and marshals by reflect.Type.
var structTypes, marshalers sync.Map

// structOf is the structType of t. It is not simple with an embedded field,
// an option of a tag other than "omitempty", a name of other than letters,
// digits and "_", or a name twice.
func structOf(t reflect.Type) *structType {
	if s, ok := structTypes.Load(t); ok {
		return s.(*structType)
	}
	s := &structType{simple: true}
	seen := map[string]bool{}
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if !f.Anonymous && !f.IsExported() || tag == "-" {
			continue
		}
		name, option, _ := strings.Cut(tag, ",")
		if name == "" {
			name = f.Name
		}
		if f.Anonymous || option != "" && option != "omitempty" || !simpleName(name) || seen[name] {
			s = &structType{}
			break
		}
		seen[name] = true
		s.fields = append(s.fields, structField{i, name, option != ""})
	}
	structTypes.Store(t, s)
	return s
}

func simpleName(name string) bool {
	for _, r := range name {
		if r != '_' && (r < '0' || '9' < r) && (r < 'A' || 'Z' < r) && (r < 'a' || 'z' < r) {
			return false
		}
	}
	return true
}

var (
	jsonMarshaler = reflect.TypeFor[json.Marshaler]()
	textMarshaler = reflect.TypeFor[encoding.TextMarshaler]()
	jsonNumber    = reflect.TypeFor[json.Number]()
)

// marshals reports whether encoding/json does not write t by its kind: it or
// its pointer has a method for that (MarshalJSONTo is that of
// encoding/json/v2), or it is json.Number.
func marshals(t reflect.Type) bool {
	if m, ok := marshalers.Load(t); ok {
		return m.(bool)
	}
	p := reflect.PointerTo(t)
	_, to := p.MethodByName("MarshalJSONTo")
	m := to || t == jsonNumber || p.Implements(jsonMarshaler) || p.Implements(textMarshaler) ||
		t.Implements(jsonMarshaler) || t.Implements(textMarshaler)
	marshalers.Store(t, m)
	return m
}
