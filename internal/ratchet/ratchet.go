// Package ratchet checks a branch's tests against its merge base in a copy
// of the module: every mutant the base's tests kill must still be killed by
// the branch's, and with the fail-to-pass check some branch test must fail
// on the base's code.
package ratchet

import (
	"bytes"
	"context"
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
	prune(cacheDir, log)
	var goEnv []string
	if cfg.CacheProg != "" {
		tmp, err := os.MkdirTemp("", "chimera-ratchet-")
		if err != nil {
			return nil, fmt.Errorf("create temporary directory: %w", err)
		}
		defer os.RemoveAll(tmp)
		// When this fails, the engine's runs warn that builds will add to
		// the user's cache, which covers the ratchet's own builds too.
		goEnv, _ = engine.CacheEnv(cfg.CacheProg, tmp)
	}
	plan, err := newPlan(cfg, goEnv)
	if err != nil {
		return nil, fmt.Errorf("ratchet: %w", err)
	}
	summary := &engine.Ratchet{}
	killed := map[string]*mutation.Mutant{}
	if len(plan.pkgs) > 0 {
		summary, killed, err = plan.compareBase(ctx, cfg, cacheDir, log)
		if err != nil {
			return nil, fmt.Errorf("ratchet: %w", err)
		}
	}
	summary.BaseTime = time.Since(start)

	cfg.IncludeIDs = map[string]struct{}{}
	cfg.ConfirmedBy = map[string]string{}
	for id, m := range killed {
		cfg.IncludeIDs[id] = struct{}{}
		cfg.ConfirmedBy[id] = m.KilledBy
	}
	rep, err := engine.Run(ctx, cfg)
	if err != nil {
		return nil, err
	}
	judged := map[string]struct{}{}
	for _, m := range rep.Mutants {
		judged[m.StableID] = struct{}{}
	}
	for _, id := range slices.Sorted(maps.Keys(killed)) {
		if _, ok := judged[id]; !ok {
			return nil, fmt.Errorf("ratchet: the base's tests killed %s, but the branch run has no such mutant, so the copy's code differs from the working tree's", id)
		}
	}
	changed, err := plan.changedFileTests()
	if err != nil {
		return nil, err
	}
	kept := rep.Mutants[:0]
	for _, m := range rep.Mutants {
		b := killed[m.StableID]
		if b != nil && (m.Status == mutation.Lived || m.Status == mutation.NotCovered) {
			m.Status = mutation.Weakened
			m.KilledOnBaseBy = b.KilledBy
			_, inChangedFile := changed[m.Site.File.Pkg.Path][b.KilledBy]
			m.KillerFileUnchanged = !inChangedFile
		}
		// The base's kills that still hold are only there to be checked;
		// a --diff report never had them.
		if !m.IncludedOnly || m.Status != mutation.Killed {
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

// compareBase runs the base's tests against the branch's code in the base
// copy, holding the copy's lock throughout, and returns what it compared
// and the mutants the base's tests killed, by stable ID.
func (p *plan) compareBase(ctx context.Context, cfg engine.Config, cacheDir string, log io.Writer) (*engine.Ratchet, map[string]*mutation.Mutant, error) {
	unlock, err := lock(ctx, p.copyDir(cacheDir), log)
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	root, err := p.copyBase(cacheDir)
	if err != nil {
		return nil, nil, err
	}
	compiled, err := p.compileBase(ctx, root, cfg.Tags)
	if err != nil {
		return nil, nil, err
	}
	if err := p.checkCopy(root); err != nil {
		return nil, nil, err
	}
	summary := &engine.Ratchet{}
	for _, rel := range slices.Sorted(maps.Keys(p.returned)) {
		if p.added(rel) {
			continue
		}
		moduleRel, err := filepath.Rel(p.moduleDir, filepath.Join(p.branch.Root, filepath.FromSlash(rel)))
		if err != nil {
			return nil, nil, err
		}
		summary.FilesNotCompared = append(summary.FilesNotCompared, filepath.ToSlash(moduleRel))
		p.warnings = append(p.warnings, fmt.Sprintf("ratchet: the base's %s doesn't compile against the branch's code, so its tests weren't compared", filepath.ToSlash(moduleRel)))
	}
	for _, pk := range p.pkgs {
		if _, ok := compiled[pk.dir]; ok {
			summary.Packages = append(summary.Packages, pk.importPath)
		} else {
			summary.PackagesNotCompared = append(summary.PackagesNotCompared, pk.importPath)
			p.warnings = append(p.warnings, fmt.Sprintf("ratchet: the base's tests of %s don't compile against the branch's code, so none were compared", pk.importPath))
		}
	}
	killed := map[string]*mutation.Mutant{}
	if len(summary.Packages) == 0 {
		return summary, killed, nil
	}
	baseCfg := cfg
	baseCfg.Dir = filepath.Join(root, p.moduleRel)
	baseCfg.Diff = ""
	baseCfg.IncludeIDs = nil
	baseCfg.Patterns = summary.Packages
	baseCfg.SkipFailingTests = true
	baseCfg.NoCache = true
	baseCfg.Verify = 0
	baseCfg.Overhead = false
	// A kill by an unchanged test still happens on the branch, whose code
	// is the same, so only the changed tests' kills can be lost.
	baseCfg.JudgeTests, err = p.changedTests()
	if err != nil {
		return nil, nil, err
	}
	fmt.Fprintf(log, "chimera: ratchet: running the base's tests of %d packages in %s\n", len(summary.Packages), baseCfg.Dir)
	base, err := engine.Run(ctx, baseCfg)
	if err != nil {
		return nil, nil, fmt.Errorf("run the base's tests: %w", err)
	}
	if err := p.checkTests(root, cfg.Tags, base); err != nil {
		return nil, nil, err
	}
	for _, importPath := range slices.Sorted(maps.Keys(base.LeftOut)) {
		for _, test := range base.LeftOut[importPath] {
			summary.TestsDropped = append(summary.TestsDropped, importPath+" "+test)
			p.warnings = append(p.warnings, fmt.Sprintf("ratchet: the base's %s in %s failed in the base copy, so it wasn't compared: its expectation may have changed, or it may need files the copy doesn't have (.git, gitignored files)", test, importPath))
		}
	}
	var timedOut []string
	var classic []string
	for _, m := range base.Mutants {
		switch {
		case m.Status == mutation.TimedOut:
			// A timeout on a loaded machine is too weak a signal to
			// accuse the branch of losing a kill.
			timedOut = append(timedOut, m.StableID)
		case m.Status == mutation.Killed && m.Engine == mutation.EngineClassic:
			// Judging it again on the branch would rebuild the package and
			// run the whole suite for one mutant.
			classic = append(classic, m.StableID)
		case m.Status == mutation.Killed:
			killed[m.StableID] = m
		}
	}
	if len(timedOut) > 0 {
		p.warnings = append(p.warnings, notCompared(timedOut, "timed out on the base"))
	}
	if len(classic) > 0 {
		p.warnings = append(p.warnings, notCompared(classic, "the base judged with the classic engine"))
	}
	return summary, killed, nil
}

// maxListed caps the stable IDs a warning names.
const maxListed = 10

// notCompared is the warning for base mutants left out of the comparison:
// how many, why, and the first few of their stable IDs.
func notCompared(ids []string, why string) string {
	slices.Sort(ids)
	noun := "mutants"
	pronoun := "them"
	if len(ids) == 1 {
		noun = "mutant"
		pronoun = "it"
	}
	listed := strings.Join(ids[:min(len(ids), maxListed)], ", ")
	if len(ids) > maxListed {
		listed += fmt.Sprintf(" and %d more", len(ids)-maxListed)
	}
	return fmt.Sprintf("ratchet: %d %s %s, so whether the branch still kills %s wasn't compared: %s", len(ids), noun, why, pronoun, listed)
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
	returned map[string]struct{}
	// goEnv is added to the environment of the go commands the ratchet
	// starts itself.
	goEnv []string
}

type pkg struct {
	// dir is relative to the toplevel, with forward slashes.
	dir        string
	importPath string
}

// newPlan works out what the ratchet compares. goEnv is added to the
// environment of every go command the ratchet starts itself.
func newPlan(cfg engine.Config, goEnv []string) (*plan, error) {
	p := &plan{goEnv: goEnv}
	patterns := cfg.Patterns
	if len(patterns) == 0 {
		patterns = []string{"./..."}
	}
	args := []string{"list", "-f", "{{.Dir}}\t{{.ImportPath}}\t{{with .Module}}{{.Dir}}{{end}}"}
	if cfg.Tags != "" {
		args = append(args, "-tags", cfg.Tags)
	}
	out, err := p.goCmd(cfg.Dir, append(args, patterns...)...)
	if err != nil {
		return nil, err
	}
	p.branch, err = diff.Compare(cfg.Dir, cfg.Diff)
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

	changed := map[string]struct{}{}
	for _, c := range p.branch.Changes {
		dir, _, ok := owner(c.Path)
		if ok {
			changed[dir] = struct{}{}
		}
	}
	inP := map[string]struct{}{}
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
			inP[dir] = struct{}{}
			p.pkgs = append(p.pkgs, pkg{dir: dir, importPath: importPath})
		}
	}
	for _, c := range p.branch.Changes {
		dir, testdata, ok := owner(c.Path)
		if !ok {
			continue
		}
		_, compared := inP[dir]
		if testdata && !compared {
			p.warnings = append(p.warnings, fmt.Sprintf("ratchet: %s changed, but no compared package owns it, so tests in other packages that read it are compared only when their own tests or testdata changed", c.Path))
		}
		if compared || testdata {
			p.restore = append(p.restore, c)
		}
	}
	if len(p.pkgs) > 0 {
		if err := p.checkWorkspace(cfg.Dir); err != nil {
			return nil, err
		}
		if err := p.checkReplaces(); err != nil {
			return nil, err
		}
	}
	return p, nil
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

func (p *plan) goCmd(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), p.goEnv...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func resolve(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return path
	}
	return resolved
}
