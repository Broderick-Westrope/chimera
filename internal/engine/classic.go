package engine

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Broderick-Westrope/chimera/internal/gotest"
	"github.com/Broderick-Westrope/chimera/internal/mutation"
)

// classicCompileAllowance is added to a classic run's budget, since every
// classic run compiles the package.
const classicCompileAllowance = 2 * time.Minute

// classic judges the mutants of sites the rewrite couldn't express by
// rebuilding the package with each one, like gremlins does.
func (e *engine) classic(ctx context.Context) {
	type job struct {
		pr *pkgRun
		m  *mutation.Mutant
	}
	var jobs []job
	for _, pr := range e.runs {
		for _, s := range pr.sites {
			reason := pr.fallback[s]
			if reason == "" {
				continue
			}
			for _, m := range s.Mutants {
				if m.Status == mutation.NotViable {
					continue
				}
				m.Engine = mutation.EngineClassic
				m.Reason = reason
				if !pr.hasTests {
					m.Status = mutation.NotCovered
					m.Reason = "the package has no tests"
					continue
				}
				if pr.restricted && len(pr.judgeTests) == 0 {
					m.Status = mutation.NotCovered
					m.Reason = "it is judged with no tests"
					continue
				}
				jobs = append(jobs, job{pr, m})
			}
		}
	}
	if len(jobs) == 0 {
		return
	}
	done := e.phase(fmt.Sprintf("classic engine (%d mutants)", len(jobs)))
	defer done()
	var fns []func()
	for _, j := range jobs {
		fns = append(fns, func() {
			start := time.Now()
			// nil runs every test; a restricted package runs only its
			// judging tests.
			j.m.Status = e.classicJudge(ctx, j.pr, j.m, j.pr.judgeTests)
			j.m.Duration = time.Since(start)
		})
	}
	parallel(ctx, max(1, e.cfg.Workers/2), fns)
}

// confirm runs each surviving mutant's Config.ConfirmedBy test alone against
// it, with the same confirmation as a staged kill, so a kill another run
// saw isn't called lost just because this run's stages missed it.
func (e *engine) confirm(ctx context.Context) {
	if len(e.cfg.ConfirmedBy) == 0 {
		return
	}
	var fns []func()
	for _, pr := range e.runs {
		if !pr.hasTests {
			continue
		}
		for _, s := range pr.sites {
			for _, m := range s.Mutants {
				test := e.cfg.ConfirmedBy[m.StableID]
				if test == "" || !slices.Contains(pr.tests, test) || (m.Status != mutation.Lived && m.Status != mutation.NotCovered) {
					continue
				}
				fns = append(fns, func() {
					if m.Engine == mutation.EngineClassic {
						m2 := *m
						if e.classicJudge(ctx, pr, &m2, []string{test}) == mutation.Killed {
							m.Status = mutation.Killed
							m.KilledBy = test
						}
						return
					}
					if out := e.judgeStage(ctx, pr, m.ID, []string{test}, firstAttempt); out.kind == stageKilled {
						m.Status = mutation.Killed
						m.KilledBy = test
					}
				})
			}
		}
	}
	if len(fns) == 0 {
		return
	}
	done := e.phase(fmt.Sprintf("confirm (%d mutants)", len(fns)))
	defer done()
	parallel(ctx, e.cfg.Workers, fns)
}

