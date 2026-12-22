package nvim

import (
	"bytes"
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Shougo/goda.vim/internal/msgpack"
	"github.com/Shougo/goda.vim/sdk"
	"go.ymotongpoo.com/pbt"
)

type (
	named      string
	base       struct{ A, B int }
	pointerMar struct{ N int }
	textKey    string
	loop       struct{ Next *loop }
)

func (*pointerMar) MarshalJSON() ([]byte, error) { return []byte(`"mine"`), nil }

func (k textKey) MarshalText() ([]byte, error) { return []byte("<" + string(k) + ">"), nil }

// sameWire checks that typed(v) and sdk.Generic(v) are the same msgpack, or
// both errors.
func sameWire(t interface {
	Helper()
	Fatalf(string, ...any)
}, v any) {
	t.Helper()
	got, gerr := typed(v)
	want, werr := sdk.Generic(v)
	if (gerr != nil) != (werr != nil) {
		t.Fatalf("typed(%#v): error %v, sdk.Generic: %v", v, gerr, werr)
	}
	if werr != nil {
		return
	}
	a, err := msgpack.Encode(got)
	if err != nil {
		t.Fatalf("msgpack.Encode(typed(%#v)): %v", v, err)
	}
	b, err := msgpack.Encode(want)
	if err != nil {
		t.Fatalf("msgpack.Encode(sdk.Generic(%#v)): %v", v, err)
	}
	if !bytes.Equal(a, b) {
		t.Fatalf("%#v:\ntyped       %x\nsdk.Generic %x", v, a, b)
	}
}

func TestTypedSameAsGeneric(t *testing.T) {
	negZero := math.Copysign(0, -1)
	n := 3
	for _, tc := range []struct {
		name   string
		v      any
		direct bool // without sdk.Generic
	}{
		{"nil", nil, true},
		{"floats", []float64{0, negZero, 1, -2, 0.5, 1e20, 1e21, 1e-7, 1 << 62, 1 << 63, -1 << 63, math.MaxFloat64}, true},
		{"float32", []float32{0.1, 16777216, 1e21}, true},
		{"NaN", math.NaN(), false},
		{"Inf", []any{math.Inf(1)}, false},
		{"integers", []any{int8(-1), uint16(9), uint64(math.MaxInt64), uint64(math.MaxInt64 + 1), uint64(math.MaxUint64), uintptr(4)}, true},
		{"bad utf-8", []named{"a\xff\xfeb", "\xe3\x81", "あ\x80"}, true},
		{"bad utf-8 keys", map[string]int{"\xff": 1}, false},
		{"html", []named{"<&>\u2028"}, true},
		{"nil slice", []int(nil), true},
		{"empty slice", []int{}, true},
		{"nil map", map[string]int(nil), true},
		{"bytes", struct{ B []byte }{[]byte("abc")}, false},
		{"array of bytes", [2]byte{1, 2}, true},
		{"array", [2]string{"a", "b"}, true},
		{"named keys", map[named]int{"a": 1}, true},
		{"text keys", map[textKey]int{"a": 1}, false},
		{"int keys", map[int]int{2: 1}, false},
		{"pointers", []*int{&n, nil}, true},
		{"no tag, unexported", struct {
			Foo int
			bar int
		}{1, 2}, true},
		{"omitempty", struct {
			S  string          `json:"s,omitempty"`
			N  int             `json:"n,omitempty"`
			B  bool            `json:"b,omitempty"`
			F  float64         `json:"f,omitempty"`
			Z  float64         `json:"z,omitempty"`
			P  *int            `json:"p,omitempty"`
			I  any             `json:"i,omitempty"`
			L  []int           `json:"l,omitempty"`
			M  map[string]int  `json:"m,omitempty"`
			A0 [0]int          `json:"a0,omitempty"`
			A  [1]int          `json:"a,omitempty"`
			St base            `json:"st,omitempty"`
			Q  *int            `json:"q,omitempty"`
			X  map[string]bool `json:"-"`
		}{Z: negZero, L: []int{}, M: map[string]int{}, Q: new(int)}, true},
		{"embedded", struct {
			base
			C int
		}{base{1, 2}, 3}, false},
		{"option string", struct {
			N int `json:"n,string"`
		}{1}, false},
		{"option omitzero", struct {
			T base `json:"t,omitzero"`
		}{}, false},
		{"name with -", struct {
			N int `json:"a-b"`
		}{1}, false},
		{"name twice", struct {
			A int `json:"B"`
			B int
		}{1, 2}, false},
		{"marshalers", []any{time.Unix(0, 0).UTC(), json.RawMessage(`{"a":1.0}`)}, false},
		{"marshaler of the pointer", []pointerMar{{1}}, false},
		{"marshaler, not addressable", struct{ P pointerMar }{}, false},
		{"nil marshaler", []*pointerMar{nil}, true},
		{"json.Number", []any{json.Number("1.50"), json.Number("")}, false},
		{"duration", time.Second, true},
		{"channel", make(chan int), false},
		{"cycle", func() any { l := &loop{}; l.Next = l; return l }(), false},
		{"deep", func() any {
			l := &loop{}
			for range 200 {
				l = &loop{l}
			}
			return l
		}(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := direct(reflect.ValueOf(tc.v), 0); ok != tc.direct {
				t.Errorf("direct: %v, want %v", ok, tc.direct)
			}
			if tc.name == "cycle" {
				if _, err := typed(tc.v); err == nil || !strings.Contains(err.Error(), "cycle") {
					t.Errorf("cycle: error %v", err)
				}
				return
			}
			sameWire(t, tc.v)
		})
	}
}

