package ratchet_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Broderick-Westrope/chimera/internal/engine"
	"github.com/Broderick-Westrope/chimera/internal/mutation"
	"github.com/Broderick-Westrope/chimera/internal/ratchet"
)

const clampGo = `package clamp

// Clamp limits x to at most 10.
func Clamp(x int) int {
	if x > 10 {
		return 11
	}
	return x
}
`

const clampTest = `package clamp

import "testing"

func TestSmall(t *testing.T) {
	if got := Clamp(3); got != 3 {
		t.Errorf("Clamp(3) = %d, want 3", got)
	}
}
`

const largeTest = `package clamp

import "testing"

func TestLarge(t *testing.T) {
	if got := Clamp(20); got != 10 {
		t.Errorf("Clamp(20) = %d, want 10", got)
	}
}
`

func TestFixWithItsRegressionTestPasses(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a module copy twice")
	}
	repo := newModule(t, map[string]string{"clamp/clamp.go": clampGo, "clamp/clamp_test.go": clampTest})
	replace(t, repo, "clamp/clamp.go", "return 11", "return 10")
	write(t, repo, "clamp/large_test.go", largeTest)
	commit(t, repo)
	rep := failToPass(t, repo)
	f := rep.FailToPass
	if f == nil || f.Untested {
		t.Fatalf("fail-to-pass = %+v, want a tested change", f)
	}
	if got := regressionTests(f, "example.com/f2p/clamp"); !slices.Equal(got, []string{"TestLarge"}) {
		t.Errorf("regression tests = %v, want [TestLarge]", got)
	}
	if !slices.Equal(f.Changed, []string{"clamp/clamp.go"}) {
		t.Errorf("changed = %v, want [clamp/clamp.go]", f.Changed)
	}
	if rep.Failed() {
		t.Error("the run failed")
	}
}

func TestFixWithoutATestFails(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a module copy")
	}
	repo := newModule(t, map[string]string{"clamp/clamp.go": clampGo, "clamp/clamp_test.go": clampTest})
	replace(t, repo, "clamp/clamp.go", "return 11", "return 10")
	commit(t, repo)
	rep := failToPass(t, repo)
	if f := rep.FailToPass; f == nil || !f.Untested {
		t.Fatalf("fail-to-pass = %+v, want an untested change", f)
	}
	if !rep.Failed() {
		t.Error("the run didn't fail")
	}
}

func TestRegressionTestInAnotherPackagePasses(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a module copy twice")
	}
	repo := newModule(t, map[string]string{"clamp/clamp.go": clampGo, "clamp/clamp_test.go": clampTest})
	replace(t, repo, "clamp/clamp.go", "return 11", "return 10")
	write(t, repo, "integration/clamp_test.go", "package integration_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/f2p/clamp\"\n)\n\nfunc TestClampsLarge(t *testing.T) {\n\tif got := clamp.Clamp(20); got != 10 {\n\t\tt.Errorf(\"Clamp(20) = %d, want 10\", got)\n\t}\n}\n")
	commit(t, repo)
	f := failToPass(t, repo).FailToPass
	if f.Untested {
		t.Fatalf("fail-to-pass = %+v, want a tested change", f)
	}
	if got := regressionTests(f, "example.com/f2p/integration"); !slices.Equal(got, []string{"TestClampsLarge"}) {
		t.Errorf("integration's regression tests = %v, want [TestClampsLarge]", got)
	}
	if got := regressionTests(f, "example.com/f2p/clamp"); len(got) > 0 {
		t.Errorf("clamp's regression tests = %v, want none", got)
	}
}

func TestExportTestNeedingNewCodeIsLeftOut(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a module copy twice")
	}
	repo := newModule(t, map[string]string{"clamp/clamp.go": clampGo, "clamp/clamp_test.go": clampTest})
	replace(t, repo, "clamp/clamp.go", "func Clamp", "const limit = 10\n\nfunc Clamp")
	replace(t, repo, "clamp/clamp.go", "if x > 10 {\n\t\treturn 11", "if x > limit {\n\t\treturn limit")
	write(t, repo, "clamp/export_test.go", "package clamp\n\nvar Limit = limit\n")
	write(t, repo, "clamp/large_test.go", largeTest)
	commit(t, repo)
	f := failToPass(t, repo).FailToPass
	p := pkgResult(t, f, "example.com/f2p/clamp")
	if !slices.Equal(p.FilesLeftOut, []string{"clamp/export_test.go"}) || p.TestedByCompilation {
		t.Errorf("clamp = %+v, want export_test.go left out and the rest run", p)
	}
	if !slices.Equal(p.RegressionTests, []string{"TestLarge"}) || f.Untested {
		t.Errorf("regression tests = %v (untested %v), want [TestLarge]", p.RegressionTests, f.Untested)
	}
}

func TestNewFunctionTestedOnlyThroughItIsTestedByCompilation(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module copy")
	}
	repo := newModule(t, map[string]string{"double/double.go": "package double\n\n// Half halves x.\nfunc Half(x int) int { return x / 2 }\n"})
	replace(t, repo, "double/double.go", "func Half", "// Double doubles x.\nfunc Double(x int) int { return x * 2 }\n\n// Half halves x.\nfunc Half")
	replace(t, repo, "double/double.go", "// Half halves x.\n// Double", "// Double")
	write(t, repo, "double/double_test.go", "package double\n\nimport \"testing\"\n\nfunc TestDouble(t *testing.T) {\n\tif Double(2) != 4 {\n\t\tt.Error(\"Double(2) != 4\")\n\t}\n}\n")
	commit(t, repo)
	f := failToPass(t, repo).FailToPass
	p := pkgResult(t, f, "example.com/f2p/double")
	if !p.TestedByCompilation || !strings.Contains(p.CompileErrors, "undefined: Double") || !slices.Equal(p.NewTestsNotBuilt, []string{"TestDouble"}) || f.Untested {
		t.Errorf("double = %+v (untested %v), want tested by compilation with its error", p, f.Untested)
	}
}

