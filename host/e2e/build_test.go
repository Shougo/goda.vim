package e2e_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Shougo/goda.vim/sdk/e2etest"
)

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// fileURL is the file:// URL of the directory path (C:/x is /C:/x).
func fileURL(path string) string {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return "file://" + p
}

// TestBuild builds a configuration with goda#build(): the module it
// requires comes from g:goda#workspace.
func TestBuild(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries and starts editors")
	}
	eds := editors(t)
	if len(eds) == 0 {
		t.Skip("neither vim (with +job and +channel) nor nvim is installed")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs("testdata/build.vim")
	if err != nil {
		t.Fatal(err)
	}
	for _, ed := range eds {
		t.Run(ed.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{
				// The configuration requires a version of example.com/godalib
				// whose source cannot be downloaded: the proxy has its go.mod
				// only, as go reads it when a package is missing.
				"cfg/go.mod": "module example.com/cfg\n\ngo 1.21\n\nrequire example.com/godalib v1.0.0 // a comment\n",
				// With an argument, it runs a while: a binary that runs
				// (in another Vim, say) when it is built again.
				"cfg/main.go": "package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\t\"time\"\n\n" +
					"\t\"example.com/godalib\"\n)\n\n" +
					"func main() {\n\tif len(os.Args) > 1 {\n\t\ttime.Sleep(time.Minute)\n\t}\n" +
					"\tfmt.Println(godalib.Where)\n}\n",
				"lib/go.mod": "module example.com/godalib\n\ngo 1.22.1\n",
				"lib/lib.go": "package godalib\n\nconst Where = \"workspace\"\n",
				// Another directory of the same module: the first one is used.
				"lib2/go.mod": "module example.com/godalib\n\ngo 1.21\n",
				"lib2/lib.go": "package godalib\n\nconst Where = \"second\"\n",
				// A configuration that needs a package the module installed
				// (lib) does not have yet: an older plugin installed.
				"newer/go.mod":                             "module example.com/newer\n\ngo 1.21\n\nrequire example.com/godalib v1.0.0\n",
				"newer/main.go":                            "package main\n\nimport \"example.com/godalib/sub\"\n\nfunc main() { sub.F() }\n",
				"proxy/example.com/godalib/@v/list":        "v1.0.0\n",
				"proxy/example.com/godalib/@v/v1.0.0.info": "{\"Version\":\"v1.0.0\"}\n",
				"proxy/example.com/godalib/@v/v1.0.0.mod":  "module example.com/godalib\n\ngo 1.21\n",
				// Found without g:goda#workspace: in 'runtimepath', in a
				// package, and next to a plugin of 'runtimepath' (a lazy one
				// of a plugin manager).
				"rtp/godalib/go.mod":        "module example.com/godalib\n\ngo 1.21\n",
				"rtp/godalib/lib.go":        "package godalib\n\nconst Where = \"runtimepath\"\n",
				"pack/p/opt/godalib/go.mod": "module example.com/godalib\n\ngo 1.21\n",
				"pack/p/opt/godalib/lib.go": "package godalib\n\nconst Where = \"pack\"\n",
				"plugged/plugin/go.mod":     "module example.com/plugin\n\ngo 1.21\n",
				"plugged/godalib/go.mod":    "module example.com/godalib\n\ngo 1.21\n",
				"plugged/godalib/lib.go":    "package godalib\n\nconst Where = \"lazy\"\n",
				// A configuration that requires two modules.
				"two/go.mod": "module example.com/two\n\ngo 1.21\n\nrequire (\n" +
					"\texample.com/another v1.0.0\n\texample.com/godalib v1.0.0\n)\n",
				"two/main.go": "package main\n\nimport (\n\t_ \"example.com/another\"\n" +
					"\t_ \"example.com/godalib\"\n)\n\nfunc main() {}\n",
				"another/go.mod":     "module example.com/another\n\ngo 1.21\n",
				"another/another.go": "package another\n",
				// In a git repository: its refs say when it changes.
				"plugged/godalib/.git/HEAD":            "ref: refs/heads/main\n",
				"plugged/godalib/.git/refs/heads/main": "0123456789012345678901234567890123456789\n",
				// Not required by the configuration, and broken.
				"other/go.mod": "module example.com/other\n\ngo 1.99\n\nrequire nonexistent.invalid/x v1.0.0\n",
			})
			out := filepath.Join(dir, "out.txt")
			log := filepath.Join(dir, "messages.txt")
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, ed.bin, ed.args(script, log)...)
			cmd.Dir = dir
			cmd.Env = append(e2etest.Environ(), "GODA_RTP="+root, "GODA_OUT="+out, "GODA_BUILD_DIR="+dir,
				"GOPROXY="+fileURL(filepath.Join(dir, "proxy")), "GOSUMDB=off", "GOFLAGS=", "GOTOOLCHAIN=local")
			if b, err := cmd.CombinedOutput(); err != nil {
				msgs, _ := os.ReadFile(log)
				t.Fatalf("%v\n%s\n%s", err, b, msgs)
			}
			b, err := os.ReadFile(out)
			if err != nil {
				msgs, _ := os.ReadFile(log)
				t.Fatalf("no results: %v\n%s", err, msgs)
			}
			got := map[string]string{}
			for line := range strings.SplitSeq(strings.TrimRight(string(b), "\n"), "\n") {
				k, v, _ := strings.Cut(line, "\t")
				got[k] = v
			}
			want := map[string]string{
				"no_workspace":      "failed",
				"log_failed":        "1",
				"log_built":         "1",
				"no_workspace_bin":  "0",
				"no_workspace_hint": "0",
				"user_go_work":      "failed",
				"user_go_work_bin":  "0",
				"found_rtp":         "runtimepath",
				"found_pack":        "pack",
				"found_lazy":        "lazy",
				"stamp_git":         "1",
				"outdated_git_file": "0",
				"outdated_git":      "1",
				"workspace":         "workspace",
				"gowork_restored":   "kept",
				"go_version":        "['go 1.22.1']",
				"uses":              "2",
				"other_used":        "0",
				"outdated_built":    "0",
				"stamp_files":       "[1, 1, 0]",
				"outdated_file":     "1",
				"outdated_rebuilt":  "0",
				"outdated_dir":      "1",
				"outdated_none":     "0",
				// The workspace.
				"outdated_same_workspace":    "0",
				"outdated_not_required":      "0",
				"outdated_other_dir":         "1",
				"outdated_no_workspace":      "1",
				"outdated_found_later":       "1",
				"outdated_old_stamp":         "1",
				"outdated_rebuilt_workspace": "0",
				"outdated_order":             "[2, 0]",
				// goda#rebuild_outdated().
				"rebuild_outdated_fresh":   "0",
				"rebuild_outdated_newer":   "1",
				"rebuild_outdated_again":   "0",
				"rebuild_outdated_unknown": "1",
				"rebuild_outdated_none":    "1",
				// goda#rebuild_async().
				"async_running":       "1",
				"async_done":          "1",
				"async_built":         "1",
				"async_outdated":      "0",
				"async_bin":           "workspace",
				"async_go_work":       "1",
				"async_next":          "[]",
				"async_again":         "2",
				"async_changed":       "1",
				"async_changed_error": "1",
				"async_changed_next":  "[]",
				"async_failed":        "1",
				"async_failed_bin":    "workspace",
				"async_bad_options":   "[0, 1]",
				"async_bad_mkdir":     "[0, 1]",
				"older_plugin":        "example.com/godalib: " + samePath(t, filepath.Join(dir, "lib")) + " (without example.com/godalib/sub)",
				"older_hint":          "1",
				"running":             "workspace",
				"running_tmp":         "0",
				"aside_removed":       "[]",
			}
			// The directory is as the editor says it: the long names (Vim) or
			// the short ones (Neovim) on MS-Windows, with "\" only.
			if m, rest, ok := strings.Cut(got["older_plugin"], ": "); ok {
				if path, without, ok := strings.Cut(rest, " ("); ok {
					if runtime.GOOS == "windows" && strings.Contains(path, "/") {
						t.Errorf("older_plugin: %q mixes the separators", path)
					}
					got["older_plugin"] = m + ": " + samePath(t, path) + " (" + without
				}
			}
			for k, v := range want {
				if got[k] != v {
					t.Errorf("%s: got %q, want %q", k, got[k], v)
				}
			}
		})
	}
}

// samePath is PATH as the file system names it: the separators, the
// symbolic links (/var is /private/var on macOS) and the short names of
// MS-Windows resolved.
func samePath(t *testing.T, path string) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(path)
	if err != nil {
		return filepath.Clean(path)
	}
	return p
}
