// Package engine runs a mutation test: it finds mutants, builds the
// schemata, traces which tests reach each mutant, and judges every mutant.
package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Broderick-Westrope/chimera/internal/diff"
	"github.com/Broderick-Westrope/chimera/internal/gocache"
	"github.com/Broderick-Westrope/chimera/internal/gotest"
	"github.com/Broderick-Westrope/chimera/internal/mutation"
	"github.com/Broderick-Westrope/chimera/internal/schemata"
)

// Config says what to mutate and how.
type Config struct {
	Dir      string
	Patterns []string
	// Diff limits mutants to lines added since this git ref.
	Diff string
	// IncludeIDs adds the mutants with these stable IDs to those Diff
	// admits.
	IncludeIDs map[string]struct{}
	// ConfirmedBy maps a stable ID to a test that killed the mutant
	// elsewhere.
	// When the mutant survives, that test is run alone against it, and a
	// confirmed failure there kills it.
	ConfirmedBy map[string]string
	// JudgeTests, by package import path, are the only tests that package's
	// mutants are judged with; a mutant none of them reaches isn't judged,
	// and is left NOT COVERED. A package it doesn't name is judged as usual.
	JudgeTests map[string][]string
	// Mutant re-judges only the mutant with this stable ID (or a unique
	// prefix of one).
	Mutant             string
	Workers            int
	TimeoutCoefficient float64
	Tags               string
	Operators          map[mutation.Operator]bool
	SkipFailingTests   bool
	// Verify re-judges this many schemata mutants with the classic engine.
	Verify     int
	VerifySeed int64
	// Overhead times each package's whole suite, original and rewritten.
	Overhead bool
	// NoCache skips reading and writing the last-run cache.
	NoCache bool
	// CacheProg, when set, is a GOCACHEPROG command (chimera cacheprog)
	// every go command the run starts uses, so its builds read the user's
	// build cache but keep what they add in the run's scratch directory.
	CacheProg string
	Log       io.Writer
}

// Phase is how long one part of the run took.
type Phase struct {
	Name     string
	Duration time.Duration
}

// Disagreement is a mutant the two engines judged differently.
type Disagreement struct {
	Mutant   *mutation.Mutant
	Schemata mutation.Status
	Classic  mutation.Status
}

// Overhead compares a package's whole suite before and after the rewrite.
type Overhead struct {
	Pkg       string
	Original  time.Duration
	Rewritten time.Duration
}

// Report is the outcome of a run.
type Report struct {
	ModuleDir      string
	Mutants        []*mutation.Mutant
	Phases         []Phase
	Total          time.Duration
	Workers        int
	StageOneTried  int
	StageOneKilled int
	Verified       int
	Disagreements  []Disagreement
	Overheads      []Overhead
	Warnings       []string
	// Reached maps a mutant's stable ID to the tests that reached it.
	Reached map[string][]string
	// Tests maps a package's import path to the tests its binary lists,
	// without those LeftOut has.
	Tests map[string][]string
	// LeftOut maps a package's import path to the tests SkipFailingTests
	// left out of it.
	LeftOut map[string][]string
	// TestTime maps a package's import path to each of its tests' traced
	// duration.
	TestTime map[string]map[string]time.Duration
	// Ratchet is set by a run that compared the branch's tests with the
	// base's.
	Ratchet *Ratchet
	// FailToPass is set by a run that undid the branch's non-test changes
	// and ran its tests on the old code.
	FailToPass *FailToPass
}

// Ratchet is what a ratchet run compared against the base's tests.
type Ratchet struct {
	// Packages are the import paths whose base tests were compared.
	Packages []string
	// PackagesNotCompared are packages whose base tests don't compile
	// against the branch's code even without the files the build named.
	PackagesNotCompared []string
	// TestsDropped are base tests that failed in the base copy, as
	// "<import path> <test>": a changed expectation, or a test that needs
	// files the copy doesn't have.
	TestsDropped []string
	// FilesNotCompared are base test files, relative to the module, that
	// don't compile against the branch's code, so the branch's versions
	// ran in their place.
	FilesNotCompared []string
	// BaseTime is how long copying the module and running the base's
	// tests took.
	BaseTime time.Duration
}

