package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Broderick-Westrope/chimera/internal/gotest"
	"github.com/Broderick-Westrope/chimera/internal/mutation"
	"github.com/Broderick-Westrope/chimera/internal/schemata"
)

// stageSizes are how many of the fastest reaching tests each stage adds
// before the last stage runs the rest. Most mutants die to one of the
// first few tests, and a stage that kills skips the slower tests after it.
var stageSizes = []int{3, 12}

// maxSplitStage is the largest stage whose tests are run one by one when
// they interfere with each other.
const maxSplitStage = 20

// retryMultiplier stretches the budget of a timed-out mutant that looked
// starved rather than stuck.
const retryMultiplier = 2

// attempt is one pass at judging a mutant: the first, or the retry after
// the pool drains for a mutant whose first pass timed out on low CPU.
type attempt struct {
	// multiplier stretches the tests' budgets.
	multiplier float64
	// after names how the first pass timed out ("starved" or "hung");
	// empty on the first pass.
	after string
	// bin is the test binary to run with the mutant on: a classic
	// mutant's own build, or the package's schemata binary when empty.
	// Runs with no mutant on always use the schemata binary.
	bin string
}

var firstAttempt = attempt{multiplier: 1}

type stageKind int

const (
	stagePassed stageKind = iota
	stageKilled
	stageTimedOut
	// stageRetry is a timeout worth judging again once the pool drains.
	stageRetry
	stageFlaky
	stageError
)

type stageOutcome struct {
	kind     stageKind
	killedBy string
	reason   string
	// reached is true when a run of the stage reached the mutant.
	reached bool
	// retry is how to judge again, for stageRetry.
	retry attempt
}

var runCounter atomic.Int64

// execute judges every mutant in the schemata: NOT COVERED without
// running anything if no test reaches it, otherwise by staged test runs.
func (e *engine) execute(ctx context.Context) {
	done := e.phase("execute")
	defer done()

	type job struct {
		pr *pkgRun
		m  *mutation.Mutant
	}
	var jobs []job
	for _, pr := range e.runs {
		for _, s := range pr.sites {
			if pr.fallback[s] != "" {
				continue
			}
			for _, m := range s.Mutants {
				if m.Status == mutation.NotViable {
					continue
				}
				m.Engine = mutation.EngineSchemata
				if !pr.hasTests {
					m.Status = mutation.NotCovered
					m.Reason = "the package has no tests"
					continue
				}
				if len(pr.reach[m.ID]) == 0 {
					m.Status = mutation.NotCovered
					if pr.restricted {
						m.Reason = "none of the tests it is judged with reaches it"
					}
					continue
				}
				jobs = append(jobs, job{pr, m})
			}
		}
	}
	// Start the mutants with the most test time first, so the slowest
	// aren't left running alone at the end.
	slices.SortStableFunc(jobs, func(a, b job) int {
		return int(e.budget(b.pr, b.pr.reach[b.m.ID], 1) - e.budget(a.pr, a.pr.reach[a.m.ID], 1))
	})
	fmt.Fprintf(e.log, "chimera: judging %d mutants on %d workers\n", len(jobs), e.cfg.Workers)

	var finished atomic.Int64
	progress := e.progress(len(jobs), &finished)
	defer progress()

	type retryJob struct {
		job
		at attempt
	}
	var retry []retryJob
	var retryMu sync.Mutex
	var fns []func()
	for _, j := range jobs {
		fns = append(fns, func() {
			if at, again := e.evaluate(ctx, j.pr, j.m, firstAttempt); again {
				retryMu.Lock()
				retry = append(retry, retryJob{j, at})
				retryMu.Unlock()
			}
			finished.Add(1)
		})
	}
	parallel(ctx, e.cfg.Workers, fns)

	if len(retry) > 0 && ctx.Err() == nil {
		fmt.Fprintf(e.log, "chimera: retrying %d mutants that timed out on low CPU while the machine was busy\n", len(retry))
		fns = fns[:0]
		for _, j := range retry {
			fns = append(fns, func() { e.evaluate(ctx, j.pr, j.m, j.at) })
		}
		parallel(ctx, max(1, e.cfg.Workers/2), fns)
	}
}

