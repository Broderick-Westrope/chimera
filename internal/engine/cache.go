package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Broderick-Westrope/chimera/internal/mutation"
)

// lastRun is what a run remembers for --mutant: per package, a hash of
// every file and which tests reached each judged mutant. It lives in the
// user cache directory, never in the module.
type lastRun struct {
	path     string
	Packages map[string]*cachedPackage `json:"packages"`
}

type cachedPackage struct {
	Files map[string]string `json:"files"`
	Tests []string          `json:"tests"`
	// Reached has an entry, possibly empty, for every mutant the run
	// judged, so a missing entry means "unknown", not "reached by none".
	Reached map[string][]string `json:"reached"`
}

func cachePath(moduleDir string) (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("find the user cache directory: %w", err)
	}
	sum := sha256.Sum256([]byte(moduleDir))
	return filepath.Join(dir, "chimera", hex.EncodeToString(sum[:8]), "last.json"), nil
}

func loadLastRun(moduleDir string) *lastRun {
	path, err := cachePath(moduleDir)
	if err != nil {
		return nil
	}
	lr := &lastRun{path: path, Packages: map[string]*cachedPackage{}}
	data, err := os.ReadFile(path)
	if err != nil {
		return lr
	}
	if err := json.Unmarshal(data, lr); err != nil || lr.Packages == nil {
		lr.Packages = map[string]*cachedPackage{}
	}
	return lr
}

// saveLastRun records this run's packages. A --mutant run saves nothing:
// it traced only some tests, so its reach can't stand in for a full run's.
func saveLastRun(e *engine) error {
	if e.cache == nil || e.cfg.Mutant != "" {
		return nil
	}
	for _, pr := range e.runs {
		if !pr.hasTests {
			continue
		}
		cp := &cachedPackage{Files: hashFiles(pr.pkg.Dir), Tests: pr.tests, Reached: map[string][]string{}}
		for _, s := range pr.sites {
			for _, m := range s.Mutants {
				if m.Engine == mutation.EngineSchemata {
					cp.Reached[m.StableID] = append([]string{}, pr.reach[m.ID]...)
				}
			}
		}
		e.cache.Packages[pr.pkg.Path] = cp
	}
	data, err := json.MarshalIndent(e.cache, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the last-run cache: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(e.cache.path), 0o755); err != nil {
		return fmt.Errorf("create the cache directory: %w", err)
	}
	if err := os.WriteFile(e.cache.path, data, 0o644); err != nil {
		return fmt.Errorf("write the last-run cache: %w", err)
	}
	return nil
}

// testsFor returns the tests that could reach the mutant now: those the
// last run saw reach it, any test that's new since, and every test in a
// test file that changed. It returns false when the cache can't answer,
// because the package's code changed or the mutant wasn't judged.
func (lr *lastRun) testsFor(pkg *mutation.Package, stableID string, current []string) ([]string, bool) {
	cp := lr.Packages[pkg.Path]
	if cp == nil {
		return nil, false
	}
	reached, known := cp.Reached[stableID]
	if !known {
		return nil, false
	}
	now := hashFiles(pkg.Dir)
	var changedTests []string
	for name, sum := range now {
		isTest := strings.HasSuffix(name, "_test.go")
		if cp.Files[name] == sum {
			continue
		}
		if !isTest {
			return nil, false
		}
		changedTests = append(changedTests, name)
	}
	for name := range cp.Files {
		if _, ok := now[name]; !ok && !strings.HasSuffix(name, "_test.go") {
			return nil, false
		}
	}

	want := map[string]bool{}
	for _, t := range reached {
		want[t] = true
	}
	for _, t := range current {
		if !slices.Contains(cp.Tests, t) {
			want[t] = true
		}
	}
	for _, name := range changedTests {
		for _, t := range testsDeclaredIn(filepath.Join(pkg.Dir, name)) {
			want[t] = true
		}
	}
	var out []string
	for _, t := range current {
		if want[t] {
			out = append(out, t)
		}
	}
	return out, true
}

func hashFiles(dir string) map[string]string {
	out := map[string]string{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		sum := sha256.Sum256(data)
		out[entry.Name()] = hex.EncodeToString(sum[:])
	}
	return out
}

func testsDeclaredIn(path string) []string {
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	var names []string
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		name := fn.Name.Name
		if strings.HasPrefix(name, "Test") || strings.HasPrefix(name, "Fuzz") || strings.HasPrefix(name, "Example") {
			names = append(names, name)
		}
	}
	return names
}