// FailToPass is what running the branch's tests on the merge base's
// non-test code found.
type FailToPass struct {
	// Untested is true when no test failed on the old code and passed on
	// the branch's, and no package was tested by compilation.
	Untested bool
	// Changed are the non-test files undone whose packages' tests ran,
	// relative to the module.
	Changed []string
	// NotChecked are changed files this platform doesn't compile, relative
	// to the module.
	NotChecked []string
	// Unmapped are changed build inputs, relative to the toplevel, that
	// were undone but go into no package whose tests ran.
	Unmapped []string
	// KeptFromBranch are changed files, relative to the toplevel, the copy
	// kept as the branch has them: go.mod, go.sum, vendor/, files outside
	// the module and files no package builds from.
	KeptFromBranch []string
	Packages       []FailToPassPackage
	// BaseModules is true when the old code imports a dependency the
	// branch removed, so the copy took the merge base's go.mod, go.sum and
	// vendor/.
	BaseModules bool
	// Time is how long the copy, its builds and both runs took.
	Time time.Duration
}

// FailToPassPackage is one package's part of a fail-to-pass check.
type FailToPassPackage struct {
	ImportPath string
	// CodeChanged is true when the branch changed the package's build
	// inputs, not only its tests.
	CodeChanged bool
	// RegressionTests failed on the old code and pass on the branch's.
	RegressionTests []string
	// TestedByCompilation is true when a test the base's package didn't
	// declare is in a test file that needs the branch's code to build;
	// NewTestsNotBuilt names them and CompileErrors says why.
	TestedByCompilation bool
	NewTestsNotBuilt    []string
	CompileErrors       string
	// FilesLeftOut are test files, relative to the module, that need the
	// branch's code to build, so the old run went without them.
	FilesLeftOut []string
	// FilesLeftOutTransitively are test files that fail to build only
	// because they use one of FilesLeftOut.
	FilesLeftOutTransitively []string
	// FailingForOtherReasons failed on the old code and on the branch's in
	// the copy.
	FailingForOtherReasons []string
	// TimedOut are tests that ran out of time on the old code, which
	// counts as failing there.
	TimedOut []string
	// FlakyOnOld failed on the old code and passed when run again there,
	// so they count for nothing.
	FlakyOnOld []string
	// NotBuilt is true when the package's tests still didn't build on the
	// old code after the rounds of leaving test files out, so none ran.
	NotBuilt bool
	// OutputTruncated is true when a test run's output passed what Chimera
	// keeps, so tests whose results were cut off ran again.
	OutputTruncated bool
	NoTests         bool
}

// Failed reports whether the run should fail CI: any mutant the tests
// didn't catch or couldn't judge, a disagreement between engines, or a
// change no test fails without.
func (r *Report) Failed() bool {
	if len(r.Disagreements) > 0 || (r.FailToPass != nil && r.FailToPass.Untested) {
		return true
	}
	for _, m := range r.Mutants {
		switch m.Status {
		case mutation.Lived, mutation.NotCovered, mutation.Flaky, mutation.Weakened:
			return true
		}
	}
	return false
}

