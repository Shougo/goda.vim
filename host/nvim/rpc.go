package nvim

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/Shougo/goda.vim/sdk"
	"io"
	"sync"

	"github.com/Shougo/goda.vim/internal/msgpack"
	"github.com/Shougo/goda.vim/internal/order"
)

// msgpack-rpc message kinds.
const (
	kindRequest      = 0 // [0, msgid, method, params]
	kindResponse     = 1 // [1, msgid, error, result]
	kindNotification = 2 // [2, method, params]
)

var errClosed = errors.New("nvim: connection closed")

type handlerFunc func(ctx context.Context, params []any) (any, error)

type reply struct {
	result any
	err    error
}

// rpc is a symmetric msgpack-rpc endpoint. Incoming requests run in their own
// goroutines, so a handler may call back into the editor (rpc.call) while the
// editor is blocked in rpcrequest() waiting for that very handler. That nested
// pattern is how extensions use sdk.Host. Notifications are handled one after
// the other, in the order they came, and a request once those before it are
// (internal/order).
type rpc struct {
	seq *order.Sequencer

	dec  *msgpack.Decoder
	w    io.Writer
	logf func(format string, args ...any)

	wmu sync.Mutex // serialises writes

	inflight sync.WaitGroup // handlers still running; serve waits for them

	mu      sync.Mutex // guards the fields below
	nextID  int64
	pending map[int64]chan reply
	// The requests given up (their context was done): Neovim answers them
	// all the same, later, and the answers are dropped without a word.
	canceled map[int64]struct{}
	handlers map[string]handlerFunc
	closed   bool
	done     chan struct{}
}

func newRPC(r io.Reader, w io.Writer, logf func(string, ...any)) *rpc {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &rpc{
		dec:      msgpack.NewDecoder(r),
		w:        w,
		logf:     logf,
		pending:  map[int64]chan reply{},
		canceled: map[int64]struct{}{},
		handlers: map[string]handlerFunc{},
		seq:      order.New(),
		done:     make(chan struct{}),
	}
}

// handle registers a method. Call it before serve.
func (c *rpc) handle(method string, fn handlerFunc) { c.handlers[method] = fn }

func (c *rpc) send(msg []any) error {
	b, err := msgpack.Encode(msg)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err = c.w.Write(b)
	return err
}

// serve reads messages until the peer closes the stream. Requests that were
// already received are still answered before it returns: shutdown only fails
// calls waiting on the (now gone) editor, then in-flight handlers finish.
func (c *rpc) serve(ctx context.Context) error {
	defer func() {
		c.shutdown()
		c.inflight.Wait()
	}()
	for {
		v, err := c.dec.Decode()
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		msg, ok := v.([]any)
		if !ok || len(msg) < 3 {
			c.logf("ignoring malformed message: %v", v)
			continue
		}
		kind, _ := msg[0].(int64)
		switch kind {
		case kindRequest:
			if len(msg) != 4 {
				c.logf("ignoring malformed request: %v", v)
				continue
			}
			id, _ := msg[1].(int64)
			method, _ := msg[2].(string)
			params, _ := msg[3].([]any)
			c.inflight.Go(c.seq.Request(ctx, func() {
				c.serveRequest(ctx, id, method, params)
			}))
		case kindResponse:
			if len(msg) != 4 {
				c.logf("ignoring malformed response: %v", v)
				continue
			}
			id, _ := msg[1].(int64)
			c.mu.Lock()
			ch, ok := c.pending[id]
			delete(c.pending, id)
			_, canceled := c.canceled[id]
			delete(c.canceled, id)
			c.mu.Unlock()
			if !ok {
				if !canceled {
					c.logf("response for unknown request %d", id)
				}
				continue
			}
			if msg[2] != nil {
				ch <- reply{err: remoteError(msg[2])}
			} else {
				ch <- reply{result: msg[3]}
			}
		case kindNotification:
			method, _ := msg[1].(string)
			params, _ := msg[2].([]any)
			if method == "nvim_error_event" {
				// Neovim's report of a failed notification of ours.
				c.logf("editor error: %v", params)
				continue
			}
			c.inflight.Go(c.seq.Notification(ctx, func() {
				if _, err := c.dispatch(ctx, method, params); err != nil {
					c.logf("notification %s: %v", method, err)
				}
			}))
		default:
			c.logf("ignoring message of unknown kind %d", kind)
		}
	}
}

