package ratchet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Broderick-Westrope/chimera/internal/diff"
	"github.com/Broderick-Westrope/chimera/internal/engine"
	"github.com/Broderick-Westrope/chimera/internal/gotest"
)

// FailToPassOptions tunes a fail-to-pass check. Zero durations take the
// defaults.
type FailToPassOptions struct {
	// CacheDir holds the module's copy, shared with the ratchet.
	CacheDir string
	// RunAllowance is added to every test run's timeout, so a suite traced
	// at a few milliseconds isn't cut off by a slow start. It defaults to
	// 30s.
	RunAllowance time.Duration
	// Timeout bounds the whole check. It defaults to 30 minutes.
	Timeout time.Duration
}

// FailToPass checks that the branch's tests fail on the code from before
// the change. In the module's copy it gives every non-test build input the
// branch changed its merge base version, runs the tests of the packages in
// cfg.Patterns whose code or tests changed, and runs those that fail twice
// there again on the branch's code. rep is the branch's run, whose traced
// durations set each run's timeout.
func FailToPass(ctx context.Context, cfg engine.Config, opts FailToPassOptions, rep *engine.Report) (*engine.FailToPass, error) {
	if cfg.Diff == "" {
		return nil, errors.New("the fail-to-pass check needs --diff to know the base")
	}
	if cfg.Mutant != "" {
		return nil, errors.New("the fail-to-pass check can't be combined with --mutant")
	}
	if opts.RunAllowance <= 0 {
		opts.RunAllowance = 30 * time.Second
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 30 * time.Minute
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	out, err := failToPass(ctx, cfg, opts, rep)
	switch {
	case err == nil:
		return out, nil
	case errors.Is(err, context.DeadlineExceeded) && parent.Err() == nil:
		return nil, fmt.Errorf("fail-to-pass: ran past its deadline of %s: %w", opts.Timeout, err)
	default:
		return nil, fmt.Errorf("fail-to-pass: %w", err)
	}
}

func failToPass(ctx context.Context, cfg engine.Config, opts FailToPassOptions, rep *engine.Report) (*engine.FailToPass, error) {
	cacheDir := opts.CacheDir
	log := cfg.Log
	if log == nil {
		log = io.Discard
	}
	start := time.Now()
	prune(cacheDir, log)
	tmp, err := os.MkdirTemp("", "chimera-fail-to-pass-")
	if err != nil {
		return nil, fmt.Errorf("create temporary directory: %w", err)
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
		return nil, err
	}
	out := &engine.FailToPass{Changed: fp.changed, NotChecked: fp.notChecked, Unmapped: fp.unmapped}
	if len(fp.changed) > 0 {
		if err := fp.check(ctx, cfg, opts, tmp, rep, log); err != nil {
			return nil, err
		}
		out.BaseModules = fp.baseModules
		out.Untested = true
		for _, pk := range fp.testPkgs {
			out.Packages = append(out.Packages, pk.result)
			if len(pk.result.RegressionTests) > 0 || pk.result.TestedByCompilation {
				out.Untested = false
			}
		}
	}
	out.KeptFromBranch = fp.kept
	out.Time = time.Since(start)
	return out, nil
}

// failPlan is what a fail-to-pass check undoes and runs.
type failPlan struct {
	*plan
	log io.Writer
	// testPkgs are the packages whose tests run.
	testPkgs []*failPkg
	// changed and notChecked are relative to the module; unmapped and kept
	// to the toplevel.
	changed    []string
	notChecked []string
	unmapped   []string
	kept       []string
	// deps are the changed go.mod, go.sum and vendor/ files of the module,
	// which the copy keeps as the branch has them unless the old code
	// needs a dependency the branch removed.
	deps        []diff.Change
	baseModules bool
	// codeChanged are the directories of packages in the patterns whose
	// build inputs changed.
	codeChanged map[string]struct{}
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
	EmbedPatterns                                                []string
	TestGoFiles, XTestGoFiles                                    []string
}

const listFields = "-json=Dir,ImportPath,Module,EmbedFiles,CFiles,CXXFiles,HFiles,MFiles,FFiles,SFiles,SwigFiles,SwigCXXFiles,SysoFiles,EmbedPatterns,TestGoFiles,XTestGoFiles"

func newFailPlan(cfg engine.Config, goEnv []string) (*failPlan, error) {
	fp := &failPlan{plan: &plan{goEnv: goEnv}, codeChanged: map[string]struct{}{}, log: io.Discard}
	patterns := cfg.Patterns
	if len(patterns) == 0 {
		patterns = []string{"./..."}
	}
	var err error
	fp.branch, err = diff.Compare(cfg.Dir, cfg.Diff)
	if err != nil {
		return nil, err
	}
	inPatterns, err := fp.list(cfg.Dir, cfg.Tags, patterns)
	if err != nil {
		return nil, err
	}
	for _, lp := range inPatterns {
		if lp.Module != nil && lp.Module.Dir != "" {
			fp.moduleDir = resolve(lp.Module.Dir)
			break
		}
	}
	if fp.moduleDir == "" {
		return nil, errors.New("the packages are not in a Go module")
	}
	moduleRel, err := filepath.Rel(fp.branch.Root, fp.moduleDir)
	if err != nil {
		return nil, fmt.Errorf("find the module in the git toplevel: %w", err)
	}
	fp.moduleRel = moduleRel
	// Changed packages outside the patterns still get their old code, and
	// their build inputs are told apart from files nothing builds from.
	inModule, err := fp.list(fp.moduleDir, cfg.Tags, []string{"-e", "./..."})
	if err != nil {
		return nil, err
	}
	maps.Copy(inModule, inPatterns)

	ctxt := buildContext(cfg.Tags)
	run := map[string]struct{}{}
	for _, c := range fp.branch.Changes {
		modRel, ok := fp.inModule(c.Path)
		if !ok || keptFromBranch(modRel) {
			fp.kept = append(fp.kept, c.Path)
			if ok && moduleDependencies(modRel) {
				fp.deps = append(fp.deps, c)
			}
			continue
		}
		dir, _, isTest := owner(c.Path)
		if isTest {
			fp.tests = append(fp.tests, c.Path)
			if _, ok := inPatterns[dir]; ok {
				run[dir] = struct{}{}
			}
			continue
		}
		dir, in, err := fp.buildInput(c, inModule, ctxt)
		if err != nil {
			return nil, err
		}
		if in == inputNone {
			fp.kept = append(fp.kept, c.Path)
			continue
		}
		fp.restore = append(fp.restore, c)
		_, ran := inPatterns[dir]
		switch {
		case in == inputExcluded:
			fp.notChecked = append(fp.notChecked, modRel)
		case ran:
			run[dir] = struct{}{}
			fp.changed = append(fp.changed, modRel)
			fp.codeChanged[dir] = struct{}{}
		default:
			fp.unmapped = append(fp.unmapped, c.Path)
		}
	}
	for _, dir := range slices.Sorted(maps.Keys(run)) {
		lp := inPatterns[dir]
		_, changed := fp.codeChanged[dir]
		fp.testPkgs = append(fp.testPkgs, &failPkg{
			pkg:      pkg{dir: dir, importPath: lp.ImportPath},
			hasTests: len(lp.TestGoFiles)+len(lp.XTestGoFiles) > 0,
			result:   engine.FailToPassPackage{ImportPath: lp.ImportPath, CodeChanged: changed},
		})
	}
	for _, list := range [][]string{fp.changed, fp.notChecked, fp.unmapped, fp.kept} {
		slices.Sort(list)
	}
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

// list runs go list in dir and returns its packages by directory, relative
// to the toplevel.
func (fp *failPlan) list(dir, tags string, args []string) (map[string]*listedPkg, error) {
	cmd := []string{"list", listFields}
	if tags != "" {
		cmd = append(cmd, "-tags", tags)
	}
	out, err := fp.goCmd(dir, append(cmd, args...)...)
	if err != nil {
		return nil, err
	}
	listed := map[string]*listedPkg{}
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var lp listedPkg
		err := dec.Decode(&lp)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read go list: %w", err)
		}
		rel, err := filepath.Rel(fp.branch.Root, resolve(lp.Dir))
		if err != nil {
			continue
		}
		listed[filepath.ToSlash(rel)] = &lp
	}
	return listed, nil
}

