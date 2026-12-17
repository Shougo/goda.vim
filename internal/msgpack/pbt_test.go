package msgpack

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"testing"
	"unicode"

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

// generic is the values Decode gives (but Ext): nil, bool, int64, uint64
// past int64, float64 (NaN and the infinities included), string, []any and
// map[string]any.
func generic() pbt.Gen[any] {
	leaf := pbt.OneOf(
		pbt.Just[any](nil),
		pbt.AsAny(pbt.Bool()),
		pbt.AsAny(pbt.Int64()),
		pbt.AsAny(pbt.Uint64Range(math.MaxInt64+1, math.MaxUint64)),
		pbt.AsAny(pbt.AnyFloat64()),
		pbt.AsAny(text()),
	)
	return pbt.Recursive(leaf, func(self pbt.Gen[any]) pbt.Gen[any] {
		return pbt.OneOf(
			pbt.AsAny(pbt.SliceOfN(self, 0, 6)),
			pbt.AsAny(pbt.MapOfN(text(), self, 0, 6)),
		)
	})
}

func decodeOne(t *pbt.T, b []byte) any {
	t.Helper()
	d := NewDecoder(bytes.NewReader(b))
	v, err := d.Decode()
	if err != nil {
		t.Fatalf("Decode(% x): %v", b, err)
	}
	if rest, err := d.Decode(); err == nil {
		t.Fatalf("Decode(% x): %#v left after the value", b, rest)
	}
	return v
}

// A value Decode gives comes back from Encode as it was.
func TestPBTRoundTrip(t *testing.T) {
	pbt.Check(t, func(t *pbt.T) {
		v := generic().Draw(t, "v")
		_, isList := v.([]any)
		_, isMap := v.(map[string]any)
		t.Classify(isList || isMap, "container")
		b, err := Encode(v)
		if err != nil {
			t.Fatalf("Encode(%#v): %v", v, err)
		}
		if got := decodeOne(t, b); !same(got, v) {
			t.Fatalf("Decode(Encode(v)):\n got %#v\nwant %#v", got, v)
		}
	})
}

// The other kinds Encode takes come back as the generic ones: the integers
// as int64, float32 as float64, []string as []any, []byte as a string (as
// Neovim's clients read bin) and json.Number as an integer or a float.
func TestPBTRoundTripTyped(t *testing.T) {
	pbt.Check(t, func(t *pbt.T) {
		var v, want any
		switch pbt.IntRange(0, 9).Draw(t, "kind") {
		case 0:
			n := pbt.Integer[int8]().Draw(t, "n")
			v, want = n, int64(n)
		case 1:
			n := pbt.Integer[int16]().Draw(t, "n")
			v, want = n, int64(n)
		case 2:
			n := pbt.Int32().Draw(t, "n")
			v, want = n, int64(n)
		case 3:
			n := pbt.Int().Draw(t, "n")
			v, want = n, int64(n)
		case 4:
			n := pbt.Uint32().Draw(t, "n")
			v, want = n, int64(n)
		case 5:
			n := pbt.Uint64Range(0, math.MaxInt64).Draw(t, "n")
			v, want = n, int64(n)
		case 6:
			f := pbt.Float32().Draw(t, "f")
			v, want = f, float64(f)
		case 7:
			ss := pbt.SliceOf(text()).Draw(t, "ss")
			l := make([]any, len(ss))
			for i, s := range ss {
				l[i] = s
			}
			v, want = ss, l
		case 8:
			b := pbt.Bytes().Draw(t, "b")
			v, want = b, string(b)
		case 9:
			if pbt.Bool().Draw(t, "integral") {
				n := pbt.Int64().Draw(t, "n")
				v, want = json.Number(strconv.FormatInt(n, 10)), n
			} else {
				f := pbt.Float64().Draw(t, "f")
				s := strconv.FormatFloat(f, 'g', -1, 64)
				v, want = json.Number(s), f
				if n, err := strconv.ParseInt(s, 10, 64); err == nil {
					// "100" is an integer, "1e+06" and "0.5" are not.
					want = n
				}
			}
		}
		b, err := Encode(v)
		if err != nil {
			t.Fatalf("Encode(%#v): %v", v, err)
		}
		if got := decodeOne(t, b); !same(got, want) {
			t.Fatalf("Decode(Encode(%#v)):\n got %#v\nwant %#v", v, got, want)
		}
	})
}
