// Package ratchet checks that a branch didn't weaken its tests: every
// mutant the base branch's tests kill must still be killed by the branch's.
package ratchet

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Broderick-Westrope/chimera/internal/diff"
	"github.com/Broderick-Westrope/chimera/internal/engine"
	"github.com/Broderick-Westrope/chimera/internal/mutation"
)

// Run is engine.Run that also runs the base's tests against the branch's
// code, in a copy of the module under cacheDir, and reports every mutant
// they kill that the branch's tests don't as WEAKENED. cfg.Diff names the
// base. A branch that changes no tests or testdata runs no copy.
func Run(ctx context.Context, cfg engine.Config, cacheDir string) (*engine.Report, error) {
	if cfg.Diff == "" {
		return nil, errors.New("the ratchet needs --diff to know the base")
	}
	if cfg.Mutant != "" {
		return nil, errors.New("the ratchet can't be combined with --mutant")
	}
	log := cfg.Log
	if log == nil {
		log = io.Discard
	}
	start := time.Now()
	prune(cacheDir, log)
	plan, err := newPlan(cfg)
	if err != nil {
		return nil, err
	}
	summary := &engine.Ratchet{}
	killed := map[string]*mutation.Mutant{}
	var root string
	unlock := func() {}
	defer func() { unlock() }()
	if len(plan.pkgs) > 0 {
		release, err := lock(ctx, plan.copyDir(cacheDir), log)
		if err != nil {
			return nil, err
		}
		unlock = release
		root, err = plan.copyBase(cacheDir)
		if err != nil {
			return nil, err
		}
		if cfg.CacheProg != "" {
			tmp, err := os.MkdirTemp("", "chimera-ratchet-")
			if err != nil {
				return nil, fmt.Errorf("create temporary directory: %w", err)
			}
			defer os.RemoveAll(tmp)
			if plan.goEnv, err = engine.CacheEnv(cfg.CacheProg, tmp); err != nil {
				plan.warnings = append(plan.warnings, fmt.Sprintf("ratchet: building the base's tests will add to your Go build cache: %v", err))
			}
		}
		compiled, err := plan.compileBase(ctx, root, cfg.Tags)
		if err != nil {
			return nil, err
		}
		if err := plan.checkCopy(root); err != nil {
			return nil, err
		}
		for _, rel := range slices.Sorted(maps.Keys(plan.returned)) {
			if plan.added(rel) {
				continue
			}
			moduleRel, err := filepath.Rel(plan.moduleDir, filepath.Join(plan.branch.Root, filepath.FromSlash(rel)))
			if err != nil {
				return nil, err
			}
			summary.FilesNotCompared = append(summary.FilesNotCompared, filepath.ToSlash(moduleRel))
			plan.warnings = append(plan.warnings, fmt.Sprintf("ratchet: the base's %s doesn't compile against the branch's code, so its tests weren't compared", filepath.ToSlash(moduleRel)))
		}
		for _, p := range plan.pkgs {
			if compiled[p.dir] {
				summary.Packages = append(summary.Packages, p.importPath)
			} else {
				summary.PackagesNotCompared = append(summary.PackagesNotCompared, p.importPath)
				plan.warnings = append(plan.warnings, fmt.Sprintf("ratchet: the base's tests of %s don't compile against the branch's code, so none were compared", p.importPath))
			}
		}
	}
	if len(summary.Packages) > 0 {
		baseCfg := cfg
		baseCfg.Dir = filepath.Join(root, plan.moduleRel)
		baseCfg.Diff = ""
		baseCfg.Include = nil
		baseCfg.Patterns = summary.Packages
		baseCfg.SkipFailingTests = true
		baseCfg.NoCache = true
		baseCfg.Verify = 0
		baseCfg.Overhead = false
		fmt.Fprintf(log, "chimera: ratchet: running the base's tests of %d packages in %s\n", len(summary.Packages), baseCfg.Dir)
		base, err := engine.Run(ctx, baseCfg)
		if err != nil {
			return nil, fmt.Errorf("run the base's tests: %w", err)
		}
		if err := plan.checkTests(root, cfg.Tags, base); err != nil {
			return nil, err
		}
		for _, importPath := range slices.Sorted(maps.Keys(base.LeftOut)) {
			for _, test := range base.LeftOut[importPath] {
				summary.TestsDropped = append(summary.TestsDropped, importPath+" "+test)
				plan.warnings = append(plan.warnings, fmt.Sprintf("ratchet: the base's %s in %s failed in the base copy, so it wasn't compared: its expectation may have changed, or it may need files the copy doesn't have (.git, gitignored files)", test, importPath))
			}
		}
		for _, m := range base.Mutants {
			// A timeout on a loaded machine is too weak a signal to
			// accuse the branch of losing a kill.
			if m.Status == mutation.Killed {
				killed[m.StableID] = m
			}
		}
	}
	unlock()
	unlock = func() {}
	summary.BaseTime = time.Since(start)

	cfg.Include = map[string]bool{}
	cfg.Confirm = map[string]string{}
	for id, m := range killed {
		cfg.Include[id] = true
		cfg.Confirm[id] = m.KilledBy
	}
	rep, err := engine.Run(ctx, cfg)
	if err != nil {
		return nil, err
	}
	judged := map[string]bool{}
	for _, m := range rep.Mutants {
		judged[m.StableID] = true
	}
	for _, id := range slices.Sorted(maps.Keys(killed)) {
		if !judged[id] {
			return nil, fmt.Errorf("ratchet: the base's tests killed %s, but the branch run has no such mutant, so the copy's code differs from the working tree's", id)
		}
	}
	lines, err := diff.Changed(plan.moduleDir, cfg.Diff)
	if err != nil {
		return nil, err
	}
	kept := rep.Mutants[:0]
	for _, m := range rep.Mutants {
		b := killed[m.StableID]
		if b != nil && (m.Status == mutation.Lived || m.Status == mutation.NotCovered) {
			m.Status = mutation.Weakened
			m.KilledOnBaseBy = b.KilledBy
		}
		// The base's kills that still hold are only there to be checked;
		// a --diff report never had them.
		if m.Status == mutation.Weakened || b == nil || lines.Contains(resolve(m.Site.File.Path), m.Site.Position().Line) {
			kept = append(kept, m)
		}
	}
	rep.Mutants = kept
	rep.Ratchet = summary
	for _, w := range plan.warnings {
		rep.Warnings = append(rep.Warnings, w)
		fmt.Fprintf(log, "chimera: warning: %s\n", w)
	}
	return rep, nil
}

