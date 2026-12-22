// Package e2etest is for the tests of a plugin in a real Vim and Neovim:
// the editor, the binary and the environment of a scenario, a Vim script
// that writes its result to a file.
//
//	func TestVim(t *testing.T) {
//		vim := e2etest.Editor(t, "GODA_VIM", "vim")
//		env := append(e2etest.Environ(),
//			"GODA_VIM_DIR="+e2etest.ModuleDir(t, "github.com/Shougo/goda.vim"),
//			"GODA_X_BINARY="+e2etest.Build(t, "goda-x", "./testbin"),
//			"GODA_X_RESULT="+filepath.Join(t.TempDir(), "result"))
//		e2etest.Run(t, env, "GODA_X_RESULT", vim, "-N", "-u", "NONE", "-i", "NONE",
//			"-n", "--not-a-term", "-S", "testdata/test.vim")
//	}
package e2etest

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// Editor is the executable of Vim or Neovim: that of the variable env
// ("GODA_VIM" or "GODA_NVIM"), or name ("vim" or "nvim") in PATH. The test
// is skipped without one.
func Editor(t testing.TB, env, name string) string {
	t.Helper()
	if p := os.Getenv(env); p != "" {
		return p
	}
	p, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("no %s", name)
	}
	return p
}

// Environ is os.Environ() without the variables of a Vim or a Neovim that
// the test may run in (in a terminal of it): their runtime ($VIMRUNTIME of
// Neovim for Vim, say) would be that of the editor of the test, without its
// syntax and highlights.
func Environ() []string {
	return slices.DeleteFunc(os.Environ(), func(e string) bool {
		name, _, _ := strings.Cut(e, "=")
		switch name {
		case "VIM", "VIMRUNTIME", "MYVIMRC", "VIMINIT", "NVIM", "NVIM_LISTEN_ADDRESS":
			return true
		}
		return false
	})
}

// ModuleDir is the directory of the module path, as the module of the test
// requires it: for the Vim script of goda.vim, or of another plugin.
func ModuleDir(t testing.TB, path string) string {
	t.Helper()
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", path).Output()
	if err != nil {
		t.Fatalf("go list %s: %v", path, err)
	}
	return strings.TrimSpace(string(out))
}

// Build builds the main package pkg ("./testbin") and returns the binary,
// name in a temporary directory. The test is skipped with -short.
func Build(t testing.TB, name, pkg string) string {
	t.Helper()
	if testing.Short() {
		t.Skip("-short")
	}
	bin := filepath.Join(t.TempDir(), name)
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, pkg).CombinedOutput(); err != nil {
		t.Fatalf("go build %s: %v\n%s", pkg, err, out)
	}
	return bin
}

// Run runs the editor name with args and env, for a minute at most, and
// returns the lines that the scenario wrote to the file of the variable
// resultVar of env. The test fails unless one of them is "ok", and the
// editor quit in time.
func Run(t testing.TB, env []string, resultVar, name string, args ...string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	var result string
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, resultVar+"="); ok {
			result = v
		}
	}
	b, rerr := os.ReadFile(result)
	if rerr != nil {
		t.Fatalf("no result (%v): %v\n%s", err, rerr, out)
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if ctx.Err() != nil {
		// The checks may have passed, but the editor did not quit: a
		// prompt left waiting for an answer, say.
		t.Errorf("%s did not quit in time", name)
	}
	if !slices.Contains(lines, "ok") {
		t.Errorf("%s", strings.Join(lines, "\n"))
	}
	return lines
}
