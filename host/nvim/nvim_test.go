package nvim

import (
	"context"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Shougo/goda.vim/internal/msgpack"
	"github.com/Shougo/goda.vim/sdk"
)

// testTable is a handful of handlers that exercise the transport.
func testTable() map[string]sdk.Handler {
	return map[string]sdk.Handler{
		"t.echo": func(_ context.Context, _ sdk.Host, p []any) (any, error) { return p, nil },
		"t.meta": func(_ context.Context, h sdk.Host, _ []any) (any, error) { return h.Meta().Host, nil },
		// Calls back into the editor and returns what it answered.
		"t.call": func(ctx context.Context, h sdk.Host, p []any) (any, error) {
			return h.Call(ctx, p[0].(string), p[1:]...)
		},
		// Passes a struct to the editor: the transport must make it encodable.
		"t.struct": func(ctx context.Context, h sdk.Host, _ []any) (any, error) {
			type arg struct {
				N    int    `json:"n"`
				Word string `json:"word"`
			}
			return h.Call(ctx, "f", arg{N: 5, Word: "w"})
		},
		"t.typed": func(context.Context, sdk.Host, []any) (any, error) {
			type pair struct {
				Event string   `json:"event"`
				Fts   []string `json:"filetypes"`
			}
			return []map[string]any{{"p": pair{"BufEnter", []string{"go"}}}}, nil
		},
		"t.notify": func(ctx context.Context, h sdk.Host, p []any) (any, error) {
			if err := h.Notify(ctx, "setline", 1, "x"); err != nil {
				return nil, err
			}
			return h.Call(ctx, "line", ".")
		},
		"t.cmd": func(ctx context.Context, h sdk.Host, p []any) (any, error) {
			return nil, h.Cmd(ctx, p[0].(string))
		},
		"t.eval": func(ctx context.Context, h sdk.Host, p []any) (any, error) {
			return h.Eval(ctx, p[0].(string))
		},
		"t.fail": func(context.Context, sdk.Host, []any) (any, error) { return nil, fmt.Errorf("deliberate") },
		"t.boom": func(context.Context, sdk.Host, []any) (any, error) { panic("kaboom") },
	}
}

// fakeEditor plays Neovim's side of the wire. It is written against the
// msgpack-rpc spec, so it proves the protocol logic (framing, ids, nested
// requests); host/e2e/e2e_test.go checks it against a real Neovim.
type fakeEditor struct {
	t   *testing.T
	to  io.WriteCloser // editor -> plugin
	dec *msgpack.Decoder
}

func startPlugin(t *testing.T, table map[string]sdk.Handler) *fakeEditor {
	t.Helper()
	toPluginR, toPluginW := io.Pipe()
	fromPluginR, fromPluginW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := ServeIO(context.Background(), toPluginR, fromPluginW, table, t.Logf)
		fromPluginW.Close()
		done <- err
	}()
	t.Cleanup(func() {
		toPluginW.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("plugin did not stop after the editor closed the channel")
		}
	})
	return &fakeEditor{t: t, to: toPluginW, dec: msgpack.NewDecoder(fromPluginR)}
}

func (e *fakeEditor) send(v any) {
	e.t.Helper()
	b, err := msgpack.Encode(v)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.to.Write(b); err != nil {
		e.t.Fatal(err)
	}
}

func (e *fakeEditor) recv() []any {
	e.t.Helper()
	type r struct {
		v   any
		err error
	}
	ch := make(chan r, 1)
	go func() { v, err := e.dec.Decode(); ch <- r{v, err} }()
	select {
	case x := <-ch:
		if x.err != nil {
			e.t.Fatal(x.err)
		}
		msg, ok := x.v.([]any)
		if !ok {
			e.t.Fatalf("not a message: %v", x.v)
		}
		return msg
	case <-time.After(5 * time.Second):
		e.t.Fatal("timed out waiting for the plugin")
		return nil
	}
}

