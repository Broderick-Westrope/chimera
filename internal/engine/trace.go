package engine

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Broderick-Westrope/chimera/internal/gotest"
	"github.com/Broderick-Westrope/chimera/internal/mutation"
	"github.com/Broderick-Westrope/chimera/internal/schemata"
)

// traceTimeout bounds one test's traced run; it only stops a test that
// hangs with no mutant on.
const traceTimeout = 10 * time.Minute

type traceResult struct {
	res   gotest.Result
	ids   []int
	facts map[int]testFacts
}

// testFacts is what one test's trace saw of one mutant besides reach.
type testFacts uint8

const (
	factInfected testFacts = 1 << iota
	factUndecidable
	factTrue
	factFalse
	// factDecidedTrue and factDecidedFalse are a negation mutant's
	// condition, on the left of && or ||, going that way when the right
	// operand let it decide the result.
	factDecidedTrue
	factDecidedFalse
)

// String spells the facts with the runtime's letters, for the cache.
func (f testFacts) String() string {
	var b strings.Builder
	for i, c := range schemata.FactKinds {
		if f&(1<<i) != 0 {
			b.WriteRune(c)
		}
	}
	return b.String()
}

func parseFacts(s string) testFacts {
	var f testFacts
	for _, c := range s {
		if i := strings.IndexRune(schemata.FactKinds, c); i >= 0 {
			f |= 1 << i
		}
	}
	return f
}

// trace runs every test of every package alone against the rewritten
// binary, recording the mutants each reaches and how long it takes.
func (e *engine) trace(ctx context.Context) error {
	done := e.phase("trace")
	defer done()

	type job struct {
		pr   *pkgRun
		test string
	}
	var jobs []job
	for _, pr := range e.runs {
		pr.reach = map[int][]string{}
		pr.duration = map[string]time.Duration{}
		pr.traced = map[string]bool{}
		pr.facts = map[int]map[string]testFacts{}
		pr.setup = map[int]testFacts{}
		pr.setupReach = map[int]bool{}
		if !pr.hasTests {
			continue
		}
		tests, err := gotest.ListTests(ctx, pr.traceBin, pr.pkg.Dir)
		if err != nil {
			return err
		}
		pr.tests = tests
		for _, t := range e.testsToTrace(pr) {
			jobs = append(jobs, job{pr, t})
		}
	}
	fmt.Fprintf(e.log, "chimera: tracing %d tests\n", len(jobs))

	var mu sync.Mutex
	var fns []func()
	for i, pr := range e.runs {
		if !pr.hasTests {
			continue
		}
		fns = append(fns, func() {
			reach, facts := e.traceSetup(ctx, pr, i)
			mu.Lock()
			defer mu.Unlock()
			pr.setupReach = reach
			pr.setup = facts
		})
	}
	for i, j := range jobs {
		fns = append(fns, func() {
			tr := e.traceTest(ctx, j.pr, j.test, i)
			mu.Lock()
			defer mu.Unlock()
			e.recordTrace(j.pr, j.test, tr)
		})
	}
	parallel(ctx, e.cfg.Workers, fns)
	if ctx.Err() != nil {
		return ctx.Err()
	}

	for _, pr := range e.runs {
		if err := e.triageFailures(ctx, pr); err != nil {
			return err
		}
		if pr.hasTests {
			e.report.Tests[pr.pkg.Path] = pr.tests
			times := map[string]time.Duration{}
			for _, t := range pr.tests {
				times[t] = pr.duration[t]
			}
			e.report.TestTime[pr.pkg.Path] = times
		}
	}
	return nil
}

func (e *engine) recordTrace(pr *pkgRun, test string, tr traceResult) {
	pr.duration[test] = tr.res.Wall
	if !tr.res.Passed || tr.res.Err != nil {
		pr.failed = append(pr.failed, test)
		return
	}
	pr.traced[test] = true
	for _, id := range tr.ids {
		if !slices.Contains(pr.reach[id], test) {
			pr.reach[id] = append(pr.reach[id], test)
		}
	}
	for id, f := range tr.facts {
		pr.addFacts(id, test, f)
	}
}

func (pr *pkgRun) addFacts(id int, test string, f testFacts) {
	if pr.facts[id] == nil {
		pr.facts[id] = map[string]testFacts{}
	}
	pr.facts[id][test] |= f
}

func (e *engine) traceTest(ctx context.Context, pr *pkgRun, test string, n int) traceResult {
	file := filepath.Join(e.tmp, fmt.Sprintf("trace-%d-%d", n, time.Now().UnixNano()))
	defer os.Remove(file)
	env := append([]string{schemata.EnvTrace + "=" + file}, e.procEnv...)
	res := gotest.Exec(ctx, pr.pkg.Dir, traceTimeout, env,
		pr.traceBin, "-test.run="+gotest.RunPattern([]string{test}), "-test.count=1", "-test.paniconexit0",
		"-test.timeout="+(traceTimeout+time.Minute).String())
	if res.NoTests {
		res.Passed = false
		res.Err = fmt.Errorf("test %s ran nothing", test)
	}
	ids, facts := e.readTraceOf(pr, test, file)
	return traceResult{res: res, ids: ids, facts: facts}
}