// TestOnlyNewTestsCountAsTestedByCompilation drops test files that need the
// branch's code but declare no new test: an export_test.go, a file that
// fails only because it uses it, and a test the base already had.
func TestOnlyNewTestsCountAsTestedByCompilation(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module copy")
	}
	tests := map[string]struct {
		base       map[string]string
		branch     func(t *testing.T, repo string)
		leftOut    []string
		transitive []string
	}{
		"export_test.go and a test that uses it": {
			base: map[string]string{"limit/limit.go": "package limit\n\n// Clamp limits x.\nfunc Clamp(x int) int { return min(x, 11) }\n"},
			branch: func(t *testing.T, repo string) {
				write(t, repo, "limit/limit.go", "package limit\n\nconst limit = 10\n\n// Clamp limits x.\nfunc Clamp(x int) int { return min(x, limit) }\n")
				write(t, repo, "limit/export_test.go", "package limit\n\nvar Limit = limit\n")
				write(t, repo, "limit/limit_test.go", "package limit_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/f2p/limit\"\n)\n\nfunc TestLimit(t *testing.T) {\n\tif limit.Clamp(20) != limit.Limit {\n\t\tt.Error(\"Clamp(20) != Limit\")\n\t}\n}\n")
			},
			leftOut:    []string{"limit/export_test.go"},
			transitive: []string{"limit/limit_test.go"},
		},
		"a test the base already had": {
			base: map[string]string{
				"limit/limit.go":      "package limit\n\n// Clamp limits x.\nfunc Clamp(x int) int { return min(x, 11) }\n",
				"limit/limit_test.go": "package limit\n\nimport \"testing\"\n\nfunc TestLimit(t *testing.T) {\n\tif Clamp(3) != 3 {\n\t\tt.Error(\"Clamp(3) != 3\")\n\t}\n}\n",
			},
			branch: func(t *testing.T, repo string) {
				write(t, repo, "limit/limit.go", "package limit\n\nconst limit = 10\n\n// Clamp limits x.\nfunc Clamp(x int) int { return min(x, limit) }\n")
				replace(t, repo, "limit/limit_test.go", "Clamp(3) != 3", "Clamp(20) != limit")
			},
			leftOut: []string{"limit/limit_test.go"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			repo := newModule(t, tc.base)
			tc.branch(t, repo)
			commit(t, repo)
			f := failToPass(t, repo).FailToPass
			p := pkgResult(t, f, "example.com/f2p/limit")
			if p.TestedByCompilation || !f.Untested {
				t.Errorf("limit = %+v (untested %v), want no package tested by compilation", p, f.Untested)
			}
			if !slices.Equal(p.FilesLeftOut, tc.leftOut) || !slices.Equal(p.FilesLeftOutTransitively, tc.transitive) {
				t.Errorf("left out %v and transitively %v, want %v and %v", p.FilesLeftOut, p.FilesLeftOutTransitively, tc.leftOut, tc.transitive)
			}
		})
	}
}

// TestNewRunLeavesOutWhatTheOldRunLeftOut adds a TestMain that needs the
// branch's code, which another test depends on, so that test fails on the
// old code only for lack of the TestMain.
func TestNewRunLeavesOutWhatTheOldRunLeftOut(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a module copy twice")
	}
	repo := newModule(t, map[string]string{
		"ready/ready.go":      "package ready\n\n// Value is a value.\nfunc Value() int { return 1 }\n",
		"ready/ready_test.go": "package ready\n\nimport \"testing\"\n\nvar ready bool\n\nfunc TestReady(t *testing.T) {\n\tif !ready {\n\t\tt.Fatal(\"not ready\")\n\t}\n}\n",
	})
	write(t, repo, "ready/ready.go", "package ready\n\n// Value is a value.\nfunc Value() int { return 1 }\n\n// Setup sets up.\nfunc Setup() bool { return true }\n")
	write(t, repo, "ready/main_test.go", "package ready\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\tready = Setup()\n\tos.Exit(m.Run())\n}\n")
	commit(t, repo)
	f := failToPass(t, repo).FailToPass
	p := pkgResult(t, f, "example.com/f2p/ready")
	if len(p.RegressionTests) > 0 || !slices.Equal(p.FailingForOtherReasons, []string{"TestReady"}) || !f.Untested {
		t.Errorf("ready = %+v (untested %v), want TestReady failing for other reasons, since only the left-out TestMain changed", p, f.Untested)
	}
}

// TestNonGoFilesOutsideTheBuildKeepTheBranchsVersion adds a fixture outside
// testdata with a test that reads it, which deleting in the old state
// would turn into a regression test.
func TestNonGoFilesOutsideTheBuildKeepTheBranchsVersion(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a module copy twice")
	}
	repo := newModule(t, map[string]string{"clamp/clamp.go": clampGo, "clamp/clamp_test.go": clampTest})
	replace(t, repo, "clamp/clamp.go", "return 11", "return 10")
	write(t, repo, "clamp/fixtures/cases.txt", "3\n")
	write(t, repo, "clamp/cases_test.go", "package clamp\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestCases(t *testing.T) {\n\tif _, err := os.ReadFile(\"fixtures/cases.txt\"); err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n")
	commit(t, repo)
	f := failToPass(t, repo).FailToPass
	if got := regressionTests(f, "example.com/f2p/clamp"); len(got) > 0 || !f.Untested {
		t.Errorf("regression tests = %v (untested %v), want none", got, f.Untested)
	}
	if !slices.Equal(f.KeptFromBranch, []string{"clamp/fixtures/cases.txt"}) || !slices.Equal(f.Changed, []string{"clamp/clamp.go"}) {
		t.Errorf("kept %v, changed %v, want the fixture kept and clamp.go changed", f.KeptFromBranch, f.Changed)
	}
}