// plan is what the ratchet compares.
type plan struct {
	branch *diff.Branch
	// moduleRel is the module's directory relative to the toplevel.
	moduleRel string
	moduleDir string
	pkgs      []pkg
	// restore are the changes the base copy undoes.
	restore  []diff.Change
	warnings []string
	// workspace are the go.work file and its go.work.sum, relative to the
	// toplevel, which the copy takes even when git ignores them.
	workspace []string
	// returned are restored paths that got their branch versions back
	// because the base's didn't compile.
	returned map[string]bool
	// goEnv is added to the environment of the go commands that build
	// the copy's tests.
	goEnv []string
}

type pkg struct {
	// dir is relative to the toplevel, with forward slashes.
	dir        string
	importPath string
}

func newPlan(cfg engine.Config) (*plan, error) {
	patterns := cfg.Patterns
	if len(patterns) == 0 {
		patterns = []string{"./..."}
	}
	args := []string{"list", "-f", "{{.Dir}}\t{{.ImportPath}}\t{{with .Module}}{{.Dir}}{{end}}"}
	if cfg.Tags != "" {
		args = append(args, "-tags", cfg.Tags)
	}
	out, err := goCmd(cfg.Dir, append(args, patterns...)...)
	if err != nil {
		return nil, err
	}
	p := &plan{}
	p.branch, err = diff.Compare(cfg.Dir, cfg.Diff)
	if err != nil {
		return nil, err
	}
	if err := p.checkWorkspace(cfg.Dir); err != nil {
		return nil, err
	}
	listed := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 3 {
			continue
		}
		if p.moduleDir == "" && fields[2] != "" {
			p.moduleDir = resolve(fields[2])
		}
		rel, err := filepath.Rel(p.branch.Root, resolve(fields[0]))
		if err != nil {
			continue
		}
		listed[filepath.ToSlash(rel)] = fields[1]
	}
	if p.moduleDir == "" {
		return nil, errors.New("the packages are not in a Go module")
	}
	moduleRel, err := filepath.Rel(p.branch.Root, p.moduleDir)
	if err != nil {
		return nil, fmt.Errorf("find the module in the git toplevel: %w", err)
	}
	p.moduleRel = moduleRel

	changed := map[string]bool{}
	for _, c := range p.branch.Changes {
		if dir, _, ok := owner(c.Path); ok {
			changed[dir] = true
		}
	}
	inP := map[string]bool{}
	for _, dir := range slices.Sorted(maps.Keys(changed)) {
		importPath, ok := listed[dir]
		if !ok {
			continue
		}
		hadTests, err := p.hadTests(dir)
		if err != nil {
			return nil, err
		}
		if hadTests {
			inP[dir] = true
			p.pkgs = append(p.pkgs, pkg{dir: dir, importPath: importPath})
		}
	}
	for _, c := range p.branch.Changes {
		dir, testdata, ok := owner(c.Path)
		if !ok {
			continue
		}
		if testdata && !inP[dir] {
			p.warnings = append(p.warnings, fmt.Sprintf("ratchet: %s changed, but no compared package owns it, so tests in other packages that read it are compared only when their own tests or testdata changed", c.Path))
		}
		if inP[dir] || testdata {
			p.restore = append(p.restore, c)
		}
	}
	return p, nil
}