type input int

const (
	// inputNone is a file no package builds from, on any platform.
	inputNone input = iota
	inputOfPackage
	// inputExcluded is a Go file this platform doesn't compile.
	inputExcluded
)

// buildExtensions are the files besides Go files that go list names and
// the go command builds from, for files the branch deleted.
var buildExtensions = []string{".c", ".cc", ".cpp", ".cxx", ".h", ".hh", ".hpp", ".hxx", ".m", ".f", ".F", ".for", ".f90", ".s", ".S", ".sx", ".swig", ".swigcxx", ".syso"}

// buildInput is the directory of the package a changed non-test file goes
// into the build of, and whether it does on this platform. A Go file counts
// when either its branch or its merge base version matches the platform
// and tags; any Go file is code, so one in no package is still undone.
func (fp *failPlan) buildInput(c diff.Change, listed map[string]*listedPkg, ctxt build.Context) (string, input, error) {
	dir := path.Dir(c.Path)
	if strings.HasSuffix(c.Path, ".go") {
		abs := filepath.Join(fp.branch.Root, filepath.FromSlash(c.Path))
		if _, err := os.Stat(abs); err == nil {
			match, err := ctxt.MatchFile(filepath.Dir(abs), filepath.Base(abs))
			if err != nil {
				return "", inputNone, fmt.Errorf("read the build constraints of %s: %w", c.Path, err)
			}
			if match {
				return dir, inputOfPackage, nil
			}
		}
		if !c.Added {
			f, err := fp.branch.BaseFile(c.Path)
			if err != nil {
				return "", inputNone, err
			}
			ctxt.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(f.Data)), nil }
			match, err := ctxt.MatchFile(filepath.Dir(abs), filepath.Base(abs))
			if err != nil {
				return "", inputNone, fmt.Errorf("read the merge base's build constraints of %s: %w", c.Path, err)
			}
			if match {
				return dir, inputOfPackage, nil
			}
		}
		return dir, inputExcluded, nil
	}
	_, statErr := os.Lstat(filepath.Join(fp.branch.Root, filepath.FromSlash(c.Path)))
	deleted := errors.Is(statErr, os.ErrNotExist)
	for _, d := range slices.Sorted(maps.Keys(listed)) {
		rel, ok := relTo(c.Path, d)
		if !ok {
			continue
		}
		lp := listed[d]
		for _, files := range [][]string{lp.EmbedFiles, lp.CFiles, lp.CXXFiles, lp.HFiles, lp.MFiles, lp.FFiles, lp.SFiles, lp.SwigFiles, lp.SwigCXXFiles, lp.SysoFiles} {
			if slices.Contains(files, rel) {
				return d, inputOfPackage, nil
			}
		}
		if !deleted {
			continue
		}
		patterns := slices.Clone(lp.EmbedPatterns)
		basePatterns, err := fp.baseEmbedPatterns(d)
		if err != nil {
			return "", inputNone, err
		}
		patterns = append(patterns, basePatterns...)
		if slices.ContainsFunc(patterns, func(p string) bool { return embedMatches(p, rel) }) {
			return d, inputOfPackage, nil
		}
	}
	if _, ok := listed[dir]; ok && deleted && slices.Contains(buildExtensions, path.Ext(c.Path)) {
		return dir, inputOfPackage, nil
	}
	return "", inputNone, nil
}