// TestRemovedDependencyComesBack removes a dependency the old code imports,
// so the old state needs the merge base's go.mod, while a new test imports
// a dependency only the branch's go.mod has.
func TestRemovedDependencyComesBack(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a module copy twice")
	}
	repo := newModule(t, map[string]string{
		"old/go.mod":          "module example.com/old\n\ngo 1.24\n",
		"old/old.go":          "package old\n\n// Limit is the limit.\nfunc Limit() int { return 11 }\n",
		"new/go.mod":          "module example.com/new\n\ngo 1.24\n",
		"new/new.go":          "package new\n\n// Twenty is twenty.\nfunc Twenty() int { return 20 }\n",
		"clamp/clamp.go":      "package clamp\n\nimport \"example.com/old\"\n\n// Clamp limits x to at most 10.\nfunc Clamp(x int) int {\n\tif x > 10 {\n\t\treturn old.Limit()\n\t}\n\treturn x\n}\n",
		"clamp/clamp_test.go": clampTest,
	})
	write(t, repo, "go.mod", "module example.com/f2p\n\ngo 1.24\n\nrequire example.com/old v0.0.0\n\nreplace example.com/old => ./old\n")
	git(t, repo, "commit", "-q", "-am", "add old")
	git(t, repo, "branch", "-f", "main")
	write(t, repo, "go.mod", "module example.com/f2p\n\ngo 1.24\n\nrequire example.com/new v0.0.0\n\nreplace example.com/new => ./new\n")
	write(t, repo, "clamp/clamp.go", clampGo)
	replace(t, repo, "clamp/clamp.go", "return 11", "return 10")
	write(t, repo, "clamp/large_test.go", largeTest)
	write(t, repo, "clamp/new_test.go", "package clamp\n\nimport (\n\t\"testing\"\n\n\t\"example.com/new\"\n)\n\nfunc TestTwenty(t *testing.T) {\n\tif Clamp(new.Twenty()) != 10 {\n\t\tt.Error(\"Clamp(20) != 10\")\n\t}\n}\n")
	commit(t, repo)
	f := failToPass(t, repo).FailToPass
	p := pkgResult(t, f, "example.com/f2p/clamp")
	if !slices.Equal(p.RegressionTests, []string{"TestLarge"}) || !slices.Equal(p.FilesLeftOut, []string{"clamp/new_test.go"}) {
		t.Errorf("clamp = %+v, want TestLarge a regression test and new_test.go left out", p)
	}
	if !f.BaseModules || slices.Contains(f.KeptFromBranch, "go.mod") {
		t.Errorf("fail-to-pass = %+v, want the merge base's go.mod used", f)
	}
}

func TestTestNeedingGitFailsForOtherReasons(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a module copy twice")
	}
	repo := newModule(t, map[string]string{"clamp/clamp.go": clampGo, "clamp/clamp_test.go": clampTest})
	replace(t, repo, "clamp/clamp.go", "return 11", "return 10")
	write(t, repo, "clamp/large_test.go", largeTest)
	write(t, repo, "clamp/git_test.go", "package clamp\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestRepo(t *testing.T) {\n\tif _, err := os.Stat(\"../.git\"); err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n")
	commit(t, repo)
	p := pkgResult(t, failToPass(t, repo).FailToPass, "example.com/f2p/clamp")
	if !slices.Equal(p.RegressionTests, []string{"TestLarge"}) || !slices.Equal(p.FailingForOtherReasons, []string{"TestRepo"}) {
		t.Errorf("clamp = %+v, want TestLarge a regression test and TestRepo failing for other reasons", p)
	}
}

func TestOldDeadlockTimesOutAndCounts(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for a deadlock to time out")
	}
	counter := "package counter\n\nimport \"sync\"\n\n// Counter counts.\ntype Counter struct {\n\tmu sync.Mutex\n\tn  int\n}\n\n// Inc adds one.\nfunc (c *Counter) Inc() {\n\tc.mu.Lock()\n\tc.n++\n}\n"
	repo := newModule(t, map[string]string{"counter/counter.go": counter})
	replace(t, repo, "counter/counter.go", "c.mu.Lock()\n", "c.mu.Lock()\n\tdefer c.mu.Unlock()\n")
	write(t, repo, "counter/counter_test.go", "package counter\n\nimport \"testing\"\n\nfunc TestIncTwice(t *testing.T) {\n\tvar c Counter\n\tc.Inc()\n\tc.Inc()\n\tif c.n != 2 {\n\t\tt.Errorf(\"n = %d, want 2\", c.n)\n\t}\n}\n\nfunc TestZero(t *testing.T) {\n\tvar c Counter\n\tif c.n != 0 {\n\t\tt.Error(\"n != 0\")\n\t}\n}\n")
	commit(t, repo)
	cfg := engine.Config{Dir: repo, Diff: "main", NoCache: true, Workers: 2}
	rep, err := engine.Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	rep.FailToPass, err = ratchet.FailToPass(context.Background(), cfg, ratchet.FailToPassOptions{CacheDir: t.TempDir(), RunAllowance: 2 * time.Second}, rep)
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("the check took %s, want the deadlock cut off twice by a budget of about 2s", took)
	}
	p := pkgResult(t, rep.FailToPass, "example.com/f2p/counter")
	if !slices.Equal(p.TimedOut, []string{"TestIncTwice"}) || !slices.Equal(p.RegressionTests, []string{"TestIncTwice"}) {
		t.Errorf("counter = %+v, want TestIncTwice timed out on the old code and a regression test", p)
	}
}

// TestParallelSuiteBudgetIsItsWallTime gives a package the engine didn't
// trace twenty parallel tests of a second each and a test that deadlocks on
// the old code. Their durations add up to twenty seconds, but the suite
// takes one, and that is what the deadlock's timeout must come from.
func TestParallelSuiteBudgetIsItsWallTime(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for a deadlock to time out")
	}
	counter := "package counter\n\nimport \"sync\"\n\n// Counter counts.\ntype Counter struct {\n\tmu sync.Mutex\n\tn  int\n}\n\n// Inc adds one.\nfunc (c *Counter) Inc() {\n\tc.mu.Lock()\n\tc.n++\n}\n"
	repo := newModule(t, map[string]string{"counter/counter.go": counter})
	replace(t, repo, "counter/counter.go", "c.mu.Lock()\n", "c.mu.Lock()\n\tdefer c.mu.Unlock()\n")
	var b strings.Builder
	b.WriteString("package counter\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestIncTwice(t *testing.T) {\n\tvar c Counter\n\tc.Inc()\n\tc.Inc()\n}\n")
	for i := range 20 {
		fmt.Fprintf(&b, "\nfunc TestParallel%d(t *testing.T) {\n\tt.Parallel()\n\ttime.Sleep(time.Second)\n}\n", i)
	}
	write(t, repo, "counter/counter_test.go", b.String())
	commit(t, repo)
	cfg := engine.Config{Dir: repo, Diff: "main", NoCache: true, Workers: 2}
	rep, err := engine.Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	f, err := ratchet.FailToPass(context.Background(), cfg, ratchet.FailToPassOptions{CacheDir: t.TempDir(), RunAllowance: 2 * time.Second}, rep)
	if err != nil {
		t.Fatal(err)
	}
	// Summed durations would budget each of the deadlock's two old runs
	// over 100s; the suite's wall time keeps them to a few seconds, with
	// room for a loaded machine.
	if took := time.Since(start); took > 100*time.Second {
		t.Errorf("the check took %s, want the deadlock cut off by a budget of about 5x the suite's 1s", took)
	}
	if p := pkgResult(t, f, "example.com/f2p/counter"); !slices.Equal(p.RegressionTests, []string{"TestIncTwice"}) {
		t.Errorf("counter = %+v, want TestIncTwice a regression test", p)
	}
}