// checkWorkspace refuses a workspace file the copy wouldn't take along:
// one outside the toplevel, or one named by GOWORK, which would make the
// copy's go commands load the working tree's packages.
func (p *plan) checkWorkspace(dir string) error {
	out, err := goCmd(dir, "env", "GOWORK")
	if err != nil {
		return err
	}
	work := strings.TrimSpace(string(out))
	if work == "" || work == "off" {
		return nil
	}
	if env := os.Getenv("GOWORK"); env != "" && env != "off" {
		return fmt.Errorf("ratchet: GOWORK names %s, which the base copy's go commands would read instead of its own; unset it or set GOWORK=off", work)
	}
	rel, err := filepath.Rel(p.branch.Root, resolve(work))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("ratchet: the workspace file %s is outside the git toplevel %s, so the base copy can't take it along; set GOWORK=off", work, p.branch.Root)
	}
	p.workspace = []string{filepath.ToSlash(rel), filepath.ToSlash(rel) + ".sum"}
	return nil
}

// owner is the directory of the package a test file or testdata path
// belongs to, and whether the path is testdata.
func owner(rel string) (dir string, testdata, ok bool) {
	parts := strings.Split(rel, "/")
	for i, part := range parts[:len(parts)-1] {
		if part == "testdata" {
			if i == 0 {
				return ".", true, true
			}
			return path.Join(parts[:i]...), true, true
		}
	}
	if strings.HasSuffix(rel, "_test.go") {
		return path.Dir(rel), false, true
	}
	return "", false, false
}

func (p *plan) hadTests(dir string) (bool, error) {
	names, err := p.branch.BaseNames(dir)
	if err != nil {
		return false, err
	}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			return true, nil
		}
	}
	return false, nil
}

// copyDir holds the module's base copy and its lock.
func (p *plan) copyDir(cacheDir string) string {
	sum := sha256.Sum256([]byte(p.moduleDir))
	return filepath.Join(cacheDir, "chimera", hex.EncodeToString(sum[:8]))
}