// classicJudge rebuilds the package with only this mutant applied and runs
// the tests (all of them when tests is nil). A kill is confirmed by
// repeating it.
func (e *engine) classicJudge(ctx context.Context, pr *pkgRun, m *mutation.Mutant, tests []string) mutation.Status {
	dir := filepath.Join(e.tmp, "classic-"+strconv.FormatInt(runCounter.Add(1), 10))
	overlay, err := gotest.WriteOverlay(dir, map[string][]byte{m.Site.File.Path: m.MutatedSource()})
	if err != nil {
		m.Reason = err.Error()
		return mutation.Flaky
	}
	testBudget := e.budget(pr, tests, 1)
	if tests == nil {
		testBudget = e.budget(pr, pr.tests, 1)
	}
	// go test's own -timeout fails a mutant that hangs, like the schemata
	// engine's timeout; the process deadline only backstops the build.
	budget := classicCompileAllowance + testBudget
	args := []string{"test", "-count=1", "-vet=off", "-failfast", "-timeout", testBudget.String(), "-overlay", overlay}
	if e.cfg.Tags != "" {
		args = append(args, "-tags", e.cfg.Tags)
	}
	if tests != nil {
		args = append(args, "-run", gotest.RunPattern(tests))
	}
	args = append(args, ".")
	// Each rebuild keeps what it compiles in its own directory, removed
	// when the mutant is judged, so the run's scratch doesn't grow with
	// every mutant.
	defer os.RemoveAll(dir)
	env := e.procEnv
	if e.buildCache != nil {
		env = append(slices.Clip(e.procEnv), e.buildCache.under(filepath.Join(dir, "gocache")).env()...)
	}
	run := func() gotest.Result {
		return gotest.Exec(ctx, pr.pkg.Dir, budget, env, "go", args...)
	}
	res := run()
	if res.Err == nil && res.BuildFailed {
		status, reason := buildFailure(res.Output)
		if status != mutation.NotViable {
			// A build that fails without a compile error is the machine,
			// not the mutant (a full disk, a killed compiler), so try once
			// more.
			res = run()
			if res.BuildFailed {
				status, reason = buildFailure(res.Output)
			}
		}
		if res.BuildFailed {
			m.Reason = reason
			return status
		}
	}
	switch {
	case res.Err != nil:
		m.Reason = res.Err.Error()
		return mutation.Flaky
	case res.Passed:
		return mutation.Lived
	case res.TimedOut:
		rule := "the classic engine doesn't retry a timeout"
		switch {
		case res.Spinning:
			rule = "spinning, so it used most of its time on the CPU; " + rule
		case res.Hung:
			rule = "it used almost no CPU; " + rule
		}
		m.Reason = timeoutReason(res, rule)
		return mutation.TimedOut
	}
	if !failedATest(res) {
		m.Reason = "go test failed without a test failing: " + tail(res.Output, 5)
		return mutation.Flaky
	}
	m.KilledBy = res.FirstFail
	if again := run(); again.Passed {
		m.Reason = "the classic engine's kill did not repeat"
		return mutation.Flaky
	}
	return mutation.Killed
}