// TestTestSlowOnlyInTheCopyGetsTheWorkingTreesBudget adds a test that
// fails slowly without .git, as a test replaying recorded requests that
// name the repository does in the copy, to a package the engine didn't
// trace. Timed in the copy, its slowness would set every run's budget.
func TestTestSlowOnlyInTheCopyGetsTheWorkingTreesBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for a slow test to time out")
	}
	repo := newModule(t, map[string]string{"clamp/clamp.go": clampGo, "clamp/clamp_test.go": clampTest})
	replace(t, repo, "clamp/clamp.go", "return 11", "return 10")
	write(t, repo, "clamp/large_test.go", largeTest)
	write(t, repo, "clamp/repo_test.go", "package clamp\n\nimport (\n\t\"os\"\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestRepo(t *testing.T) {\n\tif _, err := os.Stat(\"../.git\"); err != nil {\n\t\ttime.Sleep(20 * time.Second)\n\t\tt.Fatal(err)\n\t}\n}\n")
	commit(t, repo)
	start := time.Now()
	rep := failToPassWith(t, repo, ratchet.FailToPassOptions{RunAllowance: 2 * time.Second})
	// Timed in the copy, TestRepo's 20s would set budgets that let each of
	// its four runs finish; timed in the working tree, each stops in 2s.
	if took := time.Since(start); took > 70*time.Second {
		t.Errorf("the run took %s, want TestRepo cut off by budgets from its time in the working tree", took)
	}
	p := pkgResult(t, rep.FailToPass, "example.com/f2p/clamp")
	if !slices.Equal(p.RegressionTests, []string{"TestLarge"}) || !slices.Equal(p.FailingForOtherReasons, []string{"TestRepo"}) {
		t.Errorf("clamp = %+v, want TestLarge a regression test and TestRepo failing for other reasons", p)
	}
}

// TestCheckStopsAtItsDeadline gives old code that deadlocks a run budget
// longer than the check's own deadline.
func TestCheckStopsAtItsDeadline(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the deadline")
	}
	counter := "package counter\n\nimport \"sync\"\n\n// Counter counts.\ntype Counter struct {\n\tmu sync.Mutex\n\tn  int\n}\n\n// Inc adds one.\nfunc (c *Counter) Inc() {\n\tc.mu.Lock()\n\tc.n++\n}\n"
	repo := newModule(t, map[string]string{"counter/counter.go": counter})
	replace(t, repo, "counter/counter.go", "c.mu.Lock()\n", "c.mu.Lock()\n\tdefer c.mu.Unlock()\n")
	write(t, repo, "counter/counter_test.go", "package counter\n\nimport \"testing\"\n\nfunc TestIncTwice(t *testing.T) {\n\tvar c Counter\n\tc.Inc()\n\tc.Inc()\n}\n")
	commit(t, repo)
	cfg := engine.Config{Dir: repo, Diff: "main", NoCache: true, Workers: 2}
	rep, err := engine.Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = ratchet.FailToPass(context.Background(), cfg, ratchet.FailToPassOptions{CacheDir: t.TempDir(), RunAllowance: time.Minute, Timeout: 5 * time.Second}, rep)
	if err == nil || !strings.Contains(err.Error(), "deadline") {
		t.Errorf("error = %v, want the check's deadline", err)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("the check took %s, want it stopped at its 5s deadline", took)
	}
}

// TestOldFailureMustRepeat fails a test once on the old code, through a
// marker file, and passes it from then on.
func TestOldFailureMustRepeat(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a module copy")
	}
	t.Setenv("F2P_MARKERS", t.TempDir())
	repo := newModule(t, map[string]string{"clamp/clamp.go": clampGo, "clamp/clamp_test.go": clampTest})
	replace(t, repo, "clamp/clamp.go", "return 11", "return 10")
	write(t, repo, "clamp/flaky_test.go", "package clamp\n\nimport (\n\t\"os\"\n\t\"path/filepath\"\n\t\"testing\"\n)\n\nfunc TestFlaky(t *testing.T) {\n\tif Clamp(20) != 11 {\n\t\treturn\n\t}\n\tmarker := filepath.Join(os.Getenv(\"F2P_MARKERS\"), \"old\")\n\tif _, err := os.Stat(marker); err != nil {\n\t\tos.WriteFile(marker, nil, 0o644)\n\t\tt.Fatal(\"first run on the old code\")\n\t}\n}\n")
	commit(t, repo)
	f := failToPass(t, repo).FailToPass
	p := pkgResult(t, f, "example.com/f2p/clamp")
	if len(p.RegressionTests) > 0 || !slices.Equal(p.FlakyOnOld, []string{"TestFlaky"}) || !f.Untested {
		t.Errorf("clamp = %+v (untested %v), want TestFlaky flaky on the old code, not a regression test", p, f.Untested)
	}
}

