package engine

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Broderick-Westrope/chimera/internal/mutation"
	"github.com/Broderick-Westrope/chimera/internal/schemata"
)

func TestReachFor(t *testing.T) {
	write := func(dir, name, src string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	setup := func(t *testing.T) (*mutation.Package, *lastRun) {
		dir := t.TempDir()
		write(dir, "p.go", "package p\n")
		write(dir, "p_test.go", "package p\n\nfunc TestA(t *testing.T) {}\nfunc TestB(t *testing.T) {}\n")
		pkg := &mutation.Package{Path: "example.com/p", Dir: dir}
		lr := &lastRun{Packages: map[string]*cachedPackage{pkg.Path: {
			Files:     hashFiles(dir),
			Tests:     []string{"TestA", "TestB"},
			Durations: map[string]int64{"TestA": 5, "TestB": 7},
			Reached:   map[string][]string{"m": {"TestA"}},
			Facts:     map[string]map[string]string{"m": {"TestA": "it"}},
		}}}
		return pkg, lr
	}

	t.Run("unchanged reuses reach", func(t *testing.T) {
		pkg, lr := setup(t)
		got, ok := lr.reachFor(pkg, "m", []string{"TestA", "TestB"})
		if !ok || got.reached["TestA"] != 5*time.Millisecond || len(got.retrace) != 0 || got.facts["TestA"] != factInfected|factTrue {
			t.Fatalf("got %+v, %v", got, ok)
		}
	})
	t.Run("a new test file is traced", func(t *testing.T) {
		pkg, lr := setup(t)
		write(pkg.Dir, "new_test.go", "package p\n\nfunc TestC(t *testing.T) {}\n")
		got, ok := lr.reachFor(pkg, "m", []string{"TestA", "TestB", "TestC"})
		if !ok || !slices.Equal(got.retrace, []string{"TestC"}) || len(got.reached) != 1 {
			t.Fatalf("got %+v, %v", got, ok)
		}
	})
	t.Run("a new test file with setup can't be trusted", func(t *testing.T) {
		setups := map[string]string{
			"init":        "func init() { helper() }\n",
			"TestMain":    "func TestMain(m *testing.M) { m.Run() }\n",
			"initialized": "var cache = load()\n",
		}
		for name, decl := range setups {
			t.Run(name, func(t *testing.T) {
				pkg, lr := setup(t)
				write(pkg.Dir, "new_test.go", "package p\n\n"+decl+"\nfunc TestC(t *testing.T) {}\n")
				if _, ok := lr.reachFor(pkg, "m", []string{"TestA", "TestB", "TestC"}); ok {
					t.Fatal("trusted the cache after a new test file added setup")
				}
			})
		}
	})
	t.Run("a new test file with a plain var is traced", func(t *testing.T) {
		pkg, lr := setup(t)
		write(pkg.Dir, "new_test.go", "package p\n\nvar seen int\n\nfunc TestC(t *testing.T) {}\n")
		if _, ok := lr.reachFor(pkg, "m", []string{"TestA", "TestB", "TestC"}); !ok {
			t.Fatal("distrusted the cache over a var with no initializer")
		}
	})
	t.Run("a changed test file can't be trusted", func(t *testing.T) {
		pkg, lr := setup(t)
		write(pkg.Dir, "p_test.go", "package p\n\nfunc TestA(t *testing.T) { helper() }\n")
		if _, ok := lr.reachFor(pkg, "m", []string{"TestA"}); ok {
			t.Fatal("trusted the cache after a test file changed")
		}
	})
	t.Run("changed code can't be trusted", func(t *testing.T) {
		pkg, lr := setup(t)
		write(pkg.Dir, "p.go", "package p\n\nvar x = 1\n")
		if _, ok := lr.reachFor(pkg, "m", []string{"TestA", "TestB"}); ok {
			t.Fatal("trusted the cache after the code changed")
		}
	})
	t.Run("an unjudged mutant is unknown", func(t *testing.T) {
		pkg, lr := setup(t)
		if _, ok := lr.reachFor(pkg, "other", []string{"TestA", "TestB"}); ok {
			t.Fatal("answered for a mutant the last run didn't judge")
		}
	})
	t.Run("a cache from before facts can't explain survivors", func(t *testing.T) {
		pkg, lr := setup(t)
		lr.Packages[pkg.Path].Facts = nil
		if _, ok := lr.reachFor(pkg, "m", []string{"TestA", "TestB"}); ok {
			t.Fatal("reused reach with no facts to classify it by")
		}
	})
}

func TestFactLetters(t *testing.T) {
	for i := range schemata.FactKinds {
		if got, want := testFacts(1<<i).String(), string(schemata.FactKinds[i]); got != want {
			t.Errorf("fact %d is %q, the runtime writes %q", i, got, want)
		}
	}
}
