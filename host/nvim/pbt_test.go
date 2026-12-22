package nvim

import (
	"bytes"
	"context"
	"math"
	"reflect"
	"testing"
	"unicode"

	"github.com/Shougo/goda.vim/internal/msgpack"
	"github.com/Shougo/goda.vim/sdk"
	"go.ymotongpoo.com/pbt"
)

// fullwidth is the full-width forms (ＡＢＣ, ！) and the ideographic space.
var fullwidth = &unicode.RangeTable{R16: []unicode.Range16{
	{Lo: 0x3000, Hi: 0x3000, Stride: 1},
	{Lo: 0xff01, Hi: 0xff60, Stride: 1},
}}

// text is the strings of the editor: ASCII, Japanese, full-width forms and
// the rest of Unicode, up to 20 characters.
func text() pbt.Gen[string] {
	return pbt.StringOfN(pbt.OneOf(
		pbt.Rune(),
		pbt.RuneIn(unicode.Hiragana, unicode.Katakana, unicode.Han),
		pbt.RuneIn(fullwidth),
	), 0, 20)
}

// values is the values a handler gets from Neovim (internal/msgpack): nil,
// bool, int64, uint64 past int64, float64 (NaN and the infinities
// included), string, []any and map[string]any.
func values() pbt.Gen[any] { return valuesWith(pbt.AnyFloat64()) }

// valuesWith is values with the floats of floats.
func valuesWith(floats pbt.Gen[float64]) pbt.Gen[any] {
	leaf := pbt.OneOf(
		pbt.Just[any](nil),
		pbt.AsAny(pbt.Bool()),
		pbt.AsAny(pbt.Int64()),
		pbt.AsAny(pbt.Uint64Range(math.MaxInt64+1, math.MaxUint64)),
		pbt.AsAny(floats),
		pbt.AsAny(text()),
	)
	return pbt.Recursive(leaf, func(self pbt.Gen[any]) pbt.Gen[any] {
		return pbt.OneOf(
			pbt.AsAny(pbt.SliceOfN(self, 0, 6)),
			pbt.AsAny(pbt.MapOfN(text(), self, 0, 6)),
		)
	})
}

// same is reflect.DeepEqual, but NaN equals NaN.
func same(a, b any) bool {
	switch x := a.(type) {
	case float64:
		y, ok := b.(float64)
		return ok && (x == y || math.IsNaN(x) && math.IsNaN(y))
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !same(x[i], y[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			w, ok := y[k]
			if !ok || !same(v, w) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(a, b)
}

// serveOne sends the request [0, 1, method, params] to ServeIO and returns
// the error and the result of the response to it.
func serveOne(t *pbt.T, table map[string]sdk.Handler, method string, params []any) (errVal, result any) {
	t.Helper()
	req, err := msgpack.Encode([]any{int64(0), int64(1), method, params})
	if err != nil {
		t.Fatalf("msgpack.Encode(%#v): %v", params, err)
	}
	var out bytes.Buffer
	if err := ServeIO(context.Background(), bytes.NewReader(req), &out, table, func(string, ...any) {}); err != nil {
		t.Fatalf("ServeIO: %v", err)
	}
	d := msgpack.NewDecoder(&out)
	for {
		v, err := d.Decode()
		if err != nil {
			t.Fatalf("no response to request 1: %v", err)
		}
		m, ok := v.([]any)
		if ok && len(m) == 4 && m[0] == int64(1) && m[1] == int64(1) {
			return m[2], m[3]
		}
	}
}

// A request goes through msgpack-rpc and back: what a handler returns is
// what it was given (the "echo" of TestEcho for every value).
func TestPBTServeEcho(t *testing.T) {
	table := testTable()
	pbt.Check(t, func(t *pbt.T) {
		args := pbt.SliceOfN(values(), 0, 4).Draw(t, "args")
		errVal, got := serveOne(t, table, "t.echo", args)
		want := any(args)
		if args == nil {
			want = []any{}
		}
		if errVal != nil || !same(got, want) {
			t.Fatalf("response = %#v, %#v; want nil, %#v", errVal, got, want)
		}
	})
}

// candidate is a typed result: a completion item and what goes with it.
type candidate struct {
	Word    string            `json:"word"`
	Abbr    string            `json:"abbr,omitempty"`
	Dup     int               `json:"dup,omitempty"`
	Score   float64           `json:"score"`
	Kinds   []string          `json:"kinds" pbt:"max=4"`
	Attrs   map[string]int64  `json:"attrs" pbt:"max=4"`
	Nested  *candidate        `json:"nested,omitempty"`
	Skipped string            `json:"-" pbt:"-"`
	Extra   map[string]string `json:"extra,omitempty" pbt:"max=4"`
}

// omitted is c as JSON gives it back: an empty map of an omitempty field
// becomes nil, as it is not written.
func (c candidate) omitted() candidate {
	if len(c.Extra) == 0 {
		c.Extra = nil
	}
	if c.Nested != nil {
		n := c.Nested.omitted()
		c.Nested = &n
	}
	return c
}

// A typed result (a struct, as sdk.Func handlers return) reaches Neovim in
// its JSON shape, and sdk.Decode gives it back.
func TestPBTServeTyped(t *testing.T) {
	gen := pbt.Make[candidate](pbt.WithType(text()))
	pbt.Check(t, func(t *pbt.T) {
		want := gen.Draw(t, "candidate")
		table := map[string]sdk.Handler{
			"t.typed": func(context.Context, sdk.Host, []any) (any, error) { return want, nil },
		}
		errVal, res := serveOne(t, table, "t.typed", []any{})
		if errVal != nil {
			t.Fatalf("error = %#v", errVal)
		}
		var got candidate
		if err := sdk.Decode(res, &got); err != nil {
			t.Fatalf("sdk.Decode(%#v): %v", res, err)
		}
		if !reflect.DeepEqual(got, want.omitted()) {
			t.Fatalf("round trip:\n got %#v\nwant %#v", got, want.omitted())
		}
	})
}
