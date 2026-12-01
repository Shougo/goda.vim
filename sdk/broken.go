package sdk

import "context"

// Broken is the plugin of a configuration that could not be made (the
// Builder of a plugin configured by the user): its method "status" answers
// err, which goda#configured#new() reports as the binary starts, and the
// methods (the names of those of the plugin) fail with it. Its
// ScriptVersion is version: a broken configuration says why, not that the
// binary is to be built again.
func Broken(name string, version int, err error, methods []string) Plugin {
	return broken{name: name, version: version, err: err, methods: methods}
}

type broken struct {
	name    string
	version int
	err     error
	methods []string
}

func (b broken) Name() string       { return b.name }
func (b broken) ScriptVersion() int { return b.version }

func (b broken) Handlers() map[string]Handler {
	hs := make(map[string]Handler, len(b.methods)+1)
	for _, name := range b.methods {
		hs[name] = func(context.Context, Host, []any) (any, error) { return nil, b.err }
	}
	hs["status"] = func(context.Context, Host, []any) (any, error) { return b.err.Error(), nil }
	return hs
}