// lock takes the exclusive lock on a copy directory, waiting for another
// run on the same module to finish with the copy, so neither resyncs it
// while the other checks or runs it.
func lock(ctx context.Context, dir string, log io.Writer) (func(), error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create %s: %w", dir, err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open the base copy's lock: %w", err)
	}
	waiting := false
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			f.Close()
			return nil, fmt.Errorf("lock the base copy: %w", err)
		}
		if !waiting {
			waiting = true
			fmt.Fprintf(log, "chimera: ratchet: waiting for another run on this module to finish with %s\n", dir)
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// prune removes base copies whose module directory no longer exists, or
// that don't say which module they copy. A copy another run holds the lock
// on is left alone, and so is the rest of its directory (the last-run
// cache).
func prune(cacheDir string, log io.Writer) {
	dirs, _ := filepath.Glob(filepath.Join(cacheDir, "chimera", "*"))
	for _, dir := range dirs {
		if _, err := os.Stat(filepath.Join(dir, "base")); err != nil {
			continue
		}
		if module, err := os.ReadFile(filepath.Join(dir, "module")); err == nil {
			if _, err := os.Stat(string(module)); !errors.Is(err, os.ErrNotExist) {
				continue
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		unlock, err := lock(ctx, dir, io.Discard)
		if err != nil {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, "base")); err != nil {
			fmt.Fprintf(log, "chimera: warning: ratchet: could not remove the stale copy %s: %v\n", dir, err)
		}
		_ = os.Remove(filepath.Join(dir, "module"))
		unlock()
	}
}

// copyBase syncs a copy of the toplevel, at a path that stays the same
// across runs so the build cache stays warm, and gives the changed test
// files and testdata their base state. It returns the copy's root.
func (p *plan) copyBase(cacheDir string) (string, error) {
	root := filepath.Join(p.copyDir(cacheDir), "base")
	if err := writeFile(filepath.Join(p.copyDir(cacheDir), "module"), []byte(p.moduleDir), 0o644); err != nil {
		return "", err
	}
	files, err := p.branch.Files()
	if err != nil {
		return "", err
	}
	files = append(files, p.workspace...)
	if err := syncTree(p.branch.Root, root, files); err != nil {
		return "", err
	}
	for _, c := range p.restore {
		dst := filepath.Join(root, filepath.FromSlash(c.Path))
		if c.Added {
			if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
				return "", fmt.Errorf("remove %s from the base copy: %w", c.Path, err)
			}
			continue
		}
		f, err := p.branch.BaseFile(c.Path)
		if err != nil {
			return "", err
		}
		if err := writeFile(dst, f.Data, f.Mode); err != nil {
			return "", err
		}
	}
	return root, nil
}

// checkCopy makes sure the copy is what the ratchet meant to build: every
// restored path as the merge base has it, unless the restore loop gave it
// back, and every package's non-test code as the working tree has it. A
// copy that silently differs would report nothing WEAKENED and pass.
func (p *plan) checkCopy(root string) error {
	for _, c := range p.restore {
		if p.returned[c.Path] {
			continue
		}
		got, exists, err := readEntry(filepath.Join(root, filepath.FromSlash(c.Path)))
		if err != nil {
			return err
		}
		if c.Added {
			if exists {
				return fmt.Errorf("ratchet: the base copy has %s, which the merge base doesn't", c.Path)
			}
			continue
		}
		want, err := p.branch.BaseFile(c.Path)
		if err != nil {
			return err
		}
		if !exists || !bytes.Equal(got, want.Data) {
			return fmt.Errorf("ratchet: the base copy's %s differs from the merge base's", c.Path)
		}
	}
	for _, pk := range p.pkgs {
		names := map[string]bool{}
		for _, dir := range []string{root, p.branch.Root} {
			entries, err := os.ReadDir(filepath.Join(dir, filepath.FromSlash(pk.dir)))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("list %s: %w", pk.dir, err)
			}
			for _, e := range entries {
				if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") && !strings.HasSuffix(e.Name(), "_test.go") {
					names[e.Name()] = true
				}
			}
		}
		for name := range names {
			rel := path.Join(pk.dir, name)
			got, inCopy, err := readEntry(filepath.Join(root, filepath.FromSlash(rel)))
			if err != nil {
				return err
			}
			want, inTree, err := readEntry(filepath.Join(p.branch.Root, filepath.FromSlash(rel)))
			if err != nil {
				return err
			}
			if inCopy != inTree || !bytes.Equal(got, want) {
				return fmt.Errorf("ratchet: the base copy's %s differs from the working tree's", rel)
			}
		}
	}
	return nil
}