// relTo is rel, relative to the toplevel, relative to dir instead, and
// whether it's under dir.
func relTo(rel, dir string) (string, bool) {
	if dir == "." {
		return rel, true
	}
	return strings.CutPrefix(rel, dir+"/")
}

var embedDirective = regexp.MustCompile(`(?m)^//go:embed\s+(.+)$`)

// baseEmbedPatterns are the //go:embed patterns the merge base's non-test
// Go files in dir declare, for a file the branch deleted along with the
// directive naming it.
func (fp *failPlan) baseEmbedPatterns(dir string) ([]string, error) {
	names, err := fp.branch.BaseNames(dir)
	if err != nil {
		return nil, err
	}
	var patterns []string
	for _, name := range names {
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := fp.branch.BaseFile(path.Join(dir, name))
		if err != nil {
			return nil, err
		}
		for _, m := range embedDirective.FindAllSubmatch(f.Data, -1) {
			for _, field := range strings.Fields(string(m[1])) {
				patterns = append(patterns, strings.Trim(field, "`\""))
			}
		}
	}
	return patterns, nil
}

// embedMatches reports whether a //go:embed pattern takes in rel, a path
// relative to the package: the pattern matches it or a directory above it.
func embedMatches(pattern, rel string) bool {
	pattern = strings.TrimPrefix(pattern, "all:")
	parts := strings.Split(rel, "/")
	for i := range parts {
		if ok, _ := path.Match(pattern, strings.Join(parts[:i+1], "/")); ok {
			return true
		}
	}
	return false
}