// TestPackageStillUnbuiltAfterFiveRoundsIsNotChecked chains test files, each
// using a helper from the one before, the first of which needs the
// branch's code, so leaving them out takes more rounds than allowed.
func TestPackageStillUnbuiltAfterFiveRoundsIsNotChecked(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module copy")
	}
	repo := newModule(t, map[string]string{"chain/chain.go": "package chain\n\n// One is one.\nfunc One() int { return 1 }\n"})
	write(t, repo, "chain/chain.go", "package chain\n\n// One is one.\nfunc One() int { return 1 }\n\n// Two is two.\nfunc Two() int { return 2 }\n")
	write(t, repo, "chain/h0_test.go", "package chain\n\nfunc h0() int { return Two() }\n")
	for i := 1; i <= 6; i++ {
		write(t, repo, fmt.Sprintf("chain/h%d_test.go", i), fmt.Sprintf("package chain\n\nfunc h%d() int { return h%d() }\n", i, i-1))
	}
	write(t, repo, "chain/chain_test.go", "package chain\n\nimport \"testing\"\n\nfunc TestChain(t *testing.T) {\n\tif h6() != 2 {\n\t\tt.Error(\"h6() != 2\")\n\t}\n}\n\nfunc TestOne(t *testing.T) {\n\tif One() != 1 {\n\t\tt.Error(\"One() != 1\")\n\t}\n}\n")
	commit(t, repo)
	f := failToPass(t, repo).FailToPass
	p := pkgResult(t, f, "example.com/f2p/chain")
	if !p.NotBuilt || p.TestedByCompilation || !f.Untested {
		t.Errorf("chain = %+v (untested %v), want it not built and not checked", p, f.Untested)
	}
}

func TestFailingTestMainOnOldCodeCounts(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a module copy twice")
	}
	setup := "package setup\n\nimport \"errors\"\n\n// Ready reports why setup can't run.\nfunc Ready() error { return errors.New(\"not ready\") }\n"
	repo := newModule(t, map[string]string{"setup/setup.go": setup})
	replace(t, repo, "setup/setup.go", "return errors.New(\"not ready\")", "return nil")
	replace(t, repo, "setup/setup.go", "import \"errors\"\n\n", "")
	write(t, repo, "setup/main_test.go", "package setup\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\tif err := Ready(); err != nil {\n\t\tfmt.Println(err)\n\t\tos.Exit(1)\n\t}\n\tos.Exit(m.Run())\n}\n\nfunc TestA(t *testing.T) {}\n\nfunc TestB(t *testing.T) {}\n")
	commit(t, repo)
	p := pkgResult(t, failToPass(t, repo).FailToPass, "example.com/f2p/setup")
	if !slices.Equal(p.RegressionTests, []string{"TestA", "TestB"}) {
		t.Errorf("setup = %+v, want every test a regression test", p)
	}
}

func TestChangedPackageWithNoTestsIsListed(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a module copy twice")
	}
	repo := newModule(t, map[string]string{"clamp/clamp.go": clampGo, "clamp/clamp_test.go": clampTest, "notests/notests.go": "package notests\n\n// N is a number.\nconst N = 1\n"})
	replace(t, repo, "clamp/clamp.go", "return 11", "return 10")
	write(t, repo, "clamp/large_test.go", largeTest)
	replace(t, repo, "notests/notests.go", "N = 1", "N = 2")
	commit(t, repo)
	f := failToPass(t, repo).FailToPass
	if p := pkgResult(t, f, "example.com/f2p/notests"); !p.NoTests {
		t.Errorf("notests = %+v, want it listed with no tests", p)
	}
	if f.Untested {
		t.Error("the change is untested, but clamp has a regression test")
	}
}

func TestChangedEmbeddedAssetIsChecked(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a module copy twice")
	}
	greet := "package greet\n\nimport (\n\t_ \"embed\"\n\t\"strings\"\n)\n\n//go:embed greeting.txt\nvar greeting string\n\n// Greet greets.\nfunc Greet() string { return strings.TrimSpace(greeting) }\n"
	repo := newModule(t, map[string]string{"greet/greet.go": greet, "greet/greeting.txt": "helo\n"})
	write(t, repo, "greet/greeting.txt", "hello\n")
	write(t, repo, "greet/greet_test.go", "package greet\n\nimport \"testing\"\n\nfunc TestGreet(t *testing.T) {\n\tif got := Greet(); got != \"hello\" {\n\t\tt.Errorf(\"Greet() = %q\", got)\n\t}\n}\n")
	commit(t, repo)
	f := failToPass(t, repo).FailToPass
	if !slices.Equal(f.Changed, []string{"greet/greeting.txt"}) {
		t.Errorf("changed = %v, want [greet/greeting.txt]", f.Changed)
	}
	if got := regressionTests(f, "example.com/f2p/greet"); !slices.Equal(got, []string{"TestGreet"}) {
		t.Errorf("regression tests = %v, want [TestGreet]", got)
	}
}

func TestDeletedEmbeddedFileIsChecked(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a module copy twice")
	}
	static := "package static\n\nimport \"embed\"\n\n//go:embed files\nvar files embed.FS\n\n// Count is how many files there are.\nfunc Count() int {\n\tentries, _ := files.ReadDir(\"files\")\n\treturn len(entries)\n}\n"
	repo := newModule(t, map[string]string{"static/static.go": static, "static/files/a.txt": "a\n", "static/files/b.txt": "b\n"})
	remove(t, repo, "static/files/b.txt")
	write(t, repo, "static/static_test.go", "package static\n\nimport \"testing\"\n\nfunc TestCount(t *testing.T) {\n\tif Count() != 1 {\n\t\tt.Errorf(\"Count() = %d\", Count())\n\t}\n}\n")
	commit(t, repo)
	f := failToPass(t, repo).FailToPass
	if !slices.Equal(f.Changed, []string{"static/files/b.txt"}) {
		t.Errorf("changed = %v, want the deleted static/files/b.txt", f.Changed)
	}
	if got := regressionTests(f, "example.com/f2p/static"); !slices.Equal(got, []string{"TestCount"}) {
		t.Errorf("regression tests = %v, want [TestCount]", got)
	}
}

