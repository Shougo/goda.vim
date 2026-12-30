// Command plugin is the plugin binary used by host/e2e/e2e_test.go: one plugin
// ("test") whose methods probe the transport and the host API from inside a
// real Vim.
package main

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Shougo/goda.vim/host"
	"github.com/Shougo/goda.vim/sdk"
	"github.com/Shougo/goda.vim/sdk/vimscript"
)

//go:embed script.vim
var scriptSrc []byte

// script: its functions are called from the binary, nothing in 'runtimepath'.
var script = vimscript.New("autoload/godatest/script.vim", scriptSrc)

// typed is the result of the method "typed".
type typed struct {
	Name string `json:"name"`
	N    int    `json:"n"`
}

type testPlugin struct{}

// received are the numbers of "record", in the order handled.
var (
	recordMu sync.Mutex
	received []int64
)

func (testPlugin) Name() string { return "test" }

// ScriptVersion: the Vim script of "test" is of version 3 (sdk.ScriptVersioner).
func (testPlugin) ScriptVersion() int { return 3 }

// Close records that the host told the plugin to stop (sdk.Closer).
func (testPlugin) Close(context.Context) error {
	if path := os.Getenv("GODA_CLOSE_FILE"); path != "" {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		fmt.Fprintln(f, "closed")
	}
	return nil
}

func (testPlugin) Handlers() map[string]sdk.Handler {
	return map[string]sdk.Handler{
		"echo": func(_ context.Context, _ sdk.Host, p []any) (any, error) { return p, nil },
		"dict": func(_ context.Context, _ sdk.Host, _ []any) (any, error) {
			return map[string]any{"a": 1, "b": 2, "c": 3, "d": 4, "lines": []any{}}, nil
		},
		// status, as that of the plugins of goda#configured#new(): what is
		// wrong with the configuration ($GODA_TEST_STATUS).
		"status": func(context.Context, sdk.Host, []any) (any, error) {
			return os.Getenv("GODA_TEST_STATUS"), nil
		},

		// record(n), as notifications: the first ones take longer, and
		// they must still be handled in order.
		"record": func(_ context.Context, _ sdk.Host, p []any) (any, error) {
			n, _ := p[0].(int64)
			time.Sleep(time.Duration(max(0, 10-n)) * time.Millisecond)
			recordMu.Lock()
			received = append(received, n)
			recordMu.Unlock()
			return nil, nil
		},
		// notifyRequest notifies a function that makes a request of its own,
		// and answers after that request started (were the notification
		// run while the editor waits for this answer): Neovim wants the
		// answer of the inner request first.
		"notifyRequest": func(ctx context.Context, h sdk.Host, _ []any) (any, error) {
			if err := h.Notify(ctx, "GodaTestInner"); err != nil {
				return nil, err
			}
			time.Sleep(100 * time.Millisecond)
			return "outer", nil
		},
		"slowEcho": func(_ context.Context, _ sdk.Host, p []any) (any, error) {
			time.Sleep(300 * time.Millisecond)
			return p, nil
		},
		// recorded: what record got, once the notifications before this
		// request are handled.
		"recorded": func(context.Context, sdk.Host, []any) (any, error) {
			recordMu.Lock()
			defer recordMu.Unlock()
			return append([]int64{}, received...), nil
		},

		"meta": func(_ context.Context, h sdk.Host, _ []any) (any, error) { return h.Meta().Host, nil },

		// The plugin calls back into this Vim while Vim waits for the answer.
		"callback": func(ctx context.Context, h sdk.Host, _ []any) (any, error) {
			return h.Call(ctx, "getcompletion", "strl", "function")
		},

		// Exercises Eval, Cmd and Call, including their error paths, and
		// reports what it saw.
		"probe": probe,

		// Notify: run without an answer, in order with the calls that
		// follow; an error is kept for goda#log().
		"notify": func(ctx context.Context, h sdk.Host, _ []any) (any, error) {
			if err := h.Notify(ctx, "execute", "let g:goda_notified = 'yes'"); err != nil {
				return nil, err
			}
			if err := h.Notify(ctx, "goda_no_such_function"); err != nil {
				return nil, err
			}
			return h.Eval(ctx, "get(g:, 'goda_notified', 'not yet')")
		},

		// later answers at once, and notifies from two goroutines after
		// that: the Host may be kept and used after the handler returns,
		// from any goroutine.
		"later": func(_ context.Context, h sdk.Host, _ []any) (any, error) {
			for i := 1; i <= 2; i++ {
				go func() {
					time.Sleep(200 * time.Millisecond)
					h.Notify(context.Background(), "execute", fmt.Sprintf("let g:goda_later = add(get(g:, 'goda_later', []), %d)", i))
				}()
			}
			return "now", nil
		},

		// redraw redraws Vim, by Call or by Notify (p[0]), while Vim shows
		// the command line (testdata/cursor.vim), then writes
		// $GODA_CURSOR_DONE.
		"redraw": func(ctx context.Context, h sdk.Host, p []any) (any, error) {
			// Once Vim waits for a key: what a channel runs before that
			// is followed by the wait, which shows the cursor.
			time.Sleep(100 * time.Millisecond)
			var err error
			if p[0] == "notify" {
				err = h.Notify(ctx, "GodaTestRedraw")
			} else {
				_, err = h.Call(ctx, "GodaTestRedraw")
			}
			if err != nil {
				return nil, err
			}
			return h.Call(ctx, "writefile", []string{"done"}, os.Getenv("GODA_CURSOR_DONE"))
		},

		// stdout carries the protocol and must stay clean.
		"shout": func(context.Context, sdk.Host, []any) (any, error) {
			fmt.Println("this goes to stdout")
			return "shout", nil
		},

		// Typed arguments and result (sdk.Pure2).
		"typed": sdk.Pure2(func(name string, n sdk.Opt[int]) (typed, error) {
			return typed{Name: name, N: n.Or(7)}, nil
		}),

		// Fails as a handler does with arguments of another type.
		"fail": func(_ context.Context, _ sdk.Host, p []any) (any, error) {
			var n int
			return nil, sdk.DecodeArgs(p, &n)
		},

		// Answers after Vim's request timeout.
		"slow": func(context.Context, sdk.Host, []any) (any, error) {
			time.Sleep(2 * time.Second)
			return "late", nil
		},

		// The embedded Vim script: sourced, then called (twice).
		"script": func(ctx context.Context, h sdk.Host, _ []any) (any, error) {
			if _, err := script.Call(ctx, h, "godatest#script#hello", "a"); err != nil {
				return nil, err
			}
			return script.Call(ctx, h, "godatest#script#hello", "goda")
		},
		// A struct argument: its json tags are what Vim sees.
		"struct": func(ctx context.Context, h sdk.Host, _ []any) (any, error) {
			type item struct {
				Word string `json:"word"`
				Kind string `json:"kind"`
			}
			return h.Call(ctx, "get", map[string]any{"x": []item{{"w", "k"}}}, "x")
		},
	}
}