// buildContext is the default build context with the run's tags.
func buildContext(tags string) build.Context {
	ctxt := build.Default
	ctxt.BuildTags = strings.FieldsFunc(tags, func(r rune) bool { return r == ',' || r == ' ' })
	return ctxt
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

// moduleDependencies reports whether a path, relative to the module, says
// which dependencies its code builds with.
func moduleDependencies(modRel string) bool {
	return modRel == "go.mod" || modRel == "go.sum" || strings.HasPrefix(modRel, "vendor/")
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
func (fp *failPlan) check(ctx context.Context, cfg engine.Config, opts FailToPassOptions, tmp string, rep *engine.Report, log io.Writer) error {
	fp.log = log
	cacheDir := opts.CacheDir
	unlock, err := lock(ctx, fp.copyDir(cacheDir), log)
	if err != nil {
		return err
	}
	defer unlock()
	root, err := fp.syncCopy(cacheDir)
	if err != nil {
		return err
	}
	testTime := map[string]map[string]time.Duration{}
	suiteTime := map[string]time.Duration{}
	// timedHere are packages timed in one run of their whole suite, where
	// parallel tests' durations overlap, so their sum can be many times the
	// suite's wall time.
	timedHere := map[string]struct{}{}
	for importPath, times := range rep.TestTime {
		testTime[importPath] = times
		for _, d := range times {
			suiteTime[importPath] += d
		}
	}
	for i, pk := range fp.testPkgs {
		if !pk.hasTests {
			pk.result.NoTests = true
			continue
		}
		pk.bin = filepath.Join(tmp, fmt.Sprintf("pkg%d.test", i))
		if _, ok := testTime[pk.importPath]; ok {
			continue
		}
		// The engine traces only packages with mutants, so the rest are
		// timed here instead, in the working tree as the trace is: a test
		// that needs what the copy lacks (.git, gitignored files) can fail
		// slowly there, and would stretch every budget.
		fmt.Fprintf(log, "chimera: fail-to-pass: timing the branch's tests of %s\n", pk.importPath)
		dir := filepath.Join(fp.branch.Root, filepath.FromSlash(pk.dir))
		out, err := fp.buildTests(ctx, dir, pk.bin, cfg.Tags)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return fmt.Errorf("build the branch's tests of %s:\n%s", pk.importPath, out)
		}
		if _, err := os.Stat(pk.bin); err != nil {
			continue
		}
		res := gotest.Exec(ctx, dir, maxTiming, fp.goEnv, pk.bin, "-test.count=1", "-test.v", "-test.timeout="+maxTiming.String())
		if res.Err != nil {
			return fmt.Errorf("time the tests of %s: %w", pk.importPath, res.Err)
		}
		times := map[string]time.Duration{}
		for _, m := range topResult.FindAllStringSubmatch(res.Output, -1) {
			seconds, err := strconv.ParseFloat(m[2], 64)
			if err == nil {
				times[m[1]] = time.Duration(seconds * float64(time.Second))
			}
		}
		testTime[pk.importPath] = times
		suiteTime[pk.importPath] = res.Wall
		timedHere[pk.importPath] = struct{}{}
		fmt.Fprintf(log, "chimera: fail-to-pass: %s: its tests took %s on the branch's code\n", pk.importPath, res.Wall.Round(time.Millisecond))
	}
	if err := fp.restoreBase(root); err != nil {
		return err
	}
	fmt.Fprintf(log, "chimera: fail-to-pass: running the branch's tests of %d packages on the old code in %s\n", len(fp.testPkgs), root)
	if err := fp.buildAllOld(ctx, cacheDir, root, cfg.Tags); err != nil {
		return err
	}
	if err := fp.checkOld(root); err != nil {
		return err
	}
	// A run's timeout comes from the traced durations of the tests it runs;
	// a test with none, when the timing run's output was cut short, counts
	// the whole suite, and no run of a package timed here counts more.
	budget := func(pk *failPkg) func([]string) time.Duration {
		return func(tests []string) time.Duration {
			coefficient := cfg.TimeoutCoefficient
			if coefficient <= 0 {
				coefficient = engine.DefaultTimeoutCoefficient
			}
			var sum time.Duration
			unknown := false
			for _, test := range tests {
				d, ok := testTime[pk.importPath][test]
				sum += d
				unknown = unknown || !ok
			}
			if unknown {
				sum += suiteTime[pk.importPath]
			}
			if _, ok := timedHere[pk.importPath]; ok {
				sum = min(sum, suiteTime[pk.importPath])
			}
			return time.Duration(coefficient*float64(sum)) + opts.RunAllowance
		}
	}
	for _, pk := range fp.testPkgs {
		if pk.bin == "" {
			continue
		}
		dir := filepath.Join(root, filepath.FromSlash(pk.dir))
		tests, err := gotest.ListTests(ctx, pk.bin, dir)
		if err != nil {
			// TestMain runs before the binary lists its tests, and may
			// fail on the old code.
			tests, err = declared(dir, cfg.Tags)
			if err != nil {
				return err
			}
		}
		failed, timedOut, err := fp.runTests(ctx, pk, dir, tests, budget(pk))
		if err != nil {
			return err
		}
		if len(failed) == 0 {
			continue
		}
		again, _, err := fp.runTests(ctx, pk, dir, failed, budget(pk))
		if err != nil {
			return err
		}
		for _, test := range failed {
			if !slices.Contains(again, test) {
				pk.result.FlakyOnOld = append(pk.result.FlakyOnOld, test)
				continue
			}
			pk.failed = append(pk.failed, test)
			if slices.Contains(timedOut, test) {
				pk.result.TimedOut = append(pk.result.TimedOut, test)
			}
		}
	}

	if err := fp.moveToNew(cacheDir); err != nil {
		return err
	}
	if err := fp.checkNew(root); err != nil {
		return err
	}
	for _, pk := range fp.testPkgs {
		if len(pk.failed) == 0 {
			continue
		}
		dir := filepath.Join(root, filepath.FromSlash(pk.dir))
		out, err := fp.buildTests(ctx, dir, pk.bin, cfg.Tags)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return fmt.Errorf("the branch's tests of %s don't build in the copy, so the copy is broken:\n%s", pk.importPath, out)
		}
		stillFailing, _, err := fp.runTests(ctx, pk, dir, pk.failed, budget(pk))
		if err != nil {
			return err
		}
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

// maxTiming bounds the run that times a package's tests on the branch's
// code, as the engine's trace bounds each test.
const maxTiming = 10 * time.Minute

// errBaseModules is a build of the old code that needs a dependency the
// branch's go.mod doesn't provide.
var errBaseModules = errors.New("the old code needs the merge base's modules")

// buildAllOld builds every package's tests on the old code. When the old
// code imports a dependency the branch removed, the copy takes the merge
// base's go.mod, go.sum and vendor/ and every package is built again, so
// test files that import new dependencies are left out instead.
func (fp *failPlan) buildAllOld(ctx context.Context, cacheDir, root, tags string) error {
	for {
		err := fp.buildEach(ctx, root, tags)
		if !errors.Is(err, errBaseModules) || fp.baseModules {
			return err
		}
		fp.baseModules = true
		fp.restore = append(fp.restore, fp.deps...)
		fp.kept = slices.DeleteFunc(fp.kept, func(rel string) bool {
			return slices.ContainsFunc(fp.deps, func(c diff.Change) bool { return c.Path == rel })
		})
		if _, err := fp.syncCopy(cacheDir); err != nil {
			return err
		}
		if err := fp.restoreBase(root); err != nil {
			return err
		}
		for _, pk := range fp.testPkgs {
			pk.dropped = nil
			pk.result = engine.FailToPassPackage{ImportPath: pk.importPath, CodeChanged: pk.result.CodeChanged, NoTests: pk.result.NoTests}
		}
	}
}

func (fp *failPlan) buildEach(ctx context.Context, root, tags string) error {
	for _, pk := range fp.testPkgs {
		if pk.bin == "" {
			continue
		}
		if err := fp.buildOld(ctx, root, pk, tags); err != nil {
			return err
		}
	}
	return nil
}

var missingModule = regexp.MustCompile(`no required module provides package|missing go\.sum entry|is not in vendor/modules\.txt|cannot find module providing package`)

// buildOld builds a package's tests on the old code, leaving out the test
// files the build names until the rest build. A file whose only errors use
// what an earlier round left out is left out transitively. The package is
// tested by compilation when a file that needs the branch's code declares a
// test the base's package didn't.
func (fp *failPlan) buildOld(ctx context.Context, root string, pk *failPkg, tags string) error {
	dir := filepath.Join(root, filepath.FromSlash(pk.dir))
	leftOutDecls := map[string]struct{}{}
	var direct []string
	built := false
	unbuilt := ""
	for round := range maxRestoreRounds + 1 {
		out, err := fp.buildTests(ctx, dir, pk.bin, tags)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			built = true
			break
		}
		if round == 0 {
			pk.result.CompileErrors = string(out)
		}
		// Every changed package has its old code, which compiled at the
		// merge base, so only test files can fail against it; anything
		// else means the copy itself is broken.
		errs := map[string][]string{}
		maps.Copy(errs, gotest.CompileErrors(out))
		// A package the branch added has only its tests left in the old
		// state, and the go command names the package, not the test file
		// importing it.
		for _, m := range noGoFiles.FindAllStringSubmatch(string(out), -1) {
			importers, err := testFiles(dir, func(f *ast.File) bool {
				return slices.ContainsFunc(f.Imports, func(spec *ast.ImportSpec) bool { return strings.Trim(spec.Path.Value, "`\"") == m[1] })
			})
			if err != nil {
				return err
			}
			for _, name := range importers {
				errs[name] = append(errs[name], m[0])
			}
		}
		// When it's this package that the branch added, its internal test
		// files have no package to go in.
		if noOwnGoFiles.Match(out) {
			internal, err := testFiles(dir, func(f *ast.File) bool { return !strings.HasSuffix(f.Name.Name, "_test") })
			if err != nil {
				return err
			}
			for _, name := range internal {
				errs[name] = append(errs[name], "no Go files")
			}
		}
		if len(errs) == 0 && len(pk.dropped) > 0 && noOwnGoFiles.Match(out) {
			break
		}
		if len(errs) == 0 {
			return fmt.Errorf("building the tests of %s on the old code failed without naming a file, so the copy is broken:\n%s", pk.importPath, out)
		}
		var named []string
		for _, file := range slices.Sorted(maps.Keys(errs)) {
			rel, err := filepath.Rel(root, filepath.Join(dir, file))
			rel = filepath.ToSlash(rel)
			if err != nil || path.Dir(rel) != pk.dir || !strings.HasSuffix(rel, "_test.go") {
				if slices.ContainsFunc(errs[file], missingModule.MatchString) && !fp.baseModules {
					return errBaseModules
				}
				return fmt.Errorf("building the tests of %s on the old code failed in %s, which isn't one of its test files, so the copy is broken:\n%s", pk.importPath, file, out)
			}
			if slices.Contains(pk.dropped, rel) {
				continue
			}
			named = append(named, rel)
			modRel, _ := fp.inModule(rel)
			if round > 0 && usesOnly(errs[file], leftOutDecls) {
				pk.result.FilesLeftOutTransitively = append(pk.result.FilesLeftOutTransitively, modRel)
			} else {
				pk.result.FilesLeftOut = append(pk.result.FilesLeftOut, modRel)
				direct = append(direct, rel)
			}
		}
		if len(named) == 0 || round == maxRestoreRounds {
			unbuilt = string(out)
			break
		}
		for _, rel := range named {
			abs := filepath.Join(root, filepath.FromSlash(rel))
			if err := topLevelNames(abs, leftOutDecls); err != nil {
				return err
			}
			if err := os.Remove(abs); err != nil {
				return fmt.Errorf("leave %s out of the copy: %w", rel, err)
			}
			pk.dropped = append(pk.dropped, rel)
		}
	}
	if built {
		if _, err := os.Stat(pk.bin); err != nil {
			pk.bin = ""
		}
	} else {
		pk.bin = ""
	}
	if unbuilt != "" {
		// Leaving out more files could still turn up a test that fails on
		// the old code, so the package counts for nothing.
		pk.result.NotBuilt = true
		pk.result.CompileErrors = unbuilt
		return nil
	}
	newTests, err := fp.newTests(pk, direct)
	if err != nil {
		return err
	}
	pk.result.NewTestsNotBuilt = newTests
	pk.result.TestedByCompilation = len(newTests) > 0
	if !pk.result.TestedByCompilation {
		pk.result.CompileErrors = ""
	}
	return nil
}

// newTests are the tests, fuzz targets and examples the branch's versions
// of files declare that the merge base's test files in the package don't.
func (fp *failPlan) newTests(pk *failPkg, files []string) ([]string, error) {
	if len(files) == 0 {
		return nil, nil
	}
	old := map[string]struct{}{}
	names, err := fp.branch.BaseNames(pk.dir)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		if !strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := fp.branch.BaseFile(path.Join(pk.dir, name))
		if err != nil {
			return nil, err
		}
		declared, err := testNames(name, f.Data, true)
		if err != nil {
			return nil, err
		}
		for _, n := range declared {
			old[n] = struct{}{}
		}
	}
	var out []string
	for _, rel := range files {
		declared, err := testNames(filepath.Join(fp.branch.Root, filepath.FromSlash(rel)), nil, true)
		if err != nil {
			return nil, err
		}
		for _, n := range declared {
			if _, ok := old[n]; !ok && !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

var identifier = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)

// usesOnly reports whether every error message names one of decls, so the
// file failed because of what was left out rather than the old code.
func usesOnly(messages []string, decls map[string]struct{}) bool {
	for _, msg := range messages {
		uses := slices.ContainsFunc(identifier.FindAllString(msg, -1), func(id string) bool {
			_, ok := decls[id]
			return ok
		})
		if !uses {
			return false
		}
	}
	return true
}

// topLevelNames adds the names a Go file declares at the top level,
// methods included, to names.
func topLevelNames(file string, names map[string]struct{}) error {
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
	if err != nil {
		return fmt.Errorf("parse %s: %w", file, err)
	}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			names[d.Name.Name] = struct{}{}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch sp := spec.(type) {
				case *ast.ValueSpec:
					for _, n := range sp.Names {
						names[n.Name] = struct{}{}
					}
				case *ast.TypeSpec:
					names[sp.Name.Name] = struct{}{}
				}
			}
		}
	}
	return nil
}