// traceSetup runs the package's setup, init and TestMain, with no tests,
// to learn which mutants and facts every test's trace inherits from it. The
// binary warns that it ran no tests, which here is the point.
func (e *engine) traceSetup(ctx context.Context, pr *pkgRun, n int) (map[int]bool, map[int]testFacts) {
	file := filepath.Join(e.tmp, fmt.Sprintf("setup-%d-%d", n, time.Now().UnixNano()))
	defer os.Remove(file)
	env := append([]string{schemata.EnvTrace + "=" + file}, e.procEnv...)
	res := gotest.Exec(ctx, pr.pkg.Dir, traceTimeout, env, pr.traceBin, "-test.run=^$", "-test.count=1")
	switch {
	case ctx.Err() != nil:
	case res.Err != nil:
		e.warn("%s: package setup could not be traced, so gaps may credit tests with what it does: %v", pr.pkg.Path, res.Err)
	case res.TimedOut:
		e.warn("%s: package setup timed out while tracing, so gaps may credit tests with what it does", pr.pkg.Path)
	case !res.Passed:
		e.warn("%s: package setup failed while tracing, so gaps may credit tests with what it does:\n%s", pr.pkg.Path, tail(res.Output, 10))
	}
	ids, facts := e.readTraceOf(pr, "package setup", file)
	reach := map[int]bool{}
	for _, id := range ids {
		reach[id] = true
	}
	return reach, facts
}

// readTrace reads a trace file: a bare ID for each mutant reached, and
// "<kind> <id>" for each other fact. It counts the lines it couldn't read,
// such as one cut short when the process was killed.
func readTrace(path string) ([]int, map[int]testFacts, int) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, 0
	}
	defer f.Close()
	var ids []int
	facts := map[int]testFacts{}
	malformed := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		kind, rest, isFact := strings.Cut(line, " ")
		if !isFact {
			id, err := strconv.Atoi(line)
			if err != nil {
				malformed++
				continue
			}
			ids = append(ids, id)
			continue
		}
		id, err := strconv.Atoi(rest)
		fact := parseFacts(kind)
		if err != nil || fact == 0 {
			malformed++
			continue
		}
		facts[id] |= fact
	}
	return ids, facts, malformed
}

// readTraceOf reads the trace file of one process, warning about lines it
// couldn't read.
func (e *engine) readTraceOf(pr *pkgRun, what, path string) ([]int, map[int]testFacts) {
	ids, facts, malformed := readTrace(path)
	if malformed > 0 {
		e.warn("%s: %d unreadable lines in the trace of %s, so its reach and gaps may be incomplete", pr.pkg.Path, malformed, what)
	}
	return ids, facts
}

// retraceWithoutProbes rebuilds a package whose rewrite breaks test without
// the classic sites' probes, and reports whether that fixed it. It puts the
// probes back when it didn't, and tries once per package.
func (e *engine) retraceWithoutProbes(ctx context.Context, pr *pkgRun, test string, i int) (bool, error) {
	if len(pr.fallback) == 0 || pr.probesCleared {
		return false, nil
	}
	pr.probesCleared = true
	pr.noProbes = true
	if _, err := e.rebuild(ctx, pr, nil); err == nil {
		if tr := e.traceTest(ctx, pr, test, 4_000_000+i); tr.res.Passed {
			e.warn("%s: probes made %s fail, so its classic mutants are judged with the whole suite", pr.pkg.Path, test)
			e.recordTrace(pr, test, tr)
			return true, nil
		}
	}
	pr.noProbes = false
	if _, err := e.rebuild(ctx, pr, nil); err != nil {
		return false, fmt.Errorf("rebuild %s with its probes again: %w", pr.pkg.Path, err)
	}
	return false, nil
}