// rawMethod is a request of the Vim script side in msgpack bytes, and its
// answer too: params [msgpackdump([[method, params]], 'B')], result the
// msgpack of the result. vim.rpcrequest() of Neovim 0.13, the one that can
// time out, passes values through Lua, where a whole float (1.0) becomes an
// integer; bytes pass as they are, and msgpackparse() gives back the values
// of msgpack (autoload/goda.vim). The handshake says that the binary serves
// it ("raw": true).
const rawMethod = "goda.raw"

func (c *rpc) serveRequest(ctx context.Context, id int64, method string, params []any) {
	var res any
	var err error
	if method == rawMethod {
		res, err = c.dispatchRaw(ctx, params)
	} else {
		res, err = c.dispatch(ctx, method, params)
	}
	if err == nil {
		err = c.send([]any{int64(kindResponse), id, nil, res})
		if err == nil {
			return
		}
		// msgpack knows only the generic kinds; a struct or a typed slice
		// goes through its JSON shape, as it does on Vim.
		if g, gerr := sdk.Generic(res); gerr == nil {
			if err = c.send([]any{int64(kindResponse), id, nil, g}); err == nil {
				return
			}
		}
		// The result could not be encoded; tell the editor instead of hanging it.
	}
	// Error objects are [type, message]; type 0 is Neovim's "Exception".
	if serr := c.send([]any{int64(kindResponse), id, []any{int64(0), err.Error()}, nil}); serr != nil {
		c.logf("request %d (%s): cannot send error response: %v", id, method, serr)
	}
}

func (c *rpc) dispatch(ctx context.Context, method string, params []any) (res any, err error) {
	fn, ok := c.handlers[method]
	if !ok {
		return nil, fmt.Errorf("unknown method %q", method)
	}
	defer func() {
		if p := recover(); p != nil {
			res, err = nil, fmt.Errorf("panic in %s: %v", method, p)
		}
	}()
	return fn(ctx, params)
}

// dispatchRaw serves a rawMethod request: the result is its msgpack.
func (c *rpc) dispatchRaw(ctx context.Context, params []any) (any, error) {
	var b []byte
	if len(params) == 1 {
		switch p := params[0].(type) {
		case string:
			b = []byte(p)
		case []byte:
			b = p
		}
	}
	v, err := msgpack.NewDecoder(bytes.NewReader(b)).Decode()
	req, _ := v.([]any)
	if err != nil || len(req) != 2 {
		return nil, fmt.Errorf("%s: the params are not the msgpack of [method, params]", rawMethod)
	}
	method, ok := req[0].(string)
	args, ok2 := req[1].([]any)
	if !ok || !ok2 {
		return nil, fmt.Errorf("%s: the params are not the msgpack of [method, params]", rawMethod)
	}
	res, err := c.dispatch(ctx, method, args)
	if err != nil {
		return nil, err
	}
	enc, err := msgpack.Encode(res)
	if err != nil {
		// A struct or a typed slice goes through its JSON shape, as in
		// serveRequest.
		g, gerr := sdk.Generic(res)
		if gerr != nil {
			return nil, err
		}
		if enc, err = msgpack.Encode(g); err != nil {
			return nil, err
		}
	}
	return enc, nil
}

// notify sends a notification to the editor; nothing comes back.
func (c *rpc) notify(method string, params ...any) error {
	if params == nil {
		params = []any{}
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return errClosed
	}
	return c.send([]any{int64(kindNotification), method, params})
}

// call sends a request to the editor and waits for the response.
func (c *rpc) call(ctx context.Context, method string, params ...any) (any, error) {
	if params == nil {
		params = []any{}
	}
	ch := make(chan reply, 1)

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errClosed
	}
	c.nextID++
	id := c.nextID
	c.pending[id] = ch
	c.mu.Unlock()

	if err := c.send([]any{int64(kindRequest), id, method, params}); err != nil {
		c.drop(id)
		return nil, err
	}
	select {
	case r := <-ch:
		return r.result, r.err
	case <-ctx.Done():
		c.cancel(id)
		return nil, ctx.Err()
	case <-c.done:
		return nil, errClosed
	}
}

func (c *rpc) drop(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// cancel gives up the request id: its response, when it comes, is dropped.
func (c *rpc) cancel(id int64) {
	c.mu.Lock()
	if _, ok := c.pending[id]; ok {
		delete(c.pending, id)
		c.canceled[id] = struct{}{}
	}
	c.mu.Unlock()
}

func (c *rpc) shutdown() {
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

func remoteError(v any) error {
	if arr, ok := v.([]any); ok && len(arr) == 2 {
		return fmt.Errorf("nvim: %v", arr[1])
	}
	return fmt.Errorf("nvim: %v", v)
}