// verify re-judges a stratified sample of schemata mutants with the classic
// engine. Any mutant the engines disagree on after a second classic run is
// reported, and fails the run.
func (e *engine) verify(ctx context.Context) {
	type candidate struct {
		pr *pkgRun
		m  *mutation.Mutant
	}
	var pool []candidate
	for _, pr := range e.runs {
		for _, s := range pr.sites {
			for _, m := range s.Mutants {
				if m.Engine != mutation.EngineSchemata || !pr.hasTests {
					continue
				}
				switch m.Status {
				case mutation.Killed, mutation.TimedOut, mutation.Lived, mutation.NotCovered:
					pool = append(pool, candidate{pr, m})
				}
			}
		}
	}
	rng := rand.New(rand.NewPCG(uint64(e.cfg.VerifySeed), 0x6368696d657261))
	rng.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })

	// One per operator and form first, then the rest at random.
	var sample []candidate
	strata := map[string]bool{}
	for _, c := range pool {
		key := c.m.Operator.String() + "/" + c.m.Form
		if !strata[key] && len(sample) < e.cfg.Verify {
			strata[key] = true
			sample = append(sample, c)
		}
	}
	for _, c := range pool {
		if len(sample) >= e.cfg.Verify {
			break
		}
		if !slices.ContainsFunc(sample, func(s candidate) bool { return s.m == c.m }) {
			sample = append(sample, c)
		}
	}
	sort.Slice(sample, func(i, j int) bool { return sample[i].m.ID < sample[j].m.ID })

	done := e.phase(fmt.Sprintf("verify (%d mutants)", len(sample)))
	defer done()
	var mu sync.Mutex
	var fns []func()
	for _, c := range sample {
		fns = append(fns, func() {
			// A NOT COVERED or LIVED verdict rests on the trace's reach, so
			// those run the whole suite to check the reach too.
			var tests []string
			if c.m.Status.Detected() {
				tests = c.pr.reach[c.m.ID]
			}
			// classicJudge records its own reason and killer; keep the
			// schemata verdict's.
			probe := *c.m
			got := e.classicJudge(ctx, c.pr, &probe, tests)
			if got.Detected() != c.m.Status.Detected() && got != mutation.Flaky {
				got = e.classicJudge(ctx, c.pr, &probe, tests)
			}
			if got == mutation.Flaky {
				e.warn("%s: the classic engine couldn't judge it, so it wasn't verified: %s", c.m.StableID, probe.Reason)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			e.report.Verified++
			if got.Detected() != c.m.Status.Detected() {
				e.report.Disagreements = append(e.report.Disagreements, Disagreement{Mutant: c.m, Schemata: c.m.Status, Classic: got})
			}
		})
	}
	parallel(ctx, max(1, e.cfg.Workers/2), fns)
}

// measureOverhead times each package's whole suite as written and as
// rewritten, to show what the guards cost.
func (e *engine) measureOverhead(ctx context.Context) {
	done := e.phase("overhead")
	defer done()
	for i, pr := range e.runs {
		if !pr.hasTests {
			continue
		}
		orig := filepath.Join(e.tmp, fmt.Sprintf("orig%d.test", i))
		if ok, err := gotest.BuildTest(ctx, pr.pkg.Dir, "", orig, e.cfg.Tags, e.goEnv); err != nil || !ok {
			e.warn("could not build %s without the rewrite to measure overhead: %v", pr.pkg.Path, err)
			continue
		}
		timeSuite := func(bin string) time.Duration {
			res := gotest.Exec(ctx, pr.pkg.Dir, traceTimeout, nil, bin, "-test.count=1", "-test.paniconexit0")
			return res.Wall
		}
		// Warm both binaries once so the first run's page faults and any
		// OS binary scan don't count against either.
		timeSuite(orig)
		timeSuite(pr.bin)
		e.report.Overheads = append(e.report.Overheads, Overhead{
			Pkg:       pr.pkg.Path,
			Original:  timeSuite(orig),
			Rewritten: timeSuite(pr.bin),
		})
	}
}

// failedATest reports whether go test's output shows a test failing or the
// test binary dying, as opposed to the go command failing for another
// reason such as a module download.
func failedATest(res gotest.Result) bool {
	if res.FirstFail != "" {
		return true
	}
	for _, marker := range []string{"panic: ", "\nFAIL\t", "\nFAIL\n", "signal: "} {
		if strings.Contains(res.Output, marker) {
			return true
		}
	}
	return false
}

// compileDiagnostic matches a line where the compiler reports an error in
// a file.
var compileDiagnostic = regexp.MustCompile(`(?m)^\S*\.go:\d+:\d+: .*$`)

// buildFailure says what a failed classic build means. The package builds
// without the mutant, so any compile error is the mutant's, even one in
// another file (a constant it changed may size an array there): NOT VIABLE.
// A failure with no compile error is the machine's, so nothing judged the
// mutant: FLAKY.
func buildFailure(output string) (mutation.Status, string) {
	if line := compileDiagnostic.FindString(output); line != "" {
		return mutation.NotViable, "the mutant does not compile: " + strings.TrimSpace(line)
	}
	return mutation.Flaky, "the build failed without a compile error: " + tail(output, 5)
}
