package ratchet_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Broderick-Westrope/chimera/internal/engine"
	"github.com/Broderick-Westrope/chimera/internal/ratchet"
)

const clampGo = `package clamp

// Clamp limits x to at most 10.
func Clamp(x int) int {
	if x > 10 {
		return 11
	}
	return x
}
`

const clampTest = `package clamp

import "testing"

func TestSmall(t *testing.T) {
	if got := Clamp(3); got != 3 {
		t.Errorf("Clamp(3) = %d, want 3", got)
	}
}
`

const largeTest = `package clamp

import "testing"

func TestLarge(t *testing.T) {
	if got := Clamp(20); got != 10 {
		t.Errorf("Clamp(20) = %d, want 10", got)
	}
}
`

func TestFixWithItsRegressionTestPasses(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a module copy twice")
	}
	repo := newModule(t, map[string]string{"clamp/clamp.go": clampGo, "clamp/clamp_test.go": clampTest})
	replace(t, repo, "clamp/clamp.go", "return 11", "return 10")
	write(t, repo, "clamp/large_test.go", largeTest)
	commit(t, repo)
	rep := failToPass(t, repo)
	f := rep.FailToPass
	if f == nil || f.Untested {
		t.Fatalf("fail-to-pass = %+v, want a tested change", f)
	}
	if got := regressionTests(f, "example.com/f2p/clamp"); !slices.Equal(got, []string{"TestLarge"}) {
		t.Errorf("regression tests = %v, want [TestLarge]", got)
	}
	if !slices.Equal(f.Changed, []string{"clamp/clamp.go"}) {
		t.Errorf("changed = %v, want [clamp/clamp.go]", f.Changed)
	}
	if rep.Failed() {
		t.Error("the run failed")
	}
}

func TestFixWithoutATestFails(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a module copy")
	}
	repo := newModule(t, map[string]string{"clamp/clamp.go": clampGo, "clamp/clamp_test.go": clampTest})
	replace(t, repo, "clamp/clamp.go", "return 11", "return 10")
	commit(t, repo)
	rep := failToPass(t, repo)
	if f := rep.FailToPass; f == nil || !f.Untested {
		t.Fatalf("fail-to-pass = %+v, want an untested change", f)
	}
	if !rep.Failed() {
		t.Error("the run didn't fail")
	}
}

// newModule writes a go.mod for example.com/f2p and files into a git
// repository whose main branch is the base, and checks out a feature branch.
func newModule(t *testing.T, files map[string]string) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "repo")
	write(t, repo, "go.mod", "module example.com/f2p\n\ngo 1.24\n")
	for rel, content := range files {
		write(t, repo, rel, content)
	}
	git(t, repo, "init", "-q", "-b", "main")
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "base")
	git(t, repo, "checkout", "-q", "-b", "feat")
	return repo
}

func failToPass(t *testing.T, repo string, patterns ...string) *engine.Report {
	t.Helper()
	cfg := engine.Config{Dir: repo, Patterns: patterns, Diff: "main", NoCache: true, Workers: 2}
	rep, err := engine.Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := ratchet.FailToPass(context.Background(), cfg, t.TempDir(), rep); err != nil {
		t.Fatal(err)
	}
	return rep
}

func regressionTests(f *engine.FailToPass, importPath string) []string {
	for _, p := range f.Packages {
		if p.ImportPath == importPath {
			return p.RegressionTests
		}
	}
	return nil
}
