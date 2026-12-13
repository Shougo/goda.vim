package sdk

import (
	"context"
	"fmt"
)

// Opt is an argument of Func and Pure that may be missing: Set says whether
// it was given (v:null too), Value is then the value given.
type Opt[T any] struct {
	Value T
	Set   bool
}

// Or is the value given, or def when it was not.
func (o Opt[T]) Or(def T) T {
	if o.Set {
		return o.Value
	}
	return def
}

func (o *Opt[T]) optDst() any { return &o.Value }
func (o *Opt[T]) optSet()     { o.Set = true }

// optArg is an *Opt.
type optArg interface {
	optDst() any
	optSet()
}

// checkArgs panics when a required argument comes after an Opt: the
// arguments of name are dsts.
func checkArgs(name string, dsts ...any) {
	opt := false
	for i, d := range dsts {
		_, ok := d.(optArg)
		if !ok && opt {
			panic(fmt.Sprintf("sdk.%s: argument %d is required after an optional one", name, i+1))
		}
		opt = opt || ok
	}
}

// decodeArgs is DecodeArgs, the Opt of dsts as Optional.
func decodeArgs(params []any, dsts ...any) error {
	args := make([]any, len(dsts))
	for i, d := range dsts {
		if o, ok := d.(optArg); ok {
			args[i] = Optional(o.optDst())
		} else {
			args[i] = d
		}
	}
	if err := DecodeArgs(params, args...); err != nil {
		return err
	}
	for i := range params {
		if o, ok := dsts[i].(optArg); ok {
			o.optSet()
		}
	}
	return nil
}

// result is the result of a Handler: nil, not a typed zero, for an error.
func result[R any](r R, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	return r, nil
}

// Func0 to Func5 and Pure0 to Pure5 make a Handler of a function of typed
// arguments: the params are decoded into them as DecodeArgs does (an error
// says which argument is wrong), and the result is returned as it is (a
// struct goes through its JSON shape, see Generic). Func is given the
// context and the Host, Pure only the arguments:
//
//	"greet": sdk.Pure2(func(name string, times sdk.Opt[int]) (string, error) {
//		return strings.Repeat("hello, "+name+"\n", times.Or(1)), nil
//	}),
//	"cwd": sdk.Func0(func(ctx context.Context, h sdk.Host) (any, error) {
//		return h.Call(ctx, "getcwd")
//	}),
//
// An argument of type Opt may be missing. Only the last ones may be Opt:
// a required argument after one panics, as the Handler is made.
//
// Func0 is a Handler of f, with no argument.
func Func0[R any](f func(context.Context, Host) (R, error)) Handler {
	return func(ctx context.Context, h Host, params []any) (any, error) {
		if err := decodeArgs(params); err != nil {
			return nil, err
		}
		return result(f(ctx, h))
	}
}

// Func1 is a Handler of f, with one argument.
func Func1[A, R any](f func(context.Context, Host, A) (R, error)) Handler {
	checkArgs("Func1", new(A))
	return func(ctx context.Context, h Host, params []any) (any, error) {
		var a A
		if err := decodeArgs(params, &a); err != nil {
			return nil, err
		}
		return result(f(ctx, h, a))
	}
}

// Func2 is a Handler of f, with 2 arguments.
func Func2[A, B, R any](f func(context.Context, Host, A, B) (R, error)) Handler {
	checkArgs("Func2", new(A), new(B))
	return func(ctx context.Context, h Host, params []any) (any, error) {
		var a A
		var b B
		if err := decodeArgs(params, &a, &b); err != nil {
			return nil, err
		}
		return result(f(ctx, h, a, b))
	}
}

// Func3 is a Handler of f, with 3 arguments.
func Func3[A, B, C, R any](f func(context.Context, Host, A, B, C) (R, error)) Handler {
	checkArgs("Func3", new(A), new(B), new(C))
	return func(ctx context.Context, h Host, params []any) (any, error) {
		var a A
		var b B
		var c C
		if err := decodeArgs(params, &a, &b, &c); err != nil {
			return nil, err
		}
		return result(f(ctx, h, a, b, c))
	}
}