// checkTests makes sure the base run listed every test the compared base
// test files declare, less those it left out for failing.
func (p *plan) checkTests(root, tags string, base *engine.Report) error {
	ctxt := build.Default
	ctxt.BuildTags = strings.FieldsFunc(tags, func(r rune) bool { return r == ',' || r == ' ' })
	for _, pk := range p.pkgs {
		listed, ok := base.Tests[pk.importPath]
		if !ok {
			continue
		}
		for _, c := range p.restore {
			if c.Added || p.returned[c.Path] || path.Dir(c.Path) != pk.dir || !strings.HasSuffix(c.Path, "_test.go") {
				continue
			}
			dir := filepath.Join(root, filepath.FromSlash(pk.dir))
			match, err := ctxt.MatchFile(dir, path.Base(c.Path))
			if err != nil {
				return fmt.Errorf("read the build constraints of %s: %w", c.Path, err)
			}
			if !match {
				continue
			}
			declared, err := declaredTests(filepath.Join(root, filepath.FromSlash(c.Path)))
			if err != nil {
				return err
			}
			for _, test := range declared {
				if !slices.Contains(listed, test) && !slices.Contains(base.LeftOut[pk.importPath], test) {
					return fmt.Errorf("ratchet: the base's %s declares %s, but the base run's test binary doesn't list it", c.Path, test)
				}
			}
		}
	}
	return nil
}

// declaredTests are the tests and fuzz targets a test file declares.
// Examples are left out, since only those with output comments run.
func declaredTests(file string) ([]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", file, err)
	}
	var names []string
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name == "TestMain" {
			continue
		}
		for _, prefix := range []string{"Test", "Fuzz"} {
			rest, ok := strings.CutPrefix(fn.Name.Name, prefix)
			if !ok {
				continue
			}
			if r, _ := utf8.DecodeRuneInString(rest); rest == "" || !unicode.IsLower(r) {
				names = append(names, fn.Name.Name)
			}
		}
	}
	return names, nil
}

// readEntry reads a file, or a symlink's target, and reports whether it
// exists.
func readEntry(path string) ([]byte, bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		if err != nil {
			return nil, false, fmt.Errorf("read the symlink %s: %w", path, err)
		}
		return []byte(target), true, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", path, err)
	}
	return data, true, nil
}

// maxRestoreRounds bounds how often a package's build is retried after
// giving files their branch versions back.
const maxRestoreRounds = 5

var compileError = regexp.MustCompile(`(?m)^(\S[^:\n]*\.go):\d+:\d+: `)