func probe(ctx context.Context, h sdk.Host, _ []any) (any, error) {
	var out []any
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	mentions := func(err error, s string) bool { return err != nil && strings.Contains(err.Error(), s) }

	v, err := h.Eval(ctx, "1 + 2")
	add("eval=%v:%T:%v", v, v, err)

	err = h.Cmd(ctx, "let g:goda_probe = 42")
	v, err2 := h.Eval(ctx, "g:goda_probe")
	add("cmd=%v:%v:%v", err, v, err2)

	add("cmd-error=%v", mentions(h.Cmd(ctx, "throw 'boom'"), "boom"))

	_, err = h.Call(ctx, "no_such_function_xyz")
	add("call-error=%v", mentions(err, "E117"))

	v, err = h.Eval(ctx, "[1, 2.5, 'x', v:true, v:null]")
	if arr, ok := v.([]any); ok && err == nil && len(arr) == 5 {
		add("types=%T,%T,%T,%T,%T", arr[0], arr[1], arr[2], arr[3], arr[4])
	} else {
		add("types=unexpected %v %v", v, err)
	}

	// "ERROR" is what Vim answers for a failed call; a function that really
	// returns that string must not be mistaken for a failure.
	v, err = h.Call(ctx, "toupper", "error")
	add("error-string=%v:%v", v, err)
	return out, nil
}

func main() { host.Main(testPlugin{}) }