// buildTests builds the tests of the package in dir to bin, and returns
// the go command's output.
func (fp *failPlan) buildTests(ctx context.Context, dir, bin, tags string) ([]byte, error) {
	return gotest.CompileTests(ctx, dir, bin, tags, fp.goEnv)
}

var (
	noGoFiles    = regexp.MustCompile(`(?m)^(\S+): no (?:non-test )?Go files in `)
	noOwnGoFiles = regexp.MustCompile(`(?m)^no Go files in `)
)

// testFiles are the names of the test files in dir whose package clause
// and imports keep returns true for.
func testFiles(dir string, keep func(*ast.File) bool) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", dir, err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, e.Name()), nil, parser.ImportsOnly)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", e.Name(), err)
		}
		if keep(f) {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

var (
	topFail      = regexp.MustCompile(`(?m)^--- FAIL: (\S+) \(`)
	topResult    = regexp.MustCompile(`(?m)^--- (?:PASS|FAIL|SKIP): (\S+) \(([\d.]+)s\)`)
	runningTests = regexp.MustCompile(`(?m)^\t+([^\s/]+)\S* \(`)
)

// runTests runs the named tests with the package's binary and returns
// those that failed, and of those the ones that timed out. A run that ends early
// leaves the tests after the failing one unknown, so they run again; one
// that fails without naming a test counts every test it ran as failed.
func (fp *failPlan) runTests(ctx context.Context, pk *failPkg, dir string, tests []string, budgetFor func([]string) time.Duration) (failed, timedOut []string, err error) {
	remaining := slices.Clone(tests)
	for len(remaining) > 0 {
		budget := budgetFor(remaining)
		res := gotest.Exec(ctx, dir, budget+10*time.Second, fp.goEnv, pk.bin,
			"-test.run="+gotest.RunPattern(remaining), "-test.count=1", "-test.paniconexit0",
			"-test.timeout="+budget.String())
		if res.Err != nil {
			return nil, nil, fmt.Errorf("run the tests in %s: %w", dir, res.Err)
		}
		fmt.Fprintf(fp.log, "chimera: fail-to-pass: %s: ran %d tests in %s of a %s budget: %s\n", pk.importPath, len(remaining), res.Wall.Round(time.Millisecond), budget.Round(time.Millisecond), runSummary(res))
		if res.Truncated {
			pk.result.OutputTruncated = true
		}
		if res.Passed {
			break
		}
		var named []string
		for _, m := range topFail.FindAllStringSubmatch(res.Output, -1) {
			if slices.Contains(remaining, m[1]) && !slices.Contains(named, m[1]) {
				named = append(named, m[1])
			}
		}
		_, running, timedOutRun := strings.Cut(res.Output, "running tests:\n")
		if timedOutRun {
			running, _, _ = strings.Cut(running, "\n\n")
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
			if res.TimedOut {
				timedOut = append(timedOut, remaining...)
			}
			return append(failed, remaining...), timedOut, nil
		}
		failed = append(failed, named...)
		lines := strings.Split(strings.TrimRight(res.Output, "\n"), "\n")
		if !res.TimedOut && lines[len(lines)-1] == "FAIL" {
			break
		}
		remaining = slices.DeleteFunc(remaining, func(t string) bool { return slices.Contains(named, t) })
	}
	return failed, timedOut, nil
}

// runSummary says how a test run ended, for the progress log.
func runSummary(res gotest.Result) string {
	switch {
	case res.Passed:
		return "passed"
	case res.TimedOut:
		return "killed at the timeout"
	case res.Truncated:
		return "failed, output cut"
	}
	return "failed"
}

// declared are the tests and fuzz targets the test files in dir declare,
// for a binary that can't list its own.
func declared(dir, tags string) ([]string, error) {
	ctxt := buildContext(tags)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", dir, err)
	}
	var tests []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		match, err := ctxt.MatchFile(dir, e.Name())
		if err != nil {
			return nil, fmt.Errorf("read the build constraints of %s: %w", e.Name(), err)
		}
		if !match {
			continue
		}
		names, err := declaredTests(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		tests = append(tests, names...)
	}
	slices.Sort(tests)
	return tests, nil
}

