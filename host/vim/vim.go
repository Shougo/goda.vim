// Package vim is the Vim transport: Vim's JSON channel over stdio. Vim starts
// the plugin binary with job_start(..., {'mode': 'json'}) and talks to it with
// ch_evalexpr(); the plugin calls back with the channel "call" command.
//
// Wire format, one JSON array per line. This was checked against a real Vim
// (see host/e2e/e2e_test.go), not just the documentation:
//
//	Vim -> plugin   [N, [method, params...]]     N > 0: a request, answer it
//	                                             N = 0: a notification, no answer
//	plugin -> Vim   [N, {"result": v}]           answer to request N
//	                [N, {"error": "message"}]
//	plugin -> Vim   ["call", fn, [args], -K]     ask Vim to call a function;
//	Vim -> plugin   [-K, value]                  Vim answers with the same id
//	plugin -> Vim   ["call", fn, [args]]         the same without an answer
//	                                             (Host.Notify)
//
// The plugin numbers its own calls -1, -2, ... so they can never collide with
// the positive ids Vim uses for its requests. Vim keeps executing "call"
// commands while it is blocked in ch_evalexpr(), which is what makes an
// extension calling back into the editor mid-request work.
//
// Vim reports a failed call (unknown function, bad arguments) as the plain
// string "ERROR", indistinguishable from a function that returns "ERROR".
// So host calls go through helpers in autoload/goda.vim (goda#_call,
// goda#_eval, goda#_cmd) that catch errors and answer with [0, result] or
// [1, message]. goda#_notify, for Notify, keeps the error for goda#log().
//
// The method table (plugin.method -> handler) is built by package host.
package vim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"sync"

	"github.com/Shougo/goda.vim/internal/jsonval"
	"github.com/Shougo/goda.vim/internal/order"
	"github.com/Shougo/goda.vim/sdk"
)

var errClosed = errors.New("vim: channel closed")

// Host implements sdk.Host on top of Vim's channel commands.
type Host struct{ c *conn }

func (h *Host) Meta() sdk.Meta { return sdk.Meta{Host: sdk.HostVim} }

func (h *Host) Call(ctx context.Context, fn string, args ...any) (any, error) {
	if args == nil {
		args = []any{}
	}
	return h.c.helper(ctx, "goda#_call", fn, args)
}

// Notify sends a "call" command without a number, which Vim answers with
// nothing. It goes through goda#_notify, which keeps an error for goda#log().
func (h *Host) Notify(_ context.Context, fn string, args ...any) error {
	if args == nil {
		args = []any{}
	}
	return h.c.notify("goda#_notify", []any{fn, args})
}

func (h *Host) Eval(ctx context.Context, expr string) (any, error) {
	return h.c.helper(ctx, "goda#_eval", expr)
}

func (h *Host) Cmd(ctx context.Context, cmd string) error {
	_, err := h.c.helper(ctx, "goda#_cmd", cmd)
	return err
}

// Serve runs the plugin over stdin/stdout until Vim closes the channel.
// stdout carries the protocol, so the process-wide os.Stdout is redirected to
// stderr: a stray fmt.Println in an extension cannot corrupt the stream.
func Serve(table map[string]sdk.Handler) error {
	in, out := os.Stdin, os.Stdout
	os.Stdout = os.Stderr
	logger := log.New(os.Stderr, "goda: ", log.LstdFlags)
	return ServeIO(context.Background(), in, out, table, logger.Printf)
}

// ServeIO is Serve over arbitrary streams (used by tests).
func ServeIO(ctx context.Context, r io.Reader, w io.Writer, table map[string]sdk.Handler, logf func(string, ...any)) error {
	c := newConn(r, w, logf)
	c.host = &Host{c: c}
	c.handlers = table
	return c.serve(ctx)
}

type reply struct {
	value any
	err   error
}

// conn is one JSON channel. Requests from Vim run in their own goroutines, so
// a handler may call back into Vim while Vim waits for that very handler.
// Notifications are handled one after the other, in the order Vim sent them,
// and a request once those before it are (internal/order).
type conn struct {
	seq *order.Sequencer

	dec      *json.Decoder
	w        io.Writer
	logf     func(format string, args ...any)
	host     sdk.Host
	handlers map[string]sdk.Handler

	wmu      sync.Mutex     // serialises writes
	inflight sync.WaitGroup // handlers still running; serve waits for them

	mu      sync.Mutex // guards the fields below
	last    int64      // last id handed out; ids count down from -1
	pending map[int64]chan reply
	// The calls given up (their context was done): Vim answers them all
	// the same, later, and the answers are dropped without a word.
	canceled map[int64]struct{}
	closed   bool
	done     chan struct{}
}

func newConn(r io.Reader, w io.Writer, logf func(string, ...any)) *conn {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &conn{
		dec:      json.NewDecoder(r),
		w:        w,
		logf:     logf,
		handlers: map[string]sdk.Handler{},
		pending:  map[int64]chan reply{},
		canceled: map[int64]struct{}{},
		done:     make(chan struct{}),
		seq:      order.New(),
	}
}