// pkgRun is one package's state through the run.
type pkgRun struct {
	pkg *mutation.Package
	// judgeTests, when restricted is set, are the only tests the package's
	// mutants are judged with (Config.JudgeTests).
	judgeTests []string
	restricted bool
	sites      []*mutation.Site
	// traceOnly are sites in the rewrite only so the trace records what
	// they see for a site in sites, such as the && or || a --mutant
	// negation is the left operand of. They are never judged or reported.
	traceOnly []*mutation.Site
	fallback  map[*mutation.Site]string
	// noProbes leaves the classic sites' probes out of the rewrite, once
	// they broke the build or a test in a way the type checker missed.
	noProbes bool
	// probesCleared records that a test failure already tried the
	// package without probes, so it isn't tried for every failing test.
	probesCleared bool
	overlay       map[string][]byte
	// bin judges mutants; traceBin is the same rewrite with the runtime
	// that records trace facts.
	bin      string
	traceBin string
	hasTests bool
	tests    []string
	duration map[string]time.Duration
	// reach maps a mutant ID to the tests that reached it.
	reach map[int][]string
	// traced is the set of tests whose reach is known.
	traced map[string]bool
	// facts maps a mutant ID to what each test's trace saw of it besides
	// reach.
	facts map[int]map[string]testFacts
	// setup is what package setup (init and TestMain, run with no tests)
	// saw of each mutant; every test's trace includes it too.
	setup map[int]testFacts
	// setupReach is the mutants package setup reached.
	setupReach map[int]bool
	failed     []string
	// kills counts how many mutants each test has killed so far, so later
	// mutants try proven killers first.
	kills map[string]int

	mu          sync.Mutex
	baselineOff map[string]bool
}

type engine struct {
	cfg    Config
	prog   *mutation.Program
	tmp    string
	runs   []*pkgRun
	report *Report
	maxID  int
	log    io.Writer
	cache  *lastRun
	// procEnv is added to every test process's environment.
	procEnv []string
	// goEnv is added to every go command's environment.
	goEnv []string
	// buildCache is where the go commands keep what they build, nil when
	// they use the user's cache as it is.
	buildCache *buildCache

	statsMu sync.Mutex
}

// DefaultTimeoutCoefficient is how many times its tests' traced duration a
// run may take when Config.TimeoutCoefficient is unset.
const DefaultTimeoutCoefficient = 5

