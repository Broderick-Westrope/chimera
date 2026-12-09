package main

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Broderick-Westrope/chimera/internal/gocache"
)

// TestCacheProgLeavesTheUserCacheAlone builds a module through chimera's
// cache program, from a path the go command has to unquote, and checks the
// user's cache neither grows nor misses what it already held.
func TestCacheProgLeavesTheUserCacheAlone(t *testing.T) {
	if testing.Short() {
		t.Skip("builds chimera and a module twice")
	}
	tmp := t.TempDir()
	exe := filepath.Join(tmp, "Brodie's bin", "chimera")
	out, err := exec.Command("go", "build", "-o", exe, ".").CombinedOutput()
	if err != nil {
		t.Fatalf("build chimera: %v\n%s", err, out)
	}
	mod := filepath.Join(tmp, "mod")
	write := func(name, src string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(mod, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(mod, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/mod\n\ngo 1.24\n")
	write("lib/lib.go", "package lib\n\nfunc Add(a, b int) int { return a + b }\n")
	write("main.go", "package main\n\nimport \"example.com/mod/lib\"\n\nfunc main() { println(lib.Add(1, 2)) }\n")

	base := filepath.Join(tmp, "usercache")
	build := func(extra ...string) string {
		t.Helper()
		cmd := exec.Command("go", "build", "-x", "-o", filepath.Join(tmp, "out"), ".")
		cmd.Dir = mod
		cmd.Env = append(os.Environ(), append([]string{"GOCACHE=" + base, "GOCACHEPROG=", "GOFLAGS="}, extra...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go build %v: %v\n%s", extra, err, out)
		}
		return string(out)
	}
	build()
	before := tree(t, base)

	scratch := filepath.Join(tmp, "scratch")
	write("main.go", "package main\n\nimport \"example.com/mod/lib\"\n\nfunc main() { println(lib.Add(2, 3)) }\n")
	quoted, err := quoteArg(exe)
	if err != nil {
		t.Fatal(err)
	}
	prog := []string{"GOCACHEPROG=" + quoted + " " + gocache.Command, gocache.EnvRead + "=" + base, gocache.EnvDir + "=" + scratch}
	if out := build(prog...); strings.Contains(out, "-p example.com/mod/lib ") {
		t.Errorf("lib was compiled again instead of read from the user's cache:\n%s", out)
	}
	build(prog...)

	after := tree(t, base)
	for name := range after {
		if _, ok := before[name]; !ok && filepath.Base(name) != "trim.txt" {
			t.Errorf("the cache program added %s to the user's cache", name)
		}
	}
	if len(tree(t, scratch)) == 0 {
		t.Error("nothing was kept in the scratch directory")
	}
}

func tree(t *testing.T, dir string) map[string]struct{} {
	t.Helper()
	out := map[string]struct{}{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(dir, path)
			out[rel] = struct{}{}
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return out
}

func TestQuoteArg(t *testing.T) {
	tests := map[string]struct {
		in   string
		want string
	}{
		"plain":        {in: "/usr/bin/chimera", want: "'/usr/bin/chimera'"},
		"space":        {in: "/Users/a b/chimera", want: "'/Users/a b/chimera'"},
		"backslash":    {in: `C:\bin\chimera.exe`, want: `'C:\bin\chimera.exe'`},
		"single quote": {in: "/Users/Brodie's/chimera", want: `"/Users/Brodie's/chimera"`},
		"double quote": {in: `/tmp/a"b/chimera`, want: `'/tmp/a"b/chimera'`},
		"both quotes":  {in: `/tmp/a'b"c/chimera`, want: ""},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := quoteArg(tc.in)
			if tc.want == "" {
				if err == nil {
					t.Fatalf("got %s, want an error", got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Errorf("got %s, %v, want %s", got, err, tc.want)
			}
		})
	}
}
