package e2etest

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// With E2ETEST_RESULT, the test binary is an editor: it writes the result.
func TestMain(m *testing.M) {
	if f := os.Getenv("E2ETEST_RESULT"); f != "" {
		if err := os.WriteFile(f, []byte("checked\nok\n"), 0o644); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestRun(t *testing.T) {
	t.Setenv("GODA_VIM", os.Args[0])
	env := append(Environ(), "E2ETEST_RESULT="+filepath.Join(t.TempDir(), "result"))
	got := Run(t, env, "E2ETEST_RESULT", Editor(t, "GODA_VIM", "vim"))
	if want := []string{"checked", "ok"}; !slices.Equal(got, want) {
		t.Errorf("Run = %q, want %q", got, want)
	}
}

func TestEnviron(t *testing.T) {
	t.Setenv("VIMRUNTIME", "/of/another/editor")
	t.Setenv("E2ETEST_KEPT", "1")
	env := Environ()
	if slices.Contains(env, "VIMRUNTIME=/of/another/editor") {
		t.Error("$VIMRUNTIME is there")
	}
	if !slices.Contains(env, "E2ETEST_KEPT=1") {
		t.Error("$E2ETEST_KEPT is not there")
	}
}

func TestModuleDir(t *testing.T) {
	want, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if got := ModuleDir(t, "github.com/Shougo/goda.vim"); got != want {
		t.Errorf("ModuleDir = %q, want %q", got, want)
	}
}
