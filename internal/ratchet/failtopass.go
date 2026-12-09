package ratchet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Broderick-Westrope/chimera/internal/diff"
	"github.com/Broderick-Westrope/chimera/internal/engine"
	"github.com/Broderick-Westrope/chimera/internal/gotest"
)

// FailToPass checks that the branch's tests fail on the code from before
// the change. In the module's copy under cacheDir it gives every non-test
// file the branch changed its merge base version, runs the tests of the
// packages in cfg.Patterns whose code or tests changed, and runs those that
// fail again on the branch's code. rep is the branch's run, whose traced
// durations set the old run's timeouts; the outcome goes in rep.FailToPass.
func FailToPass(ctx context.Context, cfg engine.Config, cacheDir string, rep *engine.Report) error {
	if cfg.Diff == "" {
		return errors.New("the fail-to-pass check needs --diff to know the base")
	}
	if cfg.Mutant != "" {
		return errors.New("the fail-to-pass check can't be combined with --mutant")
	}
	log := cfg.Log
	if log == nil {
		log = io.Discard
	}
	start := time.Now()
	prune(cacheDir, log)
	tmp, err := os.MkdirTemp("", "chimera-fail-to-pass-")
	if err != nil {
		return fmt.Errorf("create temporary directory: %w", err)
	}
	defer os.RemoveAll(tmp)
	var goEnv []string
	if cfg.CacheProg != "" {
		// When this fails, the engine's run has warned that builds will add
		// to the user's cache, which covers these builds too.
		goEnv, _ = engine.CacheEnv(cfg.CacheProg, filepath.Join(tmp, "gocache"))
	}
	fp, err := newFailPlan(cfg, goEnv)
	if err != nil {
		return err
	}
	out := &engine.FailToPass{Changed: fp.changed, NotChecked: fp.notChecked}
	if len(fp.changed) > 0 {
		if err := fp.check(ctx, cfg, cacheDir, tmp, rep, log); err != nil {
			return err
		}
		out.Untested = true
		for _, pk := range fp.pkgs {
			out.Packages = append(out.Packages, pk.result)
			if len(pk.result.RegressionTests) > 0 || pk.result.TestedByCompilation {
				out.Untested = false
			}
		}
	}
	out.Time = time.Since(start)
	rep.FailToPass = out
	return nil
}

// failPlan is what a fail-to-pass check undoes and runs.
type failPlan struct {
	*plan
	pkgs []*failPkg
	// changed and notChecked are relative to the module.
	changed    []string
	notChecked []string
	// tests are the changed test files and testdata, relative to the
	// toplevel, which the copy keeps as the working tree has them.
	tests []string
}

type failPkg struct {
	pkg
	hasTests bool
	bin      string
	// dropped are test files, relative to the toplevel, left out of the
	// old build because they need the branch's code.
	dropped []string
	failed  []string
	result  engine.FailToPassPackage
}

// listedPkg is the part of go list's output the check reads.
type listedPkg struct {
	Dir        string
	ImportPath string
	Module     *struct{ Dir string }
	// The files besides Go files that go into the package's build.
	EmbedFiles, CFiles, CXXFiles, HFiles, MFiles, FFiles, SFiles []string
	SwigFiles, SwigCXXFiles, SysoFiles                           []string
	TestGoFiles, XTestGoFiles                                    []string
}