// progress prints a line every few seconds until the returned func runs.
func (e *engine) progress(total int, finished *atomic.Int64) func() {
	stop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				fmt.Fprintf(e.log, "chimera: %d/%d mutants judged\n", finished.Load(), total)
			}
		}
	}()
	return func() { close(stop) }
}

// evaluate judges one mutant. It returns true, with the attempt to make,
// when the mutant timed out on low CPU and should be judged again once the
// pool has drained.
func (e *engine) evaluate(ctx context.Context, pr *pkgRun, m *mutation.Mutant, at attempt) (attempt, bool) {
	start := time.Now()
	defer func() { m.Duration = time.Since(start) }()

	tests := e.order(pr, pr.reach[m.ID])
	stages := stagesOf(tests)
	m.TestsRun = nil
	reached := false
	for i, stage := range stages {
		m.TestsRun = append(m.TestsRun, stage...)
		out := e.judgeStage(ctx, pr, m.ID, stage, at)
		reached = reached || out.reached
		if i == 0 && at.after == "" {
			e.statsMu.Lock()
			e.report.StageOneTried++
			if out.kind == stageKilled {
				e.report.StageOneKilled++
			}
			e.statsMu.Unlock()
		}
		switch out.kind {
		case stagePassed:
			continue
		case stageKilled:
			m.Status = mutation.Killed
			m.KilledBy = out.killedBy
			pr.mu.Lock()
			pr.kills[out.killedBy]++
			pr.mu.Unlock()
			return attempt{}, false
		case stageTimedOut:
			m.Status = mutation.TimedOut
			m.Reason = out.reason
			return attempt{}, false
		case stageRetry:
			return out.retry, true
		case stageFlaky:
			m.Status = mutation.Flaky
			m.Reason = out.reason
			return attempt{}, false
		case stageError:
			m.Status = mutation.Flaky
			m.Reason = "could not run the tests: " + out.reason
			return attempt{}, false
		}
	}
	if !reached {
		// Every stage passed without the mutant's guard running, so no
		// run judged it. Tests traced alone may skip it when run together
		// (a sync.Once, a shared cache), so look for one that reaches it
		// alone.
		return e.judgeAlone(ctx, pr, m, tests, at)
	}
	m.Status = mutation.Lived
	return attempt{}, false
}

// stagesOf splits the ordered tests into the stages they are judged in.
func stagesOf(tests []string) [][]string {
	var stages [][]string
	rest := tests
	for _, size := range stageSizes {
		if len(rest) <= size {
			break
		}
		stages = append(stages, rest[:size])
		rest = rest[size:]
	}
	return append(stages, rest)
}

// judgeAlone runs reaching tests one at a time until one reaches the
// mutant, for a mutant no stage reached.
func (e *engine) judgeAlone(ctx context.Context, pr *pkgRun, m *mutation.Mutant, tests []string, at attempt) (attempt, bool) {
	for _, t := range tests[:min(len(tests), maxSplitStage)] {
		run := e.runStage(ctx, pr, m.ID, []string{t}, at)
		if out, done := e.settled(run, at); done {
			switch {
			case out.kind == stageRetry:
				return out.retry, true
			case out.kind == stagePassed && !run.reached:
				continue
			case out.kind == stagePassed:
				m.Status = mutation.Lived
			case out.kind == stageTimedOut:
				m.Status = mutation.TimedOut
				m.Reason = out.reason
			default:
				m.Status = mutation.Flaky
				m.Reason = out.reason
			}
			return attempt{}, false
		}
		if !run.reached {
			continue
		}
		again := e.runStage(ctx, pr, m.ID, []string{t}, at)
		if !again.res.Passed && !again.res.TimedOut && again.res.Err == nil && again.reached && e.baseline(ctx, pr, []string{t}) {
			m.Status = mutation.Killed
			m.KilledBy = t
			return attempt{}, false
		}
	}
	m.Status = mutation.NotCovered
	m.Reason = "the tests that reached it while tracing didn't reach it again"
	return attempt{}, false
}