// response checks the header of [1, id, error, result] and returns the rest.
func response(t *testing.T, msg []any, id int64) (errVal, result any) {
	t.Helper()
	if len(msg) != 4 || msg[0] != int64(1) || msg[1] != id {
		t.Fatalf("want a response to request %d, got %v", id, msg)
	}
	return msg[2], msg[3]
}

func TestEcho(t *testing.T) {
	ed := startPlugin(t, testTable())
	ed.send([]any{0, 7, "t.echo", []any{1, "two", []any{3.5, nil}}})
	e, res := response(t, ed.recv(), 7)
	if e != nil {
		t.Fatalf("unexpected error %v", e)
	}
	if want := []any{int64(1), "two", []any{3.5, nil}}; !reflect.DeepEqual(res, want) {
		t.Fatalf("got %v, want %v", res, want)
	}
}

func TestMeta(t *testing.T) {
	ed := startPlugin(t, testTable())
	ed.send([]any{0, 1, "t.meta", []any{}})
	if _, res := response(t, ed.recv(), 1); res != "nvim" {
		t.Fatalf("meta = %v", res)
	}
}

// The important case: the editor blocks in rpcrequest() while the handler
// calls back into the editor before the final response is sent.
func TestNestedHostCall(t *testing.T) {
	ed := startPlugin(t, testTable())
	ed.send([]any{0, 1, "t.call", []any{"getcompletion", "str", "function"}})

	// 1. The plugin asks the editor.
	req := ed.recv()
	if req[0] != int64(0) || req[2] != "nvim_call_function" {
		t.Fatalf("expected nvim_call_function request, got %v", req)
	}
	// Through goda#_ncall (the notifications before it run first).
	if want := []any{"goda#_ncall", []any{"getcompletion", []any{"str", "function"}}}; !reflect.DeepEqual(req[3], want) {
		t.Fatalf("params = %v, want %v", req[3], want)
	}
	// 2. The editor answers.
	ed.send([]any{1, req[1], nil, []any{"strlen", "strpart"}})
	// 3. The original request completes with that answer.
	e, res := response(t, ed.recv(), 1)
	if e != nil || !reflect.DeepEqual(res, []any{"strlen", "strpart"}) {
		t.Fatalf("got %v, %v", e, res)
	}
}

func TestStructArgumentsAreEncodable(t *testing.T) {
	ed := startPlugin(t, testTable())
	ed.send([]any{0, 1, "t.struct", []any{}})
	req := ed.recv()
	want := []any{"goda#_ncall", []any{"f", []any{map[string]any{"n": int64(5), "word": "w"}}}}
	if !reflect.DeepEqual(req[3], want) {
		t.Fatalf("params = %v, want %v", req[3], want)
	}
	ed.send([]any{1, req[1], nil, int64(1)})
	response(t, ed.recv(), 1)
}

func TestEvalAndCmd(t *testing.T) {
	ed := startPlugin(t, testTable())

	ed.send([]any{0, 1, "t.eval", []any{"1+2"}})
	req := ed.recv()
	if req[2] != "nvim_call_function" || !reflect.DeepEqual(req[3], []any{"goda#_neval", []any{"1+2"}}) {
		t.Fatalf("got %v", req)
	}
	ed.send([]any{1, req[1], nil, int64(3)})
	if _, res := response(t, ed.recv(), 1); res != int64(3) {
		t.Fatalf("eval = %v", res)
	}

	ed.send([]any{0, 2, "t.cmd", []any{"let g:x = 1"}})
	req = ed.recv()
	if req[2] != "nvim_call_function" || !reflect.DeepEqual(req[3], []any{"goda#_ncmd", []any{"let g:x = 1"}}) {
		t.Fatalf("got %v", req)
	}
	ed.send([]any{1, req[1], nil, nil})
	if e, _ := response(t, ed.recv(), 2); e != nil {
		t.Fatalf("cmd failed: %v", e)
	}
}

