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
	"time"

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
	// Durations are each test's traced time in milliseconds.
	Durations map[string]int64 `json:"durations"`
	// Reached has an entry, possibly empty, for every mutant the run
	// judged, so a missing entry means "unknown", not "reached by none".
	Reached map[string][]string `json:"reached"`
	// Facts are what each reaching test's trace saw of a mutant besides
	// reach, in the runtime's letters (schemata.FactKinds).
	// A cache written before facts existed has none, and can't answer.
	Facts map[string]map[string]string `json:"facts"`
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
		cp := &cachedPackage{Files: hashFiles(pr.pkg.Dir), Tests: pr.tests, Reached: map[string][]string{}, Durations: map[string]int64{}, Facts: map[string]map[string]string{}}
		for t, d := range pr.duration {
			cp.Durations[t] = d.Milliseconds()
		}
		for _, s := range pr.sites {
			for _, m := range s.Mutants {
				if m.Engine == mutation.EngineSchemata {
					cp.Reached[m.StableID] = append([]string{}, pr.reach[m.ID]...)
					for t, f := range pr.facts[m.ID] {
						if cp.Facts[m.StableID] == nil {
							cp.Facts[m.StableID] = map[string]string{}
						}
						cp.Facts[m.StableID][t] = f.String()
					}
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

// cachedReach is what the last run knows about one mutant's tests now.
type cachedReach struct {
	// reached are tests the last run saw reach the mutant, in unchanged
	// test files, with their traced durations. They needn't be traced again.
	reached map[string]time.Duration
	// facts are what the last run's trace of each reached test saw of the
	// mutant besides reach.
	facts map[string]testFacts
	// retrace are tests that are new or in a changed test file, which
	// must be traced to learn whether they reach it.
	retrace []string
}

// reachFor answers from the last run when it can: every file the last run
// saw must be unchanged (new test files are fine, and their tests are
// traced) and the mutant must have been judged. It returns false
// otherwise.
func (lr *lastRun) reachFor(pkg *mutation.Package, stableID string, current []string) (cachedReach, bool) {
	cp := lr.Packages[pkg.Path]
	if cp == nil {
		return cachedReach{}, false
	}
	reached, known := cp.Reached[stableID]
	if !known || cp.Facts == nil {
		return cachedReach{}, false
	}
	now := hashFiles(pkg.Dir)
	var changedTestFiles []string
	for name, sum := range now {
		if cp.Files[name] == sum {
			continue
		}
		if !strings.HasSuffix(name, "_test.go") {
			return cachedReach{}, false
		}
		changedTestFiles = append(changedTestFiles, name)
		// A changed test file can change what any test reaches through a
		// shared helper, unless it only added tests in a new file. Even a
		// new file can, through setup every test runs.
		if _, existed := cp.Files[name]; existed || hasSetup(filepath.Join(pkg.Dir, name)) {
			return cachedReach{}, false
		}
	}
	for name := range cp.Files {
		if _, ok := now[name]; !ok && !strings.HasSuffix(name, "_test.go") {
			return cachedReach{}, false
		}
	}

	retrace := map[string]bool{}
	for _, t := range current {
		if !slices.Contains(cp.Tests, t) {
			retrace[t] = true
		}
	}
	for _, name := range changedTestFiles {
		for _, t := range testsDeclaredIn(filepath.Join(pkg.Dir, name)) {
			retrace[t] = true
		}
	}
	out := cachedReach{reached: map[string]time.Duration{}, facts: map[string]testFacts{}}
	for _, t := range reached {
		if !slices.Contains(current, t) || retrace[t] {
			continue
		}
		ms, ok := cp.Durations[t]
		if !ok {
			// Without a duration there's no budget to time it out by.
			retrace[t] = true
			continue
		}
		out.reached[t] = time.Duration(ms) * time.Millisecond
		out.facts[t] = parseFacts(cp.Facts[stableID][t])
	}
	for _, t := range current {
		if retrace[t] {
			out.retrace = append(out.retrace, t)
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

// hasSetup reports whether a file declares something that runs before any
// test: init, TestMain, or a package-level variable with an initializer.
// It reports true when the file doesn't parse.
func hasSetup(path string) bool {
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		return true
	}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil && (d.Name.Name == "init" || d.Name.Name == "TestMain") {
				return true
			}
		case *ast.GenDecl:
			if d.Tok != token.VAR {
				continue
			}
			for _, spec := range d.Specs {
				if len(spec.(*ast.ValueSpec).Values) > 0 {
					return true
				}
			}
		}
	}
	return false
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