// TestChangesTheCheckCantUndoAreListed changes a dependency file, a file
// nothing builds from and a package outside the patterns, none of which
// the check runs a test for.
func TestChangesTheCheckCantUndoAreListed(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the engine")
	}
	repo := newModule(t, map[string]string{"clamp/clamp.go": clampGo, "clamp/clamp_test.go": clampTest, "other/other.go": "package other\n\n// N is a number.\nconst N = 1\n", "README.md": "# f2p\n"})
	replace(t, repo, "go.mod", "go 1.24", "go 1.25")
	write(t, repo, "README.md", "# fail to pass\n")
	replace(t, repo, "other/other.go", "N = 1", "N = 2")
	commit(t, repo)
	rep := failToPass(t, repo, "./clamp")
	f := rep.FailToPass
	if len(f.Changed) > 0 || f.Untested || rep.Failed() {
		t.Errorf("fail-to-pass = %+v, want nothing to check", f)
	}
	if !slices.Equal(f.KeptFromBranch, []string{"README.md", "go.mod"}) || !slices.Equal(f.Unmapped, []string{"other/other.go"}) {
		t.Errorf("kept %v, unmapped %v, want README.md and go.mod kept and other/other.go unmapped", f.KeptFromBranch, f.Unmapped)
	}
}

func TestChangeOnlyInAnExcludedFileIsNotChecked(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the engine")
	}
	repo := newModule(t, map[string]string{"clamp/clamp.go": clampGo, "clamp/clamp_test.go": clampTest, "clamp/clamp_plan9.go": "package clamp\n\nconst sep = \"/\"\n"})
	replace(t, repo, "clamp/clamp_plan9.go", "\"/\"", "\"\\\\\"")
	commit(t, repo)
	rep := failToPass(t, repo)
	f := rep.FailToPass
	if !slices.Equal(f.NotChecked, []string{"clamp/clamp_plan9.go"}) || len(f.Changed) > 0 || f.Untested {
		t.Errorf("fail-to-pass = %+v, want only clamp_plan9.go, not checked", f)
	}
	if rep.Failed() {
		t.Error("the run failed")
	}
}

func TestRefactorFails(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a module copy")
	}
	repo := newModule(t, map[string]string{"clamp/clamp.go": clampGo, "clamp/clamp_test.go": clampTest})
	replace(t, repo, "clamp/clamp.go", "if x > 10 {\n\t\treturn 11\n\t}\n\treturn x", "return min(x, 11)")
	commit(t, repo)
	if f := failToPass(t, repo).FailToPass; !f.Untested {
		t.Errorf("fail-to-pass = %+v, want a refactor reported untested", f)
	}
}

// TestNewPackageIsTestedByCompilation adds a package, which the old state
// deletes, with its own test and one in another package that imports it.
func TestNewPackageIsTestedByCompilation(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module copy")
	}
	repo := newModule(t, map[string]string{"clamp/clamp.go": clampGo, "clamp/clamp_test.go": clampTest})
	write(t, repo, "double/double.go", "package double\n\n// Double doubles x.\nfunc Double(x int) int { return x * 2 }\n")
	write(t, repo, "double/double_test.go", "package double\n\nimport \"testing\"\n\nfunc TestDouble(t *testing.T) {\n\tif Double(2) != 4 {\n\t\tt.Error(\"Double(2) != 4\")\n\t}\n}\n")
	write(t, repo, "clamp/double_test.go", "package clamp\n\nimport (\n\t\"testing\"\n\n\t\"example.com/f2p/double\"\n)\n\nfunc TestClampDouble(t *testing.T) {\n\tif Clamp(double.Double(2)) != 4 {\n\t\tt.Error(\"Clamp(4) != 4\")\n\t}\n}\n")
	commit(t, repo)
	f := failToPass(t, repo).FailToPass
	if p := pkgResult(t, f, "example.com/f2p/double"); !p.TestedByCompilation || f.Untested {
		t.Errorf("double = %+v (untested %v), want tested by compilation", p, f.Untested)
	}
	if p := pkgResult(t, f, "example.com/f2p/clamp"); !slices.Equal(p.FilesLeftOut, []string{"clamp/double_test.go"}) {
		t.Errorf("clamp = %+v, want double_test.go left out", p)
	}
}

// TestPanicOnOldCodeDoesntHideLaterTests panics in one test on the old
// code, which ends the binary, and checks a later test that also fails
// there is still found.
func TestPanicOnOldCodeDoesntHideLaterTests(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a module copy twice")
	}
	lookup := "package lookup\n\nvar names map[string]int\n\n// Add records a name.\nfunc Add(name string) { names[name] = len(names) }\n\n// Count is how many names there are.\nfunc Count() int { return len(names) + 1 }\n"
	repo := newModule(t, map[string]string{"lookup/lookup.go": lookup})
	replace(t, repo, "lookup/lookup.go", "var names map[string]int", "var names = map[string]int{}")
	replace(t, repo, "lookup/lookup.go", "len(names) + 1", "len(names)")
	write(t, repo, "lookup/lookup_test.go", "package lookup\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) { Add(\"a\") }\n\nfunc TestFine(t *testing.T) {}\n\nfunc TestCount(t *testing.T) {\n\tif Count() != len(names) {\n\t\tt.Error(\"Count() is off\")\n\t}\n}\n")
	commit(t, repo)
	p := pkgResult(t, failToPass(t, repo).FailToPass, "example.com/f2p/lookup")
	if !slices.Equal(p.RegressionTests, []string{"TestAdd", "TestCount"}) {
		t.Errorf("lookup = %+v, want TestAdd and TestCount regression tests and TestFine not", p)
	}
}