// triageFailures decides what a test that failed in the trace means. A
// flake is re-traced. A test that also fails without the rewrite stops the
// run (or is dropped with --skip-failing-tests). A test the rewrite broke
// has its culprit sites found and sent to the classic engine.
func (e *engine) triageFailures(ctx context.Context, pr *pkgRun) error {
	failed := pr.failed
	pr.failed = nil
	for i, test := range failed {
		tr := e.traceTest(ctx, pr, test, 1_000_000+i)
		if tr.res.Passed {
			e.recordTrace(pr, test, tr)
			continue
		}
		args := []string{"test", "-count=1", "-vet=off", "-run", gotest.RunPattern([]string{test})}
		if e.cfg.Tags != "" {
			args = append(args, "-tags", e.cfg.Tags)
		}
		orig := gotest.Exec(ctx, pr.pkg.Dir, traceTimeout, e.procEnv, "go", append(args, ".")...)
		if !orig.Passed {
			if e.cfg.SkipFailingTests {
				e.warn("%s: %s fails without any mutant, so it was left out", pr.pkg.Path, test)
				e.statsMu.Lock()
				e.report.LeftOut[pr.pkg.Path] = append(e.report.LeftOut[pr.pkg.Path], test)
				e.statsMu.Unlock()
				pr.tests = slices.DeleteFunc(pr.tests, func(t string) bool { return t == test })
				continue
			}
			return fmt.Errorf("%s: %s fails without any mutant, so no verdict could be trusted (fix it, or pass --skip-failing-tests):\n%s",
				pr.pkg.Path, test, tail(orig.Output, 40))
		}

		if !pr.noProbes {
			fixed, err := e.retraceWithoutProbes(ctx, pr, test, i)
			if err != nil {
				return err
			}
			if fixed {
				continue
			}
		}
		reached := map[int]bool{}
		for _, id := range tr.ids {
			reached[id] = true
		}
		var candidates []*mutation.Site
		for _, s := range e.schemataSites(pr) {
			for _, m := range s.Mutants {
				if reached[m.ID] {
					candidates = append(candidates, s)
					break
				}
			}
		}
		if len(candidates) == 0 {
			candidates = e.schemataSites(pr)
		}
		fmt.Fprintf(e.log, "chimera: %s: the rewrite breaks %s; bisecting %d sites\n", pr.pkg.Path, test, len(candidates))
		culprits := bisect(candidates, func(exclude []*mutation.Site) bool {
			if _, err := e.rebuild(ctx, pr, exclude); err != nil {
				return false
			}
			return e.traceTest(ctx, pr, test, 2_000_000).res.Passed
		})
		if culprits == nil {
			e.warn("%s: the rewrite breaks %s and bisection found no culprit, so the %d sites it reaches go to the classic engine", pr.pkg.Path, test, len(candidates))
			culprits = candidates
		}
		for _, s := range culprits {
			pr.fallback[s] = "the rewrite made " + test + " fail with no mutant on"
		}
		if _, err := e.rebuild(ctx, pr, nil); err != nil {
			return fmt.Errorf("rebuild %s without the sites that broke %s: %w", pr.pkg.Path, test, err)
		}
		tr = e.traceTest(ctx, pr, test, 3_000_000+i)
		if !tr.res.Passed {
			return fmt.Errorf("%s: %s still fails after removing the sites that broke it:\n%s", pr.pkg.Path, test, tail(tr.res.Output, 40))
		}
		e.recordTrace(pr, test, tr)
	}
	return nil
}

func tail(s string, lines int) string {
	parts := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(parts) > lines {
		parts = parts[len(parts)-lines:]
	}
	return strings.Join(parts, "\n")
}

// testsToTrace is every test, or for --mutant with a usable cache only the
// new and changed tests; the tests the last run saw reach the mutant are
// recorded from the cache without running.
func (e *engine) testsToTrace(pr *pkgRun) []string {
	if e.cfg.Mutant == "" || e.cache == nil {
		return pr.tests
	}
	var m *mutation.Mutant
	for _, s := range pr.sites {
		if len(s.Mutants) > 0 {
			m = s.Mutants[0]
		}
	}
	if m == nil {
		return pr.tests
	}
	cached, ok := e.cache.reachFor(pr.pkg, m.StableID, pr.tests)
	if !ok {
		fmt.Fprintf(e.log, "chimera: the package changed since the last run, so every test is traced\n")
		return pr.tests
	}
	for t, d := range cached.reached {
		pr.traced[t] = true
		pr.duration[t] = d
		pr.reach[m.ID] = append(pr.reach[m.ID], t)
		if f := cached.facts[t]; f != 0 {
			pr.addFacts(m.ID, t, f)
		}
	}
	fmt.Fprintf(e.log, "chimera: %d tests reach the mutant per the last run; tracing %d new or changed tests\n", len(cached.reached), len(cached.retrace))
	return cached.retrace
}

// restrictJudging narrows the reach of each package Config.JudgeTests names
// to those tests, so the stages judge its mutants with them alone and a
// mutant none of them reaches is left unjudged.
func (e *engine) restrictJudging() {
	for _, pr := range e.runs {
		tests, ok := e.cfg.JudgeTests[pr.pkg.Path]
		if !ok || !pr.hasTests {
			continue
		}
		pr.restricted = true
		pr.judgeTests = slices.DeleteFunc(slices.Clone(tests), func(t string) bool { return !slices.Contains(pr.tests, t) })
		total := 0
		reached := 0
		for _, s := range pr.sites {
			for _, m := range s.Mutants {
				if m.Status == mutation.NotViable {
					continue
				}
				total++
				pr.reach[m.ID] = slices.DeleteFunc(pr.reach[m.ID], func(t string) bool { return !slices.Contains(pr.judgeTests, t) })
				if len(pr.reach[m.ID]) > 0 {
					reached++
				}
			}
		}
		fmt.Fprintf(e.log, "chimera: %s: judging with %d of its %d tests, which reach %d of its %d mutants\n", pr.pkg.Path, len(pr.judgeTests), len(pr.tests), reached, total)
	}
}
