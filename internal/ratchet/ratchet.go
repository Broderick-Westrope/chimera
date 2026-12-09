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
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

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
	plan, err := newPlan(cfg)
	if err != nil {
		return nil, err
	}
	summary := &engine.Ratchet{}
	killed := map[string]*mutation.Mutant{}
	if len(plan.pkgs) > 0 {
		root, err := plan.copyBase(cacheDir)
		if err != nil {
			return nil, err
		}
		baseCfg := cfg
		baseCfg.Dir = filepath.Join(root, plan.moduleRel)
		baseCfg.Diff = ""
		baseCfg.Include = nil
		baseCfg.Patterns = nil
		for _, p := range plan.pkgs {
			baseCfg.Patterns = append(baseCfg.Patterns, p.importPath)
			summary.Packages = append(summary.Packages, p.importPath)
		}
		baseCfg.SkipFailingTests = true
		baseCfg.NoCache = true
		baseCfg.Verify = 0
		baseCfg.Overhead = false
		fmt.Fprintf(log, "chimera: ratchet: running the base's tests of %d packages in %s\n", len(plan.pkgs), root)
		base, err := engine.Run(ctx, baseCfg)
		if err != nil {
			return nil, fmt.Errorf("run the base's tests: %w", err)
		}
		for _, importPath := range slices.Sorted(maps.Keys(base.LeftOut)) {
			for _, test := range base.LeftOut[importPath] {
				summary.TestsDropped = append(summary.TestsDropped, importPath+" "+test)
				fmt.Fprintf(log, "chimera: warning: ratchet: the base's %s in %s fails against the branch's code, so it wasn't compared\n", test, importPath)
			}
		}
		for _, m := range base.Mutants {
			if m.Status.Detected() {
				killed[m.StableID] = m
			}
		}
	}
	summary.BaseTime = time.Since(start)

	cfg.Include = map[string]bool{}
	for id := range killed {
		cfg.Include[id] = true
	}
	rep, err := engine.Run(ctx, cfg)
	if err != nil {
		return nil, err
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
	restore []diff.Change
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
	p.branch, err = diff.Compare(firstNonEmpty(cfg.Dir, "."), cfg.Diff)
	if err != nil {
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
		if dir, ok := owner(c.Path); ok {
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
		if dir, ok := owner(c.Path); ok && inP[dir] {
			p.restore = append(p.restore, c)
		}
	}
	return p, nil
}

// owner is the directory of the package a test file or testdata path
// belongs to.
func owner(rel string) (string, bool) {
	parts := strings.Split(rel, "/")
	for i, part := range parts[:len(parts)-1] {
		if part == "testdata" {
			if i == 0 {
				return ".", true
			}
			return path.Join(parts[:i]...), true
		}
	}
	if strings.HasSuffix(rel, "_test.go") {
		return path.Dir(rel), true
	}
	return "", false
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

// copyBase syncs a copy of the toplevel, at a path that stays the same
// across runs so the build cache stays warm, and gives the changed test
// files and testdata their base state. It returns the copy's root.
func (p *plan) copyBase(cacheDir string) (string, error) {
	sum := sha256.Sum256([]byte(p.moduleDir))
	root := filepath.Join(cacheDir, "chimera", hex.EncodeToString(sum[:8]), "base")
	files, err := p.branch.Files()
	if err != nil {
		return "", err
	}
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

// syncTree makes dst hold exactly the files of src listed, leaving files
// that already match alone.
func syncTree(src, dst string, files []string) error {
	keep := map[string]bool{}
	for _, rel := range files {
		from := filepath.Join(src, filepath.FromSlash(rel))
		info, err := os.Lstat(from)
		if err != nil || info.IsDir() {
			continue
		}
		keep[filepath.FromSlash(rel)] = true
		to := filepath.Join(dst, filepath.FromSlash(rel))
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(from)
			if err != nil {
				return fmt.Errorf("read the symlink %s: %w", rel, err)
			}
			if err := writeFile(to, []byte(target), os.ModeSymlink); err != nil {
				return err
			}
			continue
		}
		data, err := os.ReadFile(from)
		if err != nil {
			return fmt.Errorf("read %s: %w", rel, err)
		}
		if err := writeFile(to, data, info.Mode().Perm()); err != nil {
			return err
		}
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

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