// TestSlowSuitesDontTimeOut runs slow tests in a package the engine traced
// and in one it didn't, which has no mutants, with a budget their traced
// or timed durations must stretch.
func TestSlowSuitesDontTimeOut(t *testing.T) {
	if testing.Short() {
		t.Skip("runs slow tests in a module copy")
	}
	slowTest := "package %s\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestSlow(t *testing.T) { time.Sleep(1500 * time.Millisecond) }\n"
	repo := newModule(t, map[string]string{"clamp/clamp.go": clampGo, "clamp/clamp_test.go": clampTest, "clamp/slow_test.go": fmt.Sprintf(slowTest, "clamp")})
	replace(t, repo, "clamp/clamp.go", "return 11", "return x - x + 10")
	write(t, repo, "clamp/large_test.go", largeTest)
	write(t, repo, "slow/slow_test.go", fmt.Sprintf(slowTest, "slow"))
	commit(t, repo)
	rep := failToPassWith(t, repo, ratchet.FailToPassOptions{RunAllowance: time.Second})
	if _, ok := rep.TestTime["example.com/f2p/clamp"]; !ok {
		t.Fatalf("the engine didn't trace clamp: %v", rep.TestTime)
	}
	for _, importPath := range []string{"example.com/f2p/clamp", "example.com/f2p/slow"} {
		if p := pkgResult(t, rep.FailToPass, importPath); len(p.TimedOut) > 0 || len(p.FailingForOtherReasons) > 0 {
			t.Errorf("%s = %+v, want TestSlow given time to pass", importPath, p)
		}
	}
	if got := regressionTests(rep.FailToPass, "example.com/f2p/clamp"); !slices.Equal(got, []string{"TestLarge"}) {
		t.Errorf("regression tests = %v, want [TestLarge]", got)
	}
}

// TestFailToPassChecksCatchACopyThatDiffers checks that the fail-to-pass
// check refuses a copy that isn't the state it meant to run, in either
// state, which could otherwise report tests that never ran on the old code.
func TestFailToPassChecksCatchACopyThatDiffers(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module copy")
	}
	tests := map[string]struct {
		old     bool
		corrupt func(t *testing.T, root string)
		wantErr string
	}{
		"old as intended": {old: true, corrupt: func(*testing.T, string) {}},
		"new as intended": {corrupt: func(*testing.T, string) {}},
		"old restored file differs from the base": {
			old:     true,
			corrupt: func(t *testing.T, root string) { replace(t, root, "clamp/clamp.go", "return x", "return x + 0") },
			wantErr: "clamp/clamp.go",
		},
		"old test file differs from the working tree": {
			old:     true,
			corrupt: func(t *testing.T, root string) { replace(t, root, "clamp/large_test.go", "got != 10", "got < 0") },
			wantErr: "clamp/large_test.go",
		},
		"old left-out test file is back": {
			old:     true,
			corrupt: func(t *testing.T, root string) { write(t, root, "clamp/export_test.go", "package clamp\n") },
			wantErr: "clamp/export_test.go",
		},
		"old testdata differs from the working tree": {
			old:     true,
			corrupt: func(t *testing.T, root string) { write(t, root, "clamp/testdata/cases.txt", "1\n") },
			wantErr: "clamp/testdata/cases.txt",
		},
		"new restored file differs from the working tree": {
			corrupt: func(t *testing.T, root string) { replace(t, root, "clamp/clamp.go", "return x", "return x + 0") },
			wantErr: "clamp/clamp.go",
		},
		"new test file differs from the working tree": {
			corrupt: func(t *testing.T, root string) { remove(t, root, "clamp/large_test.go") },
			wantErr: "clamp/large_test.go",
		},
		"new left-out test file is back": {
			corrupt: func(t *testing.T, root string) {
				write(t, root, "clamp/export_test.go", "package clamp\n\nvar Limit = limit\n")
			},
			wantErr: "clamp/export_test.go",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			repo := newModule(t, map[string]string{"clamp/clamp.go": clampGo, "clamp/clamp_test.go": clampTest})
			replace(t, repo, "clamp/clamp.go", "func Clamp", "const limit = 10\n\nfunc Clamp")
			replace(t, repo, "clamp/clamp.go", "if x > 10 {\n\t\treturn 11", "if x > limit {\n\t\treturn limit")
			write(t, repo, "clamp/export_test.go", "package clamp\n\nvar Limit = limit\n")
			write(t, repo, "clamp/large_test.go", largeTest)
			write(t, repo, "clamp/testdata/cases.txt", "20\n")
			commit(t, repo)
			err := ratchet.PrepareFailToPassCopy(engine.Config{Dir: repo, Diff: "main"}, t.TempDir(), tc.old, func(root string) {
				tc.corrupt(t, root)
			})
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("error = %v, want one naming %s", err, tc.wantErr)
			}
		})
	}
}

// TestFailToPassWaitsForTheCopysLock holds the lock a ratchet on the same
// module would, and checks the fail-to-pass check waits for it rather than
// moving the copy under it.
func TestFailToPassWaitsForTheCopysLock(t *testing.T) {
	repo := newModule(t, map[string]string{"clamp/clamp.go": clampGo, "clamp/clamp_test.go": clampTest})
	replace(t, repo, "clamp/clamp.go", "return 11", "return 10")
	commit(t, repo)
	cacheDir := t.TempDir()
	moduleDir, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(moduleDir))
	lockPath := filepath.Join(cacheDir, "chimera", hex.EncodeToString(sum[:8]), "lock")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err = ratchet.FailToPass(ctx, engine.Config{Dir: repo, Diff: "main"}, ratchet.FailToPassOptions{CacheDir: cacheDir}, &engine.Report{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want the check to wait for the lock until its context ends", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(lockPath), "base")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the copy was written while another run held the lock (%v)", err)
	}
}

// TestInterruptedCheckSaysSo cancels the check once it starts the copy, and
// checks the error is the interrupt rather than a broken copy.
func TestInterruptedCheckSaysSo(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the engine")
	}
	repo := newModule(t, map[string]string{"clamp/clamp.go": clampGo, "clamp/clamp_test.go": clampTest})
	replace(t, repo, "clamp/clamp.go", "return 11", "return 10")
	write(t, repo, "clamp/large_test.go", largeTest)
	commit(t, repo)
	cfg := engine.Config{Dir: repo, Diff: "main", NoCache: true, Workers: 2}
	rep, err := engine.Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	cacheDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if copies, _ := filepath.Glob(filepath.Join(cacheDir, "chimera", "*", "base")); len(copies) > 0 {
				cancel()
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	_, err = ratchet.FailToPass(ctx, cfg, ratchet.FailToPassOptions{CacheDir: cacheDir}, rep)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want the interrupt", err)
	}
}