func newFailPlan(cfg engine.Config, goEnv []string) (*failPlan, error) {
	fp := &failPlan{plan: &plan{goEnv: goEnv}}
	patterns := cfg.Patterns
	if len(patterns) == 0 {
		patterns = []string{"./..."}
	}
	args := []string{"list", "-json=Dir,ImportPath,Module,EmbedFiles,CFiles,CXXFiles,HFiles,MFiles,FFiles,SFiles,SwigFiles,SwigCXXFiles,SysoFiles,TestGoFiles,XTestGoFiles"}
	if cfg.Tags != "" {
		args = append(args, "-tags", cfg.Tags)
	}
	out, err := fp.goCmd(cfg.Dir, append(args, patterns...)...)
	if err != nil {
		return nil, err
	}
	fp.branch, err = diff.Compare(cfg.Dir, cfg.Diff)
	if err != nil {
		return nil, err
	}
	listed := map[string]*listedPkg{}
	dec := json.NewDecoder(strings.NewReader(string(out)))
	for {
		var lp listedPkg
		if err := dec.Decode(&lp); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("read go list: %w", err)
		}
		if fp.moduleDir == "" && lp.Module != nil && lp.Module.Dir != "" {
			fp.moduleDir = resolve(lp.Module.Dir)
		}
		rel, err := filepath.Rel(fp.branch.Root, resolve(lp.Dir))
		if err != nil {
			continue
		}
		listed[filepath.ToSlash(rel)] = &lp
	}
	if fp.moduleDir == "" {
		return nil, errors.New("the packages are not in a Go module")
	}
	moduleRel, err := filepath.Rel(fp.branch.Root, fp.moduleDir)
	if err != nil {
		return nil, fmt.Errorf("find the module in the git toplevel: %w", err)
	}
	fp.moduleRel = moduleRel

	run := map[string]struct{}{}
	for _, c := range fp.branch.Changes {
		modRel, inModule := fp.inModule(c.Path)
		if !inModule || keptFromBranch(modRel) {
			continue
		}
		if dir, _, ok := owner(c.Path); ok {
			fp.tests = append(fp.tests, c.Path)
			if _, ok := listed[dir]; ok {
				run[dir] = struct{}{}
			}
			continue
		}
		fp.restore = append(fp.restore, c)
		dir := path.Dir(c.Path)
		if _, ok := listed[dir]; !ok || !strings.HasSuffix(c.Path, ".go") {
			continue
		}
		run[dir] = struct{}{}
		fp.changed = append(fp.changed, modRel)
	}
	for _, dir := range slices.Sorted(maps.Keys(run)) {
		lp := listed[dir]
		fp.pkgs = append(fp.pkgs, &failPkg{
			pkg:      pkg{dir: dir, importPath: lp.ImportPath},
			hasTests: len(lp.TestGoFiles)+len(lp.XTestGoFiles) > 0,
			result:   engine.FailToPassPackage{ImportPath: lp.ImportPath},
		})
	}
	slices.Sort(fp.changed)
	if len(fp.changed) > 0 {
		if err := fp.checkWorkspace(cfg.Dir); err != nil {
			return nil, err
		}
		if err := fp.checkReplaces(); err != nil {
			return nil, err
		}
	}
	return fp, nil
}

// inModule is rel, a path relative to the toplevel, relative to the module
// instead, and whether it's in the module.
func (fp *failPlan) inModule(rel string) (string, bool) {
	prefix := filepath.ToSlash(fp.moduleRel)
	if prefix == "." {
		return rel, true
	}
	modRel, ok := strings.CutPrefix(rel, prefix+"/")
	return modRel, ok
}

// keptFromBranch reports whether the copy keeps the branch's version of a
// non-test path, relative to the module, since the branch's tests may need
// the dependencies it names.
func keptFromBranch(modRel string) bool {
	switch path.Base(modRel) {
	case "go.mod", "go.sum", "go.work", "go.work.sum":
		return true
	}
	return modRel == "vendor" || strings.HasPrefix(modRel, "vendor/")
}

// check runs the plan's packages' tests on the old code and those that
// fail there on the branch's, holding the copy's lock throughout.
func (fp *failPlan) check(ctx context.Context, cfg engine.Config, cacheDir, tmp string, rep *engine.Report, log io.Writer) error {
	unlock, err := lock(ctx, fp.copyDir(cacheDir), log)
	if err != nil {
		return err
	}
	defer unlock()
	root, err := fp.syncCopy(cacheDir)
	if err != nil {
		return err
	}
	if err := fp.restoreBase(root); err != nil {
		return err
	}
	fmt.Fprintf(log, "chimera: fail-to-pass: running the branch's tests of %d packages on the old code in %s\n", len(fp.pkgs), root)
	for i, pk := range fp.pkgs {
		if !pk.hasTests {
			pk.result.NoTests = true
			continue
		}
		pk.bin = filepath.Join(tmp, fmt.Sprintf("pkg%d.test", i))
		if err := fp.buildOld(ctx, root, pk, cfg.Tags); err != nil {
			return err
		}
	}
	budget := func(pk *failPkg) time.Duration {
		coefficient := cfg.TimeoutCoefficient
		if coefficient <= 0 {
			coefficient = 5
		}
		return time.Duration(coefficient*float64(rep.SuiteTime[pk.importPath])) + runAllowance
	}
	for _, pk := range fp.pkgs {
		if pk.bin == "" {
			continue
		}
		dir := filepath.Join(root, filepath.FromSlash(pk.dir))
		tests, err := gotest.ListTests(ctx, pk.bin, dir)
		if err != nil {
			return err
		}
		pk.failed, pk.result.TimedOut = fp.runTests(ctx, pk.bin, dir, tests, budget(pk))
	}

	if _, err := fp.syncCopy(cacheDir); err != nil {
		return err
	}
	for _, pk := range fp.pkgs {
		if len(pk.failed) == 0 {
			continue
		}
		dir := filepath.Join(root, filepath.FromSlash(pk.dir))
		if out, err := fp.buildTests(ctx, dir, pk.bin, cfg.Tags); err != nil {
			return fmt.Errorf("fail-to-pass: the branch's tests of %s don't build in the copy, so the copy is broken:\n%s", pk.importPath, out)
		}
		stillFailing, _ := fp.runTests(ctx, pk.bin, dir, pk.failed, budget(pk))
		for _, test := range pk.failed {
			if slices.Contains(stillFailing, test) {
				pk.result.FailingForOtherReasons = append(pk.result.FailingForOtherReasons, test)
			} else {
				pk.result.RegressionTests = append(pk.result.RegressionTests, test)
			}
		}
	}
	return nil
}