// small is a struct in another.
type small struct {
	Word named   `json:"word"`
	N    int     `json:"n,omitempty"`
	F    float64 `json:"f"`
}

// everyKind has a field of each kind direct converts.
type everyKind struct {
	I8   int8             `json:"i8"`
	I64  int64            `json:"i64,omitempty"`
	U64  uint64           `json:"u64"`
	F32  float32          `json:"f32,omitempty"`
	F64  float64          `json:"f64"`
	B    bool             `json:"b,omitempty"`
	S    string           `json:"s,omitempty"`
	Name named            `json:"name"`
	P    *int             `json:"p"`
	PO   *string          `json:"po,omitempty"`
	L    []float64        `json:"l" pbt:"max=4"`
	LO   []named          `json:"lo,omitempty" pbt:"max=4"`
	M    map[string]int64 `json:"m" pbt:"max=4"`
	St   small            `json:"st,omitempty"`
	LSt  []small          `json:"lst" pbt:"max=3"`
	Any  any              `json:"any"`
	Bare int
}

// Any value is the same on the wire as through sdk.Generic, and does not go
// through it. The strings of named are of any bytes; the others, which are
// the keys of the maps too, are in UTF-8. The floats are finite: NaN and the
// infinities are errors.
func TestPBTTypedSameAsGeneric(t *testing.T) {
	anyBytes := pbt.Map(pbt.SliceOfN(pbt.IntRange(0, 255), 0, 8), func(b []int) named {
		s := make([]byte, len(b))
		for i, c := range b {
			s[i] = byte(c)
		}
		return named(s)
	})
	// Integral ones often: they become integers.
	floats := pbt.OneOf(pbt.Float64(), pbt.Map(pbt.IntRange(-1000, 1000), func(n int) float64 { return float64(n) }))
	gen := pbt.Make[everyKind](pbt.WithType(text()), pbt.WithType(anyBytes),
		pbt.WithType(valuesWith(floats)), pbt.WithType(floats))
	pbt.Check(t, func(t *pbt.T) {
		v := gen.Draw(t, "value")
		if _, ok := direct(reflect.ValueOf(v), 0); !ok {
			t.Fatalf("not direct: %#v", v)
		}
		sameWire(t, v)
		sameWire(t, []any{"name", &v, map[string]any{"items": []everyKind{v}}})
	})
}

// BenchmarkTyped is what a request of a completion sends: its items, a
// typed slice.
func BenchmarkTyped(b *testing.B) {
	type item struct {
		Word string `json:"word"`
		Abbr string `json:"abbr,omitempty"`
		Menu string `json:"menu,omitempty"`
		Kind string `json:"kind,omitempty"`
		Info string `json:"info,omitempty"`
		Ref  string `json:"user_data,omitempty"`
	}
	items := make([]item, 500)
	for i := range items {
		items[i] = item{Word: "completeWord", Menu: "[LSP]", Kind: "Function", Info: "func(ctx context.Context) error", Ref: "12:3"}
	}
	args := []any{map[string]any{"items": items, "seq": int64(3)}}
	for _, c := range []struct {
		name string
		fn   func(any) (any, error)
	}{{"typed", typed}, {"sdk.Generic", sdk.Generic}} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				v, err := c.fn(args)
				if err != nil {
					b.Fatal(err)
				}
				if _, err := msgpack.Encode(v); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