func TestEditorErrorReachesTheHandler(t *testing.T) {
	ed := startPlugin(t, testTable())
	ed.send([]any{0, 2, "t.call", []any{"nope"}})
	req := ed.recv()
	ed.send([]any{1, req[1], []any{0, "E117: Unknown function: nope"}, nil})
	e, _ := response(t, ed.recv(), 2)
	if e == nil {
		t.Fatal("the handler's failure must reach the editor as an error response")
	}
}

func TestHandlerFailures(t *testing.T) {
	ed := startPlugin(t, testTable())
	for id, method := range map[int64]string{3: "t.fail", 4: "t.boom", 5: "nope"} {
		ed.send([]any{0, id, method, []any{}})
		if e, _ := response(t, ed.recv(), id); e == nil {
			t.Errorf("%s must produce an error response", method)
		}
	}
	// The plugin is still alive afterwards.
	ed.send([]any{0, 6, "t.meta", []any{}})
	if _, res := response(t, ed.recv(), 6); res != "nvim" {
		t.Fatalf("plugin died after a failing handler: %v", res)
	}
}

// Regression: a request followed immediately by EOF (`printf ... | plugin`)
// must still be answered before the plugin exits.
func TestResponseSurvivesEOF(t *testing.T) {
	ed := startPlugin(t, testTable())
	ed.send([]any{0, 9, "t.meta", []any{}})
	ed.to.Close() // the editor goes away right after asking
	if e, res := response(t, ed.recv(), 9); e != nil || res != "nvim" {
		t.Fatalf("got %v, %v", e, res)
	}
}

func TestNotify(t *testing.T) {
	ed := startPlugin(t, testTable())
	ed.send([]any{0, 1, "t.notify", []any{}})
	n := ed.recv()
	if !reflect.DeepEqual(n, []any{int64(2), "nvim_call_function", []any{"goda#_notify", []any{"setline", []any{int64(1), "x"}}}}) {
		t.Fatalf("notify sent %v", n)
	}
	req := ed.recv()
	if req[0] != int64(0) || req[2] != "nvim_call_function" {
		t.Fatalf("then got %v", req)
	}
	ed.send([]any{1, req[1], nil, int64(1)})
	if e, res := response(t, ed.recv(), 1); e != nil || res != int64(1) {
		t.Fatalf("result %v, error %v", res, e)
	}
	// Neovim's report of a failed notification is logged, not dispatched.
	ed.send([]any{2, "nvim_error_event", []any{int64(0), "E117: Unknown function: nope"}})
	ed.send([]any{0, 2, "t.echo", []any{"still here"}})
	if _, res := response(t, ed.recv(), 2); !reflect.DeepEqual(res, []any{"still here"}) {
		t.Fatalf("echo after an error event = %v", res)
	}
}

// A result made of typed values (structs, typed slices and maps) reaches
// Neovim in its JSON shape, as it does on Vim.
func TestTypedResult(t *testing.T) {
	ed := startPlugin(t, testTable())
	ed.send([]any{0, 1, "t.typed", []any{}})
	e, res := response(t, ed.recv(), 1)
	want := []any{map[string]any{"p": map[string]any{"event": "BufEnter", "filetypes": []any{"go"}}}}
	if e != nil || !reflect.DeepEqual(res, want) {
		t.Fatalf("result %#v, error %v", res, e)
	}
}