// serve reads messages until Vim closes the stream. Requests that were already
// received are still answered before it returns.
func (c *conn) serve(ctx context.Context) error {
	defer func() {
		c.shutdown()
		c.inflight.Wait()
	}()
	for {
		var msg []json.RawMessage
		if err := c.dec.Decode(&msg); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err // malformed JSON: the stream cannot be resynchronised
		}
		if len(msg) != 2 {
			c.logf("ignoring malformed message with %d elements", len(msg))
			continue
		}
		var id int64
		if err := json.Unmarshal(msg[0], &id); err != nil {
			c.logf("ignoring message with non-numeric id %s", msg[0])
			continue
		}
		if id < 0 {
			c.deliver(id, msg[1])
			continue
		}
		serve := func() { c.serveRequest(ctx, id, msg[1]) }
		if id == 0 {
			c.inflight.Go(c.seq.Notification(ctx, serve))
		} else {
			c.inflight.Go(c.seq.Request(ctx, serve))
		}
	}
}

func (c *conn) serveRequest(ctx context.Context, id int64, raw json.RawMessage) {
	method, res, err := c.run(ctx, raw)
	if id == 0 { // notification: nobody is waiting for an answer
		if err != nil {
			// (As host/nvim says it.)
			c.logf("notification %s: %v", method, err)
		}
		return
	}
	env := map[string]any{"result": res}
	if err != nil {
		env = map[string]any{"error": err.Error()}
	}
	if serr := c.send([]any{id, env}); serr != nil {
		// Most likely the result could not be encoded; tell Vim instead of
		// leaving it waiting. If the pipe itself is broken this fails too.
		if serr2 := c.send([]any{id, map[string]any{"error": serr.Error()}}); serr2 != nil {
			c.logf("request %d: cannot answer: %v", id, serr2)
		}
	}
}

// run runs the request raw: its method ("" when it has none) and the result.
func (c *conn) run(ctx context.Context, raw json.RawMessage) (method string, res any, err error) {
	payload, derr := jsonval.Decode(raw)
	arr, ok := payload.([]any)
	if derr != nil || !ok || len(arr) == 0 {
		return "", nil, errors.New("malformed request: want [method, params...]")
	}
	method, ok = arr[0].(string)
	if !ok {
		return "", nil, errors.New("malformed request: method must be a string")
	}
	fn, ok := c.handlers[method]
	if !ok {
		return method, nil, fmt.Errorf("unknown method %q", method)
	}
	defer func() {
		if p := recover(); p != nil {
			res, err = nil, fmt.Errorf("panic in %s: %v", method, p)
		}
	}()
	res, err = fn(ctx, c.host, arr[1:])
	return method, res, err
}

func (c *conn) send(v any) error {
	b, err := json.Marshal(floats(v))
	if err != nil {
		return err
	}
	b = append(b, '\n')
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err = c.w.Write(b)
	return err
}

// helper calls one of the goda#_* functions and unpacks its
// [0, result] / [1, message] answer.
func (c *conn) helper(ctx context.Context, fn string, args ...any) (any, error) {
	v, err := c.call(ctx, fn, args)
	if err != nil {
		return nil, err
	}
	arr, ok := v.([]any)
	if !ok || len(arr) != 2 {
		// Typically the string "ERROR": Vim could not even call the helper.
		return nil, fmt.Errorf("vim: %s failed: %v (is goda.vim on 'runtimepath'?)", fn, v)
	}
	if status, _ := arr[0].(int64); status != 0 {
		return nil, fmt.Errorf("vim: %v", arr[1])
	}
	return arr[1], nil
}

// notify sends a "call" command that Vim does not answer.
func (c *conn) notify(fn string, args []any) error {
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return errClosed
	}
	return c.send([]any{"call", fn, args})
}

// call sends a "call" command and waits for Vim's answer.
func (c *conn) call(ctx context.Context, fn string, args []any) (any, error) {
	ch := make(chan reply, 1)

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errClosed
	}
	c.last--
	id := c.last
	c.pending[id] = ch
	c.mu.Unlock()

	if err := c.send([]any{"call", fn, args, id}); err != nil {
		c.drop(id)
		return nil, err
	}
	select {
	case r := <-ch:
		return r.value, r.err
	case <-ctx.Done():
		c.cancel(id)
		return nil, ctx.Err()
	case <-c.done:
		return nil, errClosed
	}
}

func (c *conn) deliver(id int64, raw json.RawMessage) {
	c.mu.Lock()
	ch, ok := c.pending[id]
	delete(c.pending, id)
	_, canceled := c.canceled[id]
	delete(c.canceled, id)
	c.mu.Unlock()
	if !ok {
		if !canceled {
			c.logf("answer for unknown call %d", id)
		}
		return
	}
	v, err := jsonval.Decode(raw)
	ch <- reply{value: v, err: err}
}

func (c *conn) drop(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// cancel gives up the call id: its answer, when it comes, is dropped.
func (c *conn) cancel(id int64) {
	c.mu.Lock()
	if _, ok := c.pending[id]; ok {
		delete(c.pending, id)
		c.canceled[id] = struct{}{}
	}
	c.mu.Unlock()
}

func (c *conn) shutdown() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	close(c.done)
	for id, ch := range c.pending {
		ch <- reply{err: errClosed}
		delete(c.pending, id)
	}
}