// TestRatchetAndFailToPassShareTheCopy runs the ratchet and then the
// fail-to-pass check on one cache directory, so the one copy goes from the
// base's tests to the old code and back, and checks both still judge right.
func TestRatchetAndFailToPassShareTheCopy(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the engine twice and a module copy twice")
	}
	repo := newModule(t, map[string]string{
		"clamp/clamp.go":      clampGo,
		"clamp/clamp_test.go": clampTest,
		"add/add.go":          "package add\n\n// Add adds.\nfunc Add(a, b int) int { return a + b }\n",
		"add/add_test.go":     "package add\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 3) != 5 {\n\t\tt.Error(\"Add(2, 3) != 5\")\n\t}\n}\n",
	})
	replace(t, repo, "clamp/clamp.go", "return 11", "return 10")
	write(t, repo, "clamp/large_test.go", largeTest)
	replace(t, repo, "add/add_test.go", "if Add(2, 3) != 5 {\n\t\tt.Error(\"Add(2, 3) != 5\")\n\t}", "_ = Add(2, 3)")
	commit(t, repo)
	cacheDir := t.TempDir()
	cfg := engine.Config{Dir: repo, Diff: "main", NoCache: true, Workers: 2}
	rep, err := ratchet.Run(context.Background(), cfg, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	rep.FailToPass, err = ratchet.FailToPass(context.Background(), cfg, ratchet.FailToPassOptions{CacheDir: cacheDir}, rep)
	if err != nil {
		t.Fatal(err)
	}
	if m := mutant(t, rep, "add/add.go:Add:ARITHMETIC_BASE#1"); m.Status != mutation.Weakened {
		t.Errorf("Add's mutant is %s (%s), want WEAKENED", m.Status, m.Reason)
	}
	if got := regressionTests(rep.FailToPass, "example.com/f2p/clamp"); !slices.Equal(got, []string{"TestLarge"}) {
		t.Errorf("regression tests = %v, want [TestLarge]", got)
	}
	again, err := ratchet.Run(context.Background(), cfg, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if m := mutant(t, again, "add/add.go:Add:ARITHMETIC_BASE#1"); m.Status != mutation.Weakened {
		t.Errorf("after the fail-to-pass check, Add's mutant is %s (%s), want WEAKENED", m.Status, m.Reason)
	}
}

// TestFailToPassCacheProgLeavesAnEmptyUserCacheEmpty runs the check
// through the cache program against an empty user cache, and checks none of
// its go commands or test processes added to it.
func TestFailToPassCacheProgLeavesAnEmptyUserCacheEmpty(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the standard library from an empty cache")
	}
	exe := filepath.Join(t.TempDir(), "chimera")
	out, err := exec.Command("go", "build", "-o", exe, "../../cmd/chimera").CombinedOutput()
	if err != nil {
		t.Fatalf("build chimera: %v\n%s", err, out)
	}
	userCache := t.TempDir()
	t.Setenv("GOCACHE", userCache)
	t.Setenv("GOCACHEPROG", "")
	repo := newModule(t, map[string]string{"clamp/clamp.go": clampGo, "clamp/clamp_test.go": clampTest})
	replace(t, repo, "clamp/clamp.go", "return 11", "return 10")
	write(t, repo, "clamp/large_test.go", largeTest)
	write(t, repo, "integration/clamp_test.go", "package integration_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/f2p/clamp\"\n)\n\nfunc TestClampsLarge(t *testing.T) {\n\tif got := clamp.Clamp(20); got != 10 {\n\t\tt.Errorf(\"Clamp(20) = %d, want 10\", got)\n\t}\n}\n")
	commit(t, repo)
	cfg := engine.Config{Dir: repo, Diff: "main", NoCache: true, Workers: 2, CacheProg: "'" + exe + "' cacheprog"}
	rep, err := engine.Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	rep.FailToPass, err = ratchet.FailToPass(context.Background(), cfg, ratchet.FailToPassOptions{CacheDir: t.TempDir()}, rep)
	if err != nil {
		t.Fatal(err)
	}
	if got := regressionTests(rep.FailToPass, "example.com/f2p/clamp"); !slices.Equal(got, []string{"TestLarge"}) {
		t.Errorf("regression tests = %v, want [TestLarge]", got)
	}
	err = filepath.WalkDir(userCache, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() == "README" || d.Name() == "trim.txt" {
			return err
		}
		rel, _ := filepath.Rel(userCache, path)
		t.Errorf("a go command added %s to the user's cache", rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// newModule writes a go.mod for example.com/f2p and files into a git
// repository whose main branch is the base, and checks out a feature branch.
func newModule(t *testing.T, files map[string]string) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "repo")
	write(t, repo, "go.mod", "module example.com/f2p\n\ngo 1.24\n")
	for rel, content := range files {
		write(t, repo, rel, content)
	}
	git(t, repo, "init", "-q", "-b", "main")
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "base")
	git(t, repo, "checkout", "-q", "-b", "feat")
	return repo
}

func failToPass(t *testing.T, repo string, patterns ...string) *engine.Report {
	t.Helper()
	return failToPassWith(t, repo, ratchet.FailToPassOptions{}, patterns...)
}

// failToPassWith runs the engine and then the check with opts, in a fresh
// cache directory unless opts names one.
func failToPassWith(t *testing.T, repo string, opts ratchet.FailToPassOptions, patterns ...string) *engine.Report {
	t.Helper()
	cfg := engine.Config{Dir: repo, Patterns: patterns, Diff: "main", NoCache: true, Workers: 2}
	rep, err := engine.Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if opts.CacheDir == "" {
		opts.CacheDir = t.TempDir()
	}
	f, err := ratchet.FailToPass(context.Background(), cfg, opts, rep)
	if err != nil {
		t.Fatal(err)
	}
	rep.FailToPass = f
	return rep
}

func pkgResult(t *testing.T, f *engine.FailToPass, importPath string) engine.FailToPassPackage {
	t.Helper()
	for _, p := range f.Packages {
		if p.ImportPath == importPath {
			return p
		}
	}
	t.Fatalf("no package %s in %+v", importPath, f)
	return engine.FailToPassPackage{}
}

func regressionTests(f *engine.FailToPass, importPath string) []string {
	for _, p := range f.Packages {
		if p.ImportPath == importPath {
			return p.RegressionTests
		}
	}
	return nil
}
