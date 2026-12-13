package sdk

import (
	"context"
	"strings"
	"testing"
)

// cwdHost answers every Call with its cwd.
type cwdHost struct{ cwd string }

func (h cwdHost) Meta() Meta                                        { return Meta{Host: "vim"} }
func (h cwdHost) Call(context.Context, string, ...any) (any, error) { return h.cwd, nil }
func (h cwdHost) Notify(context.Context, string, ...any) error      { return nil }
func (h cwdHost) Eval(context.Context, string) (any, error)         { return nil, nil }
func (h cwdHost) Cmd(context.Context, string) error                 { return nil }

func TestPure(t *testing.T) {
	greet := Pure2(func(name string, times Opt[int]) (string, error) {
		return strings.Repeat("hello, "+name+";", times.Or(1)), nil
	})
	for _, c := range []struct {
		params []any
		want   any
		err    string
	}{
		{[]any{"world"}, "hello, world;", ""},
		// As each transport gives a number.
		{[]any{"world", int64(2)}, "hello, world;hello, world;", ""},
		{[]any{"world", float64(2)}, "hello, world;hello, world;", ""},
		// v:null is given: its zero value.
		{[]any{"world", nil}, "", ""},
		{[]any{}, nil, "1 to 2 arguments expected, got 0"},
		{[]any{"world", 1, 2}, nil, "1 to 2 arguments expected, got 3"},
		{[]any{"world", "x"}, nil, "argument 2: "},
	} {
		got, err := greet(context.Background(), nil, c.params)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%v: err = %v, want %q", c.params, err, c.err)
			}
			if got != nil {
				t.Errorf("%v: got %#v with an error, want nil", c.params, got)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%v: got %#v, %v, want %#v", c.params, got, err, c.want)
		}
	}
}

func TestOpt(t *testing.T) {
	var set Opt[int]
	set.Set = true
	if set.Or(4) != 0 {
		t.Errorf("Or of a zero value given = %d, want 0", set.Or(4))
	}
	if (Opt[int]{}).Or(4) != 4 {
		t.Errorf("Or of none = %d, want 4", (Opt[int]{}).Or(4))
	}
	var got []Opt[string]
	h := Pure2(func(a, b Opt[string]) (any, error) {
		got = []Opt[string]{a, b}
		return nil, nil
	})
	if _, err := h(context.Background(), nil, []any{"x"}); err != nil {
		t.Fatal(err)
	}
	if !got[0].Set || got[0].Value != "x" || got[1].Set {
		t.Errorf("got %+v, want x set and the second not", got)
	}
}

func TestFunc(t *testing.T) {
	h := Func1(func(ctx context.Context, h Host, name string) (string, error) {
		cwd, err := h.Call(ctx, "getcwd")
		if err != nil {
			return "", err
		}
		return name + " in " + cwd.(string), nil
	})
	got, err := h(context.Background(), cwdHost{"/tmp"}, []any{"x"})
	if err != nil || got != "x in /tmp" {
		t.Errorf("got %#v, %v", got, err)
	}
	// No argument: one is an error.
	h0 := Func0(func(context.Context, Host) (int, error) { return 1, nil })
	if _, err := h0(context.Background(), nil, []any{1}); err == nil {
		t.Error("Func0 with an argument: no error")
	}
	// A struct is returned as it is: the transports encode it.
	type item struct {
		Word string `json:"word"`
	}
	hs := Pure0(func() (item, error) { return item{"w"}, nil })
	if got, err := hs(context.Background(), nil, nil); err != nil || got != (item{"w"}) {
		t.Errorf("got %#v, %v", got, err)
	}
}

func TestFuncArity(t *testing.T) {
	params := []any{int64(1), int64(2), int64(3), int64(4), int64(5)}
	for name, c := range map[string]struct {
		h    Handler
		n    int
		want any
	}{
		"Pure3": {Pure3(func(a, b, c int) (int, error) { return a + b + c, nil }), 3, 6},
		"Pure4": {Pure4(func(a, b, c, d int) (int, error) { return a + b + c + d, nil }), 4, 10},
		"Pure5": {Pure5(func(a, b, c, d, e int) (int, error) { return a + b + c + d + e, nil }), 5, 15},
		"Func5": {Func5(func(_ context.Context, _ Host, a, b, c, d, e int) (int, error) {
			return a + b + c + d + e, nil
		}), 5, 15},
	} {
		got, err := c.h(context.Background(), nil, params[:c.n])
		if err != nil || got != c.want {
			t.Errorf("%s: got %#v, %v, want %v", name, got, err, c.want)
		}
	}
}

func TestFuncOptOrder(t *testing.T) {
	defer func() {
		r := recover()
		if s, _ := r.(string); !strings.Contains(s, "sdk.Pure2: argument 2 is required after an optional one") {
			t.Errorf("recovered %v", r)
		}
	}()
	Pure2(func(Opt[int], int) (any, error) { return nil, nil })
}