// runAllowance is added to every run's timeout, so a suite traced at a few
// milliseconds isn't cut off by a slow start.
var runAllowance = 30 * time.Second

// buildOld builds a package's tests on the old code.
func (fp *failPlan) buildOld(ctx context.Context, root string, pk *failPkg, tags string) error {
	dir := filepath.Join(root, filepath.FromSlash(pk.dir))
	out, err := fp.buildTests(ctx, dir, pk.bin, tags)
	if err != nil {
		return fmt.Errorf("fail-to-pass: building the tests of %s on the old code failed:\n%s", pk.importPath, out)
	}
	if _, err := os.Stat(pk.bin); err != nil {
		pk.bin = ""
		pk.result.NoTests = true
	}
	return nil
}

// buildTests builds the tests of the package in dir to bin, and returns
// the go command's output.
func (fp *failPlan) buildTests(ctx context.Context, dir, bin, tags string) ([]byte, error) {
	_ = os.Remove(bin)
	// -e reports every error rather than the first ten, so one round finds
	// every test file that needs the branch's code.
	args := []string{"test", "-c", "-o", bin, "-vet=off", "-gcflags=-e"}
	if tags != "" {
		args = append(args, "-tags", tags)
	}
	cmd := exec.CommandContext(ctx, "go", append(args, ".")...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), fp.goEnv...)
	out, err := cmd.CombinedOutput()
	if err != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return out, err
}

var (
	topFail      = regexp.MustCompile(`(?m)^--- FAIL: (\S+) \(`)
	runningTests = regexp.MustCompile(`(?m)^\t([^\s/]+)\S* \(`)
)

// runTests runs the named tests with the binary and returns those that
// failed, and of those the ones that timed out. A run that ends early
// leaves the tests after the failing one unknown, so they run again; one
// that fails without naming a test counts every test it ran as failed.
func (fp *failPlan) runTests(ctx context.Context, bin, dir string, tests []string, budget time.Duration) (failed, timedOut []string) {
	remaining := slices.Clone(tests)
	for len(remaining) > 0 && ctx.Err() == nil {
		res := gotest.Exec(ctx, dir, budget+10*time.Second, fp.goEnv, bin,
			"-test.run="+gotest.RunPattern(remaining), "-test.count=1", "-test.paniconexit0",
			"-test.timeout="+budget.String())
		if res.Passed {
			break
		}
		var named []string
		for _, m := range topFail.FindAllStringSubmatch(res.Output, -1) {
			if slices.Contains(remaining, m[1]) && !slices.Contains(named, m[1]) {
				named = append(named, m[1])
			}
		}
		if _, running, ok := strings.Cut(res.Output, "running tests:\n"); ok {
			for _, m := range runningTests.FindAllStringSubmatch(running, -1) {
				if slices.Contains(remaining, m[1]) && !slices.Contains(timedOut, m[1]) {
					timedOut = append(timedOut, m[1])
					if !slices.Contains(named, m[1]) {
						named = append(named, m[1])
					}
				}
			}
		}
		if len(named) == 0 {
			return append(failed, remaining...), timedOut
		}
		failed = append(failed, named...)
		lines := strings.Split(strings.TrimRight(res.Output, "\n"), "\n")
		if !res.TimedOut && lines[len(lines)-1] == "FAIL" {
			break
		}
		remaining = slices.DeleteFunc(remaining, func(t string) bool { return slices.Contains(named, t) })
	}
	return failed, timedOut
}