// Func4 is a Handler of f, with 4 arguments.
func Func4[A, B, C, D, R any](f func(context.Context, Host, A, B, C, D) (R, error)) Handler {
	checkArgs("Func4", new(A), new(B), new(C), new(D))
	return func(ctx context.Context, h Host, params []any) (any, error) {
		var a A
		var b B
		var c C
		var d D
		if err := decodeArgs(params, &a, &b, &c, &d); err != nil {
			return nil, err
		}
		return result(f(ctx, h, a, b, c, d))
	}
}

// Func5 is a Handler of f, with 5 arguments.
func Func5[A, B, C, D, E, R any](f func(context.Context, Host, A, B, C, D, E) (R, error)) Handler {
	checkArgs("Func5", new(A), new(B), new(C), new(D), new(E))
	return func(ctx context.Context, h Host, params []any) (any, error) {
		var a A
		var b B
		var c C
		var d D
		var e E
		if err := decodeArgs(params, &a, &b, &c, &d, &e); err != nil {
			return nil, err
		}
		return result(f(ctx, h, a, b, c, d, e))
	}
}

// Pure0 is a Handler of f, with no argument, without the context and the Host.
func Pure0[R any](f func() (R, error)) Handler {
	return func(_ context.Context, _ Host, params []any) (any, error) {
		if err := decodeArgs(params); err != nil {
			return nil, err
		}
		return result(f())
	}
}

// Pure1 is a Handler of f, with one argument, without the context and the Host.
func Pure1[A, R any](f func(A) (R, error)) Handler {
	checkArgs("Pure1", new(A))
	return func(_ context.Context, _ Host, params []any) (any, error) {
		var a A
		if err := decodeArgs(params, &a); err != nil {
			return nil, err
		}
		return result(f(a))
	}
}

// Pure2 is a Handler of f, with 2 arguments, without the context and the Host.
func Pure2[A, B, R any](f func(A, B) (R, error)) Handler {
	checkArgs("Pure2", new(A), new(B))
	return func(_ context.Context, _ Host, params []any) (any, error) {
		var a A
		var b B
		if err := decodeArgs(params, &a, &b); err != nil {
			return nil, err
		}
		return result(f(a, b))
	}
}

// Pure3 is a Handler of f, with 3 arguments, without the context and the Host.
func Pure3[A, B, C, R any](f func(A, B, C) (R, error)) Handler {
	checkArgs("Pure3", new(A), new(B), new(C))
	return func(_ context.Context, _ Host, params []any) (any, error) {
		var a A
		var b B
		var c C
		if err := decodeArgs(params, &a, &b, &c); err != nil {
			return nil, err
		}
		return result(f(a, b, c))
	}
}

// Pure4 is a Handler of f, with 4 arguments, without the context and the Host.
func Pure4[A, B, C, D, R any](f func(A, B, C, D) (R, error)) Handler {
	checkArgs("Pure4", new(A), new(B), new(C), new(D))
	return func(_ context.Context, _ Host, params []any) (any, error) {
		var a A
		var b B
		var c C
		var d D
		if err := decodeArgs(params, &a, &b, &c, &d); err != nil {
			return nil, err
		}
		return result(f(a, b, c, d))
	}
}

// Pure5 is a Handler of f, with 5 arguments, without the context and the Host.
func Pure5[A, B, C, D, E, R any](f func(A, B, C, D, E) (R, error)) Handler {
	checkArgs("Pure5", new(A), new(B), new(C), new(D), new(E))
	return func(_ context.Context, _ Host, params []any) (any, error) {
		var a A
		var b B
		var c C
		var d D
		var e E
		if err := decodeArgs(params, &a, &b, &c, &d, &e); err != nil {
			return nil, err
		}
		return result(f(a, b, c, d, e))
	}
}