// compileBase builds each package's tests in the copy, and gives restored
// files the build names their branch versions back until it compiles. It
// returns the package directories that compile; summary lists the rest.
func (p *plan) compileBase(ctx context.Context, root, tags string) (map[string]bool, error) {
	restored := map[string]bool{}
	for _, c := range p.restore {
		restored[c.Path] = true
	}
	p.returned = map[string]bool{}
	compiled := map[string]bool{}
	for _, pk := range p.pkgs {
		dir := filepath.Join(root, filepath.FromSlash(pk.dir))
		for range maxRestoreRounds {
			// -e reports every error rather than the first ten, so one
			// round finds every file that doesn't compile.
			args := []string{"test", "-c", "-o", os.DevNull, "-vet=off", "-gcflags=-e"}
			if tags != "" {
				args = append(args, "-tags", tags)
			}
			cmd := exec.CommandContext(ctx, "go", append(args, ".")...)
			cmd.Dir = dir
			if len(p.goEnv) > 0 {
				cmd.Env = append(os.Environ(), p.goEnv...)
			}
			out, err := cmd.CombinedOutput()
			if err == nil {
				compiled[pk.dir] = true
				break
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			var named []string
			for _, m := range compileError.FindAllStringSubmatch(string(out), -1) {
				rel, err := filepath.Rel(root, filepath.Join(dir, m[1]))
				rel = filepath.ToSlash(rel)
				if err == nil && restored[rel] && !p.returned[rel] && !slices.Contains(named, rel) {
					named = append(named, rel)
				}
			}
			if len(named) == 0 {
				break
			}
			// A given-back file may need helpers the branch moved into
			// test files it added, so those come back with it.
			for _, c := range p.restore {
				if c.Added && !p.returned[c.Path] && strings.HasSuffix(c.Path, "_test.go") && slices.ContainsFunc(named, func(rel string) bool { return path.Dir(rel) == path.Dir(c.Path) }) {
					named = append(named, c.Path)
				}
			}
			for _, rel := range named {
				if err := p.giveBack(root, rel); err != nil {
					return nil, err
				}
			}
		}
	}
	return compiled, nil
}

// added reports whether the branch added the restored path.
func (p *plan) added(rel string) bool {
	return slices.ContainsFunc(p.restore, func(c diff.Change) bool { return c.Path == rel && c.Added })
}

// giveBack puts the branch's version of a restored file in the copy, or
// deletes it when the branch has none.
func (p *plan) giveBack(root, rel string) error {
	p.returned[rel] = true
	dst := filepath.Join(root, filepath.FromSlash(rel))
	copied, err := copyEntry(filepath.Join(p.branch.Root, filepath.FromSlash(rel)), dst)
	if err != nil || copied {
		return err
	}
	if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove %s from the base copy: %w", rel, err)
	}
	return nil
}

// syncTree makes dst hold exactly the files of src listed, leaving files
// that already match alone.
func syncTree(src, dst string, files []string) error {
	keep := map[string]bool{}
	for _, rel := range files {
		rel = filepath.FromSlash(rel)
		copied, err := copyEntry(filepath.Join(src, rel), filepath.Join(dst, rel))
		if err != nil {
			return err
		}
		keep[rel] = copied
	}
	return filepath.WalkDir(dst, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dst, path)
		if err != nil {
			return err
		}
		if !keep[rel] {
			if err := os.Remove(path); err != nil {
				return fmt.Errorf("remove %s from the base copy: %w", rel, err)
			}
		}
		return nil
	})
}

// copyEntry copies a file or symlink, and reports false without copying
// when from is missing or a directory.
func copyEntry(from, to string) (bool, error) {
	info, err := os.Lstat(from)
	if errors.Is(err, os.ErrNotExist) || (err == nil && info.IsDir()) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", from, err)
	}
	data, _, err := readEntry(from)
	if err != nil {
		return false, err
	}
	mode := info.Mode().Perm()
	if info.Mode()&os.ModeSymlink != 0 {
		mode = os.ModeSymlink
	}
	return true, writeFile(to, data, mode)
}

// writeFile writes a file or symlink unless it already holds data.
func writeFile(path string, data []byte, mode os.FileMode) error {
	if info, err := os.Lstat(path); err == nil {
		same := info.Mode().Type() == mode.Type()
		if same && mode&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			same = err == nil && target == string(data)
		} else if same && !info.IsDir() && info.Mode().Perm() == mode.Perm() {
			current, err := os.ReadFile(path)
			same = err == nil && bytes.Equal(current, data)
		} else {
			same = false
		}
		if same {
			return nil
		}
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("replace %s: %w", path, err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create the directory of %s: %w", path, err)
	}
	if mode&os.ModeSymlink != 0 {
		if err := os.Symlink(string(data), path); err != nil {
			return fmt.Errorf("create the symlink %s: %w", path, err)
		}
		return nil
	}
	if err := os.WriteFile(path, data, mode.Perm()); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

func goCmd(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func resolve(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}