// checkOld makes sure the copy is the old state the check meant to run:
// every restored path as the merge base has it, and the changed tests and
// testdata and every test file of the packages run as the working tree has
// them, less those left out. A copy that silently kept the branch's code
// would report no regression test, and one that lost a test could hide one.
func (fp *failPlan) checkOld(root string) error {
	if err := fp.checkRestored(root); err != nil {
		return err
	}
	return fp.checkTestFiles(root)
}

// moveToNew gives the copy the branch's code back, leaving out the test
// files the old run went without, so a test counts only when the code is
// the one thing that changed between the runs.
func (fp *failPlan) moveToNew(cacheDir string) error {
	root, err := fp.syncCopy(cacheDir)
	if err != nil {
		return err
	}
	for _, pk := range fp.testPkgs {
		for _, rel := range pk.dropped {
			if err := os.Remove(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
				return fmt.Errorf("leave %s out of the copy: %w", rel, err)
			}
		}
	}
	return nil
}

// checkNew makes sure the copy is back in the branch's state: every
// restored path and test file as the working tree has it, less the test
// files left out.
func (fp *failPlan) checkNew(root string) error {
	for _, c := range fp.restore {
		if err := fp.matchesTree(root, c.Path); err != nil {
			return err
		}
	}
	return fp.checkTestFiles(root)
}