// order sorts the tests to try: cheapest per kill first. A test's cost is
// its traced duration divided by one plus the mutants it has killed so
// far, so a slow test that keeps killing moves ahead of fast ones that
// never do.
func (e *engine) order(pr *pkgRun, reach []string) []string {
	tests := slices.Clone(reach)
	pr.mu.Lock()
	score := make(map[string]float64, len(tests))
	for _, t := range tests {
		score[t] = float64(pr.duration[t]) / float64(1+pr.kills[t])
	}
	pr.mu.Unlock()
	slices.SortStableFunc(tests, func(a, b string) int {
		switch {
		case score[a] < score[b]:
			return -1
		case score[a] > score[b]:
			return 1
		}
		return strings.Compare(a, b)
	})
	return tests
}

type stageRun struct {
	res     gotest.Result
	reached bool
}

// budget is how long a run of the tests may take: a multiple of their
// traced durations added up.
func (e *engine) budget(pr *pkgRun, tests []string, multiplier float64) time.Duration {
	var sum time.Duration
	for _, t := range tests {
		sum += pr.duration[t]
	}
	return time.Duration(multiplier*e.cfg.TimeoutCoefficient*float64(sum)) + 2*time.Second
}

// runStage runs the tests against the binary with mutant id on (0 for
// none) and reports whether the mutant's guard ran.
func (e *engine) runStage(ctx context.Context, pr *pkgRun, id int, tests []string, at attempt) stageRun {
	timeout := e.budget(pr, tests, at.multiplier)
	reachedFile := filepath.Join(e.tmp, "reached-"+strconv.FormatInt(runCounter.Add(1), 10))
	defer os.Remove(reachedFile)
	env := append([]string{schemata.EnvReached + "=" + reachedFile}, e.procEnv...)
	if id != 0 {
		env = append(env, schemata.EnvMutant+"="+strconv.Itoa(id))
	}
	bin := pr.bin
	if at.bin != "" && id != 0 {
		bin = at.bin
	}
	res := gotest.Exec(ctx, pr.pkg.Dir, timeout, env, bin,
		"-test.run="+gotest.RunPattern(tests), "-test.count=1", "-test.failfast", "-test.paniconexit0",
		"-test.timeout="+(timeout+30*time.Second).String())
	_, err := os.Stat(reachedFile)
	return stageRun{res: res, reached: err == nil}
}

// judgeStage runs one stage and confirms any kill before trusting it: the
// failure must repeat, and the same tests must pass with no mutant on.
// Tests that interfere with each other are split up and run alone.
func (e *engine) judgeStage(ctx context.Context, pr *pkgRun, id int, tests []string, at attempt) stageOutcome {
	first := e.runStage(ctx, pr, id, tests, at)
	if out, done := e.settled(first, at); done {
		return out
	}
	// The cheap confirmation: the first failing test, run alone with the
	// mutant on, fails again and reaches it, and passes alone with no
	// mutant on.
	if killer := first.res.FirstFail; killer != "" && slices.Contains(tests, killer) {
		alone := e.runStage(ctx, pr, id, []string{killer}, at)
		if !alone.res.Passed && !alone.res.TimedOut && alone.res.Err == nil && alone.reached && e.baseline(ctx, pr, []string{killer}) {
			return stageOutcome{kind: stageKilled, killedBy: killer, reached: true}
		}
	}
	second := e.runStage(ctx, pr, id, tests, at)
	if out, done := e.settled(second, at); done {
		// The first failure didn't repeat, so it was a flake.
		return out
	}
	killedBy := first.res.FirstFail
	if killedBy == "" {
		killedBy = second.res.FirstFail
	}
	if first.reached || second.reached {
		if e.baseline(ctx, pr, tests) {
			return stageOutcome{kind: stageKilled, killedBy: killedBy, reached: true}
		}
	}

	// Either the tests fail together even with no mutant on, or failfast
	// stopped before any test reached the mutant. Split them up.
	if len(tests) == 1 {
		return stageOutcome{kind: stageFlaky, reason: tests[0] + " fails with the mutant but never reaches it"}
	}
	return e.judgeSplit(ctx, pr, id, tests, at)
}