// A response to a request the plugin gave up (its context was done) is
// dropped without a word: Neovim answers it all the same, later. One to a
// request never made is still logged.
func TestResponseOfCanceledRequest(t *testing.T) {
	cancels := make(chan context.CancelFunc, 1)
	table := testTable()
	table["t.cancel"] = func(ctx context.Context, h sdk.Host, _ []any) (any, error) {
		ctx, cancel := context.WithCancel(ctx)
		cancels <- cancel
		return h.Call(ctx, "f")
	}
	var mu sync.Mutex
	var logs []string
	toPluginR, toPluginW := io.Pipe()
	fromPluginR, fromPluginW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := ServeIO(context.Background(), toPluginR, fromPluginW, table, func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		})
		fromPluginW.Close()
		done <- err
	}()
	t.Cleanup(func() {
		toPluginW.Close()
		<-done
	})
	ed := &fakeEditor{t: t, to: toPluginW, dec: msgpack.NewDecoder(fromPluginR)}

	ed.send([]any{int64(0), int64(1), "t.cancel", []any{}})
	call := ed.recv()
	id := call[1].(int64)
	(<-cancels)()
	if errVal, _ := response(t, ed.recv(), 1); errVal == nil {
		t.Fatal("the canceled call did not fail")
	}
	// Neovim answers it later, and a request never made is answered too.
	ed.send([]any{int64(1), id, nil, "late"})
	ed.send([]any{int64(1), int64(9999), nil, "unknown"})
	// (A request after them: they are read before its response.)
	ed.send([]any{int64(0), int64(2), "t.echo", []any{"x"}})
	response(t, ed.recv(), 2)

	mu.Lock()
	defer mu.Unlock()
	want := []string{"response for unknown request 9999"}
	if !reflect.DeepEqual(logs, want) {
		t.Fatalf("logs = %q, want %q", logs, want)
	}
}

// goda.raw: the request in msgpack bytes, sent as a str (what Lua sends) or
// a bin, and the result in msgpack bytes, so that a whole float stays a
// float.
func TestRaw(t *testing.T) {
	ed := startPlugin(t, testTable())
	raw := func(method string, params []any) string {
		b, err := msgpack.Encode([]any{method, params})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	// (The decoder gives a bin as a string.)
	decode := func(res any) any {
		s, ok := res.(string)
		if !ok {
			t.Fatalf("result %#v is not bytes", res)
		}
		v, err := msgpack.NewDecoder(strings.NewReader(s)).Decode()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}

	params := []any{1.0, []any{-3.0}, map[string]any{}, []any{}}
	ed.send([]any{0, 1, "goda.raw", []any{raw("t.echo", params)}})
	if e, res := response(t, ed.recv(), 1); e != nil || !reflect.DeepEqual(decode(res), params) {
		t.Fatalf("str: result %#v, error %v", res, e)
	}
	ed.send([]any{0, 2, "goda.raw", []any{[]byte(raw("t.echo", params))}})
	if e, res := response(t, ed.recv(), 2); e != nil || !reflect.DeepEqual(decode(res), params) {
		t.Fatalf("bin: result %#v, error %v", res, e)
	}

	// A typed result goes through its JSON shape.
	ed.send([]any{0, 3, "goda.raw", []any{raw("t.typed", []any{})}})
	want := []any{map[string]any{"p": map[string]any{"event": "BufEnter", "filetypes": []any{"go"}}}}
	if e, res := response(t, ed.recv(), 3); e != nil || !reflect.DeepEqual(decode(res), want) {
		t.Fatalf("typed: result %#v, error %v", res, e)
	}

	// Errors are errors of the response, as without goda.raw.
	for id, p := range map[int64][]any{
		4: {raw("t.fail", []any{})},
		5: {raw("nope", []any{})},
		6: {"not msgpack \xc1"},
		7: {raw("t.echo", nil)[:3]},
		8: {},
	} {
		ed.send([]any{0, id, "goda.raw", p})
		if e, _ := response(t, ed.recv(), id); e == nil {
			t.Errorf("request %d (%q) must produce an error response", id, p)
		}
	}
}

// The handshake tells goda.vim that the binary serves goda.raw.
func TestHelloRaw(t *testing.T) {
	table := testTable()
	table["goda.hello"] = func(context.Context, sdk.Host, []any) (any, error) {
		return map[string]any{"protocol": int64(1)}, nil
	}
	ed := startPlugin(t, table)
	ed.send([]any{0, 1, "goda.hello", []any{}})
	e, res := response(t, ed.recv(), 1)
	if want := map[string]any{"protocol": int64(1), "raw": true}; e != nil || !reflect.DeepEqual(res, want) {
		t.Fatalf("hello = %#v, error %v", res, e)
	}
}