// checkTestFiles checks the changed tests and testdata, and every test file of
// the packages run, match the working tree, or are missing from the copy
// when the old build left them out.
func (fp *failPlan) checkTestFiles(root string) error {
	paths := slices.Clone(fp.tests)
	dropped := map[string]struct{}{}
	for _, pk := range fp.testPkgs {
		for _, rel := range pk.dropped {
			dropped[rel] = struct{}{}
		}
		for _, dir := range []string{root, fp.branch.Root} {
			entries, err := os.ReadDir(filepath.Join(dir, filepath.FromSlash(pk.dir)))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("list %s: %w", pk.dir, err)
			}
			for _, e := range entries {
				if !e.IsDir() && strings.HasSuffix(e.Name(), "_test.go") {
					paths = append(paths, path.Join(pk.dir, e.Name()))
				}
			}
		}
	}
	for _, rel := range paths {
		if _, ok := dropped[rel]; ok {
			inCopy, err := copyPath(root, rel)
			if err != nil {
				return err
			}
			_, exists, err := readEntry(inCopy)
			if err != nil {
				return err
			}
			if exists {
				return fmt.Errorf("the copy has %s, which the old build left out", rel)
			}
			continue
		}
		if err := fp.matchesTree(root, rel); err != nil {
			return err
		}
	}
	return nil
}

// matchesTree checks rel is in the copy at root as the working tree has it,
// or missing from both.
func (fp *failPlan) matchesTree(root, rel string) error {
	inCopy, err := copyPath(root, rel)
	if err != nil {
		return err
	}
	got, exists, err := readEntry(inCopy)
	if err != nil {
		return err
	}
	want, inTree, err := readEntry(filepath.Join(fp.branch.Root, filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	if exists != inTree || !bytes.Equal(got, want) {
		return fmt.Errorf("the copy's %s differs from the working tree's", rel)
	}
	return nil
}