// Run performs a mutation test.
func Run(ctx context.Context, cfg Config) (*Report, error) {
	if cfg.Workers <= 0 {
		cfg.Workers = runtime.NumCPU()
	}
	if cfg.TimeoutCoefficient <= 0 {
		cfg.TimeoutCoefficient = DefaultTimeoutCoefficient
	}
	if len(cfg.Patterns) == 0 {
		cfg.Patterns = []string{"./..."}
	}
	log := cfg.Log
	if log == nil {
		log = io.Discard
	}
	start := time.Now()
	e := &engine{cfg: cfg, log: log, report: &Report{Workers: cfg.Workers, Reached: map[string][]string{}, Tests: map[string][]string{}, LeftOut: map[string][]string{}, TestTime: map[string]map[string]time.Duration{}}}
	if os.Getenv("GOMAXPROCS") == "" {
		// Every worker runs a test process, and each would otherwise
		// start a thread per CPU; past about twice the CPUs in total the
		// machine spends its time switching between them.
		procs := max(2, (2*runtime.NumCPU()+cfg.Workers-1)/cfg.Workers)
		e.procEnv = []string{fmt.Sprintf("GOMAXPROCS=%d", procs)}
	}

	tmp, err := os.MkdirTemp("", "chimera-")
	if err != nil {
		return nil, fmt.Errorf("create temporary directory: %w", err)
	}
	defer os.RemoveAll(tmp)
	e.tmp = tmp
	if cfg.CacheProg != "" {
		bc, err := newBuildCache(cfg.CacheProg, filepath.Join(tmp, "gocache"))
		if err != nil {
			e.warn("builds will add to your Go build cache: %v", err)
		}
		if bc != nil {
			e.buildCache = bc
			e.goEnv = bc.env()
			e.procEnv = append(e.procEnv, e.goEnv...)
		}
	}

	phase := e.phase("load")
	prog, err := mutation.Load(mutation.LoadConfig{Dir: cfg.Dir, Patterns: cfg.Patterns, Tags: cfg.Tags, Env: e.goEnv})
	if err != nil {
		return nil, err
	}
	e.prog = prog
	e.report.ModuleDir = prog.ModuleDir
	if !cfg.NoCache {
		e.cache = loadLastRun(prog.ModuleDir)
	}
	if err := e.findSites(); err != nil {
		return nil, err
	}
	phase()

	if err := e.build(ctx); err != nil {
		return nil, err
	}
	if err := e.trace(ctx); err != nil {
		return nil, err
	}
	e.restrictJudging()
	if cfg.Overhead {
		e.measureOverhead(ctx)
	}
	e.execute(ctx)
	e.classic(ctx)
	e.confirm(ctx)
	if cfg.Verify > 0 {
		e.verify(ctx)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	e.classifyGaps()
	e.collectReached()
	e.report.Total = time.Since(start)
	if !cfg.NoCache {
		if err := saveLastRun(e); err != nil {
			e.warn("could not save the last-run cache: %v", err)
		}
	}
	return e.report, nil
}

// buildCache is where the cache program reads build results and keeps the
// ones the go command adds.
type buildCache struct {
	// prog is the GOCACHEPROG command.
	prog string
	// read are the directories gets look in after dir, the user's GOCACHE
	// last.
	read []string
	dir  string
}

// newBuildCache is a cache that reads the user's GOCACHE and keeps what
// builds add in dir. It is nil, with no error, when the user's go env
// already names a cache program or turns the cache off.
func newBuildCache(prog, dir string) (*buildCache, error) {
	out, err := exec.Command("go", "env", "GOCACHE", "GOCACHEPROG").Output()
	if err != nil {
		return nil, fmt.Errorf("go env GOCACHE GOCACHEPROG: %w", err)
	}
	lines := strings.Split(string(out), "\n")
	if len(lines) < 2 {
		return nil, fmt.Errorf("go env GOCACHE GOCACHEPROG printed %q", out)
	}
	base := lines[0]
	own := lines[1]
	if own != "" || base == "off" {
		return nil, nil
	}
	if base == "" {
		return nil, errors.New("GOCACHE is empty")
	}
	return &buildCache{prog: prog, read: []string{base}, dir: dir}, nil
}

// CacheEnv is the environment that points the go command at the cache
// program prog, reading the user's GOCACHE and keeping what builds add in
// dir. It is nil, with no error, when the user's go env already names a
// cache program or turns the cache off.
func CacheEnv(prog, dir string) ([]string, error) {
	bc, err := newBuildCache(prog, dir)
	if bc == nil {
		return nil, err
	}
	return bc.env(), nil
}

// env points the go command at the cache.
func (c *buildCache) env() []string {
	return []string{
		"GOCACHEPROG=" + c.prog,
		gocache.EnvRead + "=" + strings.Join(c.read, string(filepath.ListSeparator)),
		gocache.EnvDir + "=" + c.dir,
	}
}

// under is a cache that reads everything c holds and keeps what builds add
// in dir, so removing dir frees what one go command built.
func (c *buildCache) under(dir string) *buildCache {
	return &buildCache{prog: c.prog, read: append([]string{c.dir}, c.read...), dir: dir}
}

func (e *engine) phase(name string) func() {
	start := time.Now()
	fmt.Fprintf(e.log, "chimera: %s...\n", name)
	return func() {
		d := time.Since(start)
		e.report.Phases = append(e.report.Phases, Phase{Name: name, Duration: d})
		fmt.Fprintf(e.log, "chimera: %s took %s\n", name, d.Round(time.Millisecond))
	}
}

func (e *engine) warn(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	e.statsMu.Lock()
	e.report.Warnings = append(e.report.Warnings, msg)
	e.statsMu.Unlock()
	fmt.Fprintf(e.log, "chimera: warning: %s\n", msg)
}

func (e *engine) findSites() error {
	findCfg := mutation.FindConfig{Operators: mutantOperators(e.cfg.Operators, e.cfg.Mutant), IncludeIDs: e.cfg.IncludeIDs}
	if e.cfg.Diff != "" && e.cfg.Mutant == "" {
		lines, err := diff.Changed(e.prog.ModuleDir, e.cfg.Diff)
		if err != nil {
			return err
		}
		resolved := map[string]string{}
		findCfg.Lines = func(path string, line int) bool {
			r, ok := resolved[path]
			if !ok {
				r = path
				if p, err := filepath.EvalSymlinks(path); err == nil {
					r = p
				}
				resolved[path] = r
			}
			return lines.Contains(r, line)
		}
	}
	sites := mutation.Find(e.prog, findCfg)
	var traceOnly *mutation.Site
	if e.cfg.Mutant != "" {
		var err error
		sites, traceOnly, err = selectMutant(sites, e.cfg.Mutant)
		if err != nil {
			return err
		}
	}

	byPkg := map[*mutation.Package]*pkgRun{}
	for _, s := range sites {
		for _, m := range s.Mutants {
			e.report.Mutants = append(e.report.Mutants, m)
			e.maxID = max(e.maxID, m.ID)
		}
		pr := byPkg[s.File.Pkg]
		if pr == nil {
			pr = &pkgRun{pkg: s.File.Pkg, fallback: map[*mutation.Site]string{}, baselineOff: map[string]bool{}, kills: map[string]int{}}
			byPkg[s.File.Pkg] = pr
			e.runs = append(e.runs, pr)
		}
		pr.sites = append(pr.sites, s)
	}
	if traceOnly != nil {
		for _, m := range traceOnly.Mutants {
			e.maxID = max(e.maxID, m.ID)
		}
		pr := byPkg[traceOnly.File.Pkg]
		pr.traceOnly = append(pr.traceOnly, traceOnly)
	}
	fmt.Fprintf(e.log, "chimera: %d mutants at %d sites in %d packages\n", len(e.report.Mutants), len(sites), len(e.runs))
	return nil
}

// selectMutant keeps only the mutant with the stable ID, or the one whose
// ID starts with the given prefix. For a negation on the left of && or ||
// it also returns the && or || site, whose helpers record what the
// negation decides there, to rewrite and trace but not judge.
// mutantOperators are the operators to find with: ops, plus the one a
// --mutant ID names, so a Go operator's mutant can be re-judged without
// --extended. It doesn't change other mutants' stable IDs, which count per
// operator.
func mutantOperators(ops map[mutation.Operator]bool, id string) map[mutation.Operator]bool {
	name, _, _ := strings.Cut(id[strings.LastIndexByte(id, ':')+1:], "#")
	op, err := mutation.ParseOperator(name)
	if err != nil {
		return ops
	}
	out := map[mutation.Operator]bool{op: true}
	if ops == nil {
		for _, d := range mutation.DefaultOperators() {
			out[d] = true
		}
	}
	for o, on := range ops {
		if on {
			out[o] = true
		}
	}
	return out
}

func selectMutant(sites []*mutation.Site, id string) ([]*mutation.Site, *mutation.Site, error) {
	var matches []*mutation.Mutant
	for _, s := range sites {
		for _, m := range s.Mutants {
			if m.StableID == id {
				matches = []*mutation.Mutant{m}
				break
			}
			if len(id) > 0 && len(m.StableID) > len(id) && m.StableID[:len(id)] == id {
				matches = append(matches, m)
			}
		}
		if len(matches) == 1 && matches[0].StableID == id {
			break
		}
	}
	switch len(matches) {
	case 0:
		return nil, nil, fmt.Errorf("no mutant has the ID %q; IDs change when the code they name changes, so run without --mutant to list them", id)
	case 1:
	default:
		ids := make([]string, 0, len(matches))
		for _, m := range matches {
			ids = append(ids, m.StableID)
		}
		sort.Strings(ids)
		return nil, nil, fmt.Errorf("%q matches %d mutants: %v", id, len(matches), ids[:min(len(ids), 5)])
	}
	m := matches[0]
	m.Site.Mutants = []*mutation.Mutant{m}
	var parent *mutation.Site
	if m.Operator == mutation.ConditionalsNegation && m.Site.Logical == mutation.LogicalLeft {
		for _, s := range sites {
			if s.Node == m.Site.LogicalParent {
				parent = s
			}
		}
	}
	return []*mutation.Site{m.Site}, parent, nil
}

// parallel runs jobs on n workers and returns when all are done or the
// context is cancelled.
func parallel(ctx context.Context, n int, jobs []func()) {
	if n < 1 {
		n = 1
	}
	work := make(chan func())
	var wg sync.WaitGroup
	for range min(n, len(jobs)) {
		wg.Go(func() {
			for job := range work {
				job()
			}
		})
	}
	for _, job := range jobs {
		if ctx.Err() != nil {
			break
		}
		work <- job
	}
	close(work)
	wg.Wait()
}

// build rewrites and compiles every package once.
func (e *engine) build(ctx context.Context) error {
	done := e.phase("build")
	defer done()
	for i, pr := range e.runs {
		if err := e.buildPackage(ctx, pr, fmt.Sprintf("pkg%d", i)); err != nil {
			return err
		}
	}
	return nil
}

func (e *engine) buildPackage(ctx context.Context, pr *pkgRun, name string) error {
	pr.bin = filepath.Join(e.tmp, name+".test")
	pr.traceBin = filepath.Join(e.tmp, name+"-trace.test")
	ok, err := e.rebuild(ctx, pr, nil)
	if err == nil {
		pr.hasTests = ok
		return nil
	}
	var buildErr *gotest.BuildError
	if !errors.As(err, &buildErr) {
		return err
	}
	if !pr.noProbes && len(pr.fallback) > 0 {
		// Probes are the cheapest suspect: without them the classic sites
		// are judged with the whole suite, but every site keeps its form.
		pr.noProbes = true
		if ok, err = e.rebuild(ctx, pr, nil); err == nil {
			pr.hasTests = ok
			return nil
		}
		if !errors.As(err, &buildErr) {
			return err
		}
		// Probes weren't it; the bisection below finds the sites.
		pr.noProbes = false
	}
	// The type checker missed something the compiler rejects. Find the
	// sites responsible by rebuilding without halves of them.
	fmt.Fprintf(e.log, "chimera: %s does not compile with the rewrite; bisecting its sites\n", pr.pkg.Path)
	culprits := bisect(e.schemataSites(pr), func(exclude []*mutation.Site) bool {
		_, err := e.rebuild(ctx, pr, exclude)
		return err == nil
	})
	if culprits == nil {
		e.warn("%s: the rewrite does not compile and bisection found no culprit, so all %d of its mutants go to the slow classic engine:\n%s",
			pr.pkg.Path, countRunnable(pr.sites), buildErr.Output)
		culprits = e.schemataSites(pr)
	}
	for _, s := range culprits {
		pr.fallback[s] = "the rewrite compiles under go/types but not with the compiler"
	}
	ok, err = e.rebuild(ctx, pr, nil)
	if err != nil {
		return fmt.Errorf("rebuild %s without its culprit sites: %w", pr.pkg.Path, err)
	}
	pr.hasTests = ok
	return nil
}

// rebuild rewrites the package with the current fallbacks plus exclude
// left to the classic engine, and compiles its judging and trace test
// binaries.
func (e *engine) rebuild(ctx context.Context, pr *pkgRun, exclude []*mutation.Site) (bool, error) {
	excluded := map[*mutation.Site]string{}
	for s, reason := range pr.fallback {
		excluded[s] = reason
	}
	for _, s := range exclude {
		excluded[s] = "excluded while bisecting"
	}
	rewrite := schemata.Rewrite
	if pr.noProbes {
		rewrite = schemata.RewriteWithoutProbes
	}
	res, err := rewrite(e.prog, pr.pkg, pr.rewritten(), excluded, e.maxID)
	if err != nil {
		return false, err
	}
	if exclude == nil {
		for s, reason := range res.Fallback {
			pr.fallback[s] = reason
		}
	}
	pr.overlay = res.Overlay
	build := func(bin string, files map[string][]byte) (bool, error) {
		overlay := ""
		if len(files) > 0 {
			var err error
			overlay, err = gotest.WriteOverlay(filepath.Join(e.tmp, filepath.Base(bin)+".overlay"), files)
			if err != nil {
				return false, err
			}
		}
		_ = os.Remove(bin)
		return gotest.BuildTest(ctx, pr.pkg.Dir, overlay, bin, e.cfg.Tags, e.goEnv)
	}
	var traceOK bool
	var traceErr error
	var wg sync.WaitGroup
	wg.Go(func() { traceOK, traceErr = build(pr.traceBin, res.TraceOverlay) })
	ok, err := build(pr.bin, res.Overlay)
	wg.Wait()
	if err != nil {
		return false, err
	}
	if traceErr != nil {
		return false, traceErr
	}
	if ok && traceOK && exclude == nil {
		// The first run of a new binary can wait on the OS scanning it,
		// which judging would count against the mutant's budget; the trace
		// runs only the trace binary, so run the judging one once here.
		_, _ = gotest.ListTests(ctx, pr.bin, pr.pkg.Dir)
	}
	return ok && traceOK, nil
}

// rewritten are the sites the rewrite may hold: the judged ones and the
// trace-only ones.
func (pr *pkgRun) rewritten() []*mutation.Site {
	return slices.Concat(pr.sites, pr.traceOnly)
}

// schemataSites are the package's sites currently in the rewrite.
func (e *engine) schemataSites(pr *pkgRun) []*mutation.Site {
	var out []*mutation.Site
	for _, s := range pr.rewritten() {
		if pr.fallback[s] == "" && countRunnable([]*mutation.Site{s}) > 0 {
			out = append(out, s)
		}
	}
	return out
}

func countRunnable(sites []*mutation.Site) int {
	n := 0
	for _, s := range sites {
		for _, m := range s.Mutants {
			if m.Status != mutation.NotViable {
				n++
			}
		}
	}
	return n
}

// bisect finds the candidates whose removal makes passes return true,
// where passes is told which candidates to exclude. It is group testing on
// the included set: a half that still fails on its own is searched
// further, so several culprits cost about one probe per culprit per level.
// It returns nil when excluding every candidate doesn't help.
func bisect(candidates []*mutation.Site, passes func(exclude []*mutation.Site) bool) []*mutation.Site {
	if len(candidates) == 0 || !passes(candidates) {
		return nil
	}
	without := func(set []*mutation.Site) []*mutation.Site {
		return slices.DeleteFunc(slices.Clone(candidates), func(s *mutation.Site) bool {
			return slices.Contains(set, s)
		})
	}
	// failsWith reports whether including only set, of all the
	// candidates, still fails.
	failsWith := func(set []*mutation.Site) bool {
		return !passes(without(set))
	}
	var search func(set []*mutation.Site) []*mutation.Site
	search = func(set []*mutation.Site) []*mutation.Site {
		if len(set) == 1 {
			return set
		}
		left, right := set[:len(set)/2], set[len(set)/2:]
		var found []*mutation.Site
		leftFails := failsWith(left)
		if leftFails {
			found = append(found, search(left)...)
		}
		// set fails, so when left doesn't, right must: skip that probe.
		if !leftFails || failsWith(right) {
			found = append(found, search(right)...)
		}
		return found
	}
	if !failsWith(candidates) {
		return nil
	}
	culprits := search(candidates)
	if !passes(culprits) {
		return nil
	}
	return culprits
}

func (e *engine) collectReached() {
	for _, pr := range e.runs {
		for _, s := range pr.sites {
			for _, m := range s.Mutants {
				if tests := pr.reach[m.ID]; len(tests) > 0 && m.ID != 0 {
					e.report.Reached[m.StableID] = tests
				}
			}
		}
	}
}
