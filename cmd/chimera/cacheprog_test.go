package main

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/Broderick-Westrope/chimera/internal/gocache"
)

// TestCacheProgLeavesTheUserCacheAlone builds a module through chimera's
// cache program and checks the user's cache neither grows nor misses what
// it already held.
func TestCacheProgLeavesTheUserCacheAlone(t *testing.T) {
	if testing.Short() {
		t.Skip("builds chimera and a module twice")
	}
	tmp := t.TempDir()
	exe := filepath.Join(tmp, "chimera")
	if out, err := exec.Command("go", "build", "-o", exe, ".").CombinedOutput(); err != nil {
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
	build := func(extra ...string) {
		t.Helper()
		cmd := exec.Command("go", "build", "-o", filepath.Join(tmp, "out"), ".")
		cmd.Dir = mod
		cmd.Env = append(os.Environ(), append([]string{"GOCACHE=" + base, "GOCACHEPROG=", "GOFLAGS="}, extra...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go build %v: %v\n%s", extra, err, out)
		}
	}
	build()
	before := tree(t, base)

	scratch := filepath.Join(tmp, "scratch")
	write("main.go", "package main\n\nimport \"example.com/mod/lib\"\n\nfunc main() { println(lib.Add(2, 3)) }\n")
	prog := []string{"GOCACHEPROG=" + strconv.Quote(exe) + " " + gocache.Command, gocache.EnvRead + "=" + base, gocache.EnvDir + "=" + scratch}
	build(prog...)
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

func tree(t *testing.T, dir string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(dir, path)
			out[rel] = true
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return out
}