// judgeSplit judges a stage whose tests can't be judged together: in
// chunks when there are many, then one test at a time. A chunk or test
// kills the mutant only if it fails twice with the mutant on, reaches it,
// and passes with no mutant on.
func (e *engine) judgeSplit(ctx context.Context, pr *pkgRun, id int, tests []string, at attempt) stageOutcome {
	size := 1
	if len(tests) > maxSplitStage {
		size = maxSplitStage
	}
	reached := false
	for chunk := range slices.Chunk(tests, size) {
		run := e.runStage(ctx, pr, id, chunk, at)
		reached = reached || run.reached
		if out, done := e.settled(run, at); done {
			if out.kind == stagePassed {
				continue
			}
			return out
		}
		if run.reached {
			again := e.runStage(ctx, pr, id, chunk, at)
			if !again.res.Passed && !again.res.TimedOut && again.res.Err == nil && e.baseline(ctx, pr, chunk) {
				killedBy := run.res.FirstFail
				if len(chunk) == 1 {
					killedBy = chunk[0]
				}
				return stageOutcome{kind: stageKilled, killedBy: killedBy, reached: true}
			}
		}
		if len(chunk) > 1 {
			out := e.judgeSplit(ctx, pr, id, chunk, at)
			reached = reached || out.reached
			if out.kind != stagePassed {
				return out
			}
		}
	}
	return stageOutcome{kind: stagePassed, reached: reached}
}

// settled turns a run that passed or timed out into an outcome. A failure
// is left to the caller, which must confirm it. A first timeout on low CPU
// is judged again once the pool drains: with twice the budget when the
// process was starved, and with the same budget when it barely ran, which
// is a deadlock or a process the saturated machine never scheduled.
func (e *engine) settled(run stageRun, at attempt) (stageOutcome, bool) {
	res := run.res
	switch {
	case res.Err != nil:
		return stageOutcome{kind: stageError, reason: res.Err.Error()}, true
	case res.NoTests:
		return stageOutcome{kind: stageError, reason: "the stage ran no tests"}, true
	case res.Passed:
		return stageOutcome{kind: stagePassed, reached: run.reached}, true
	case res.TimedOut:
		switch {
		case res.Spinning:
			return stageOutcome{kind: stageTimedOut, reason: timeoutReason(res, "spinning, so it used most of its time on the CPU")}, true
		case at.after == "" && res.Hung:
			return stageOutcome{kind: stageRetry, retry: attempt{multiplier: at.multiplier, after: "hung", bin: at.bin}}, true
		case at.after == "":
			return stageOutcome{kind: stageRetry, retry: attempt{multiplier: retryMultiplier * at.multiplier, after: "starved", bin: at.bin}}, true
		}
		return stageOutcome{kind: stageTimedOut, reason: timeoutReason(res, retriedRule(res, at))}, true
	}
	return stageOutcome{}, false
}

// retriedRule says why a retried mutant timed out for good, from how its
// first pass and its retry ended.
func retriedRule(res gotest.Result, at attempt) string {
	switch {
	case at.after == "hung" && res.Hung:
		return "hung twice, so it used almost no CPU on a retry with the same budget too, as a deadlock does"
	case at.after == "hung":
		return "hung, then timed out again on a retry with the same budget"
	case res.Hung:
		return fmt.Sprintf("starved, then hung on a retry with %gx the budget", at.multiplier)
	}
	return fmt.Sprintf("starved, then timed out again with %gx the budget", at.multiplier)
}

// timeoutReason says how long a timed-out run took, how much of that was
// CPU, and the rule that ended it.
func timeoutReason(res gotest.Result, rule string) string {
	share := 0
	if res.Wall > 0 {
		share = int(100 * res.CPU / res.Wall)
	}
	return fmt.Sprintf("ran past %s with %s of CPU (%d%%): %s", res.Wall.Round(time.Millisecond), res.CPU.Round(time.Millisecond), share, rule)
}

// baseline reports whether the tests pass together with no mutant on,
// once per set of tests. A failure is tried once more before it counts, so
// one slow moment can't mark a set of tests as failing for the whole run.
func (e *engine) baseline(ctx context.Context, pr *pkgRun, tests []string) bool {
	sorted := slices.Sorted(slices.Values(tests))
	key := strings.Join(sorted, "|")
	pr.mu.Lock()
	passed, known := pr.baselineOff[key]
	pr.mu.Unlock()
	if known {
		return passed
	}
	baselineAttempt := attempt{multiplier: 2}
	passed = e.runStage(ctx, pr, 0, sorted, baselineAttempt).res.Passed || e.runStage(ctx, pr, 0, sorted, baselineAttempt).res.Passed
	pr.mu.Lock()
	pr.baselineOff[key] = passed
	pr.mu.Unlock()
	return passed
}
