package sdk_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/Shougo/goda.vim/sdk"
)

func TestBroken(t *testing.T) {
	bad := errors.New("unknown source \"x\"")
	p := sdk.Broken("foo", 3, bad, []string{"start", "quit"})
	if p.Name() != "foo" {
		t.Errorf("Name = %q", p.Name())
	}
	if v, ok := p.(sdk.ScriptVersioner); !ok || v.ScriptVersion() != 3 {
		t.Errorf("ScriptVersion: %v", p)
	}
	hs := p.Handlers()
	if got := slices.Sorted(maps.Keys(hs)); !slices.Equal(got, []string{"quit", "start", "status"}) {
		t.Errorf("methods = %q", got)
	}
	if v, err := hs["status"](context.Background(), nil, nil); err != nil || v != bad.Error() {
		t.Errorf("status = %v, %v", v, err)
	}
	if _, err := hs["start"](context.Background(), nil, nil); !errors.Is(err, bad) {
		t.Errorf("start: %v", err)
	}
}
