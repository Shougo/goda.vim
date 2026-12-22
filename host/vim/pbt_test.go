package vim

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"reflect"
	"slices"
	"testing"
	"unicode"

	"github.com/Shougo/goda.vim/internal/jsonval"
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

// generic is the values a handler gets from Vim (jsonval): nil, bool,
// int64, float64, string, []any and map[string]any. JSON has no NaN nor
// infinities.
func generic() pbt.Gen[any] {
	leaf := pbt.OneOf(
		pbt.Just[any](nil),
		pbt.AsAny(pbt.Bool()),
		pbt.AsAny(pbt.Int64()),
		pbt.AsAny(pbt.Float64()),
		pbt.AsAny(text()),
	)
	return pbt.Recursive(leaf, func(self pbt.Gen[any]) pbt.Gen[any] {
		return pbt.OneOf(
			pbt.AsAny(pbt.SliceOfN(self, 0, 6)),
			pbt.AsAny(pbt.MapOfN(text(), self, 0, 6)),
		)
	})
}

// hasWholeFloat reports whether v holds a float without a fraction, which
// JSON would write as an integer but for floats().
func hasWholeFloat(v any) bool {
	switch x := v.(type) {
	case float64:
		return x == float64(int64(x))
	case []any:
		if slices.ContainsFunc(x, hasWholeFloat) {
			return true
		}
	case map[string]any:
		for _, e := range x {
			if hasWholeFloat(e) {
				return true
			}
		}
	}
	return false
}

// What the plugin writes (send) is read back as it was: a whole float stays
// a float (1.0), as Vim must see a Float.
func TestPBTWireRoundTrip(t *testing.T) {
	pbt.Check(t, func(t *pbt.T) {
		v := generic().Draw(t, "v")
		t.Classify(hasWholeFloat(v), "whole float")
		b, err := json.Marshal(floats(v))
		if err != nil {
			t.Fatalf("json.Marshal(floats(%#v)): %v", v, err)
		}
		got, err := jsonval.Decode(b)
		if err != nil {
			t.Fatalf("jsonval.Decode(%s): %v", b, err)
		}
		if !reflect.DeepEqual(got, v) {
			t.Fatalf("jsonval.Decode(%s):\n got %#v\nwant %#v", b, got, v)
		}
	})
}

// serveOne sends one request line to ServeIO and returns the "result" (or
// "error") of the answer with id 1.
func serveOne(t *pbt.T, table map[string]sdk.Handler, req []any) map[string]any {
	t.Helper()
	line, err := json.Marshal(floats(req))
	if err != nil {
		t.Fatalf("json.Marshal(%#v): %v", req, err)
	}
	var out bytes.Buffer
	in := bytes.NewReader(append(line, '\n'))
	if err := ServeIO(context.Background(), in, &out, table, func(string, ...any) {}); err != nil {
		t.Fatalf("ServeIO(%s): %v", line, err)
	}
	r := bufio.NewReader(&out)
	for {
		l, err := r.ReadBytes('\n')
		if err == io.EOF {
			t.Fatalf("no answer to %s in %q", line, out.String())
		}
		msg, derr := jsonval.Decode(l)
		m, ok := msg.([]any)
		if derr != nil || !ok || len(m) != 2 {
			t.Fatalf("malformed answer %q: %v", l, derr)
		}
		if m[0] == int64(1) {
			env, _ := m[1].(map[string]any)
			return env
		}
	}
}

// A request goes through the channel and back: what a handler returns is
// what it was given (the "echo" of TestEcho for every value).
func TestPBTServeEcho(t *testing.T) {
	table := testTable()
	pbt.Check(t, func(t *pbt.T) {
		args := pbt.SliceOfN(generic(), 0, 4).Draw(t, "args")
		env := serveOne(t, table, []any{int64(1), append([]any{"t.echo"}, args...)})
		want := args
		if want == nil {
			want = []any{}
		}
		if got, ok := env["result"]; !ok || !reflect.DeepEqual(got, want) {
			t.Fatalf("answer = %#v, want result %#v", env, want)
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

// A typed result (a struct, as sdk.Func handlers return) reaches Vim in its
// JSON shape, and sdk.Decode gives it back.
func TestPBTServeTyped(t *testing.T) {
	gen := pbt.Make[candidate](pbt.WithType(text()))
	pbt.Check(t, func(t *pbt.T) {
		want := gen.Draw(t, "candidate")
		table := map[string]sdk.Handler{
			"t.typed": func(context.Context, sdk.Host, []any) (any, error) { return want, nil },
		}
		env := serveOne(t, table, []any{int64(1), []any{"t.typed"}})
		res, ok := env["result"]
		if !ok {
			t.Fatalf("answer = %#v", env)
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
