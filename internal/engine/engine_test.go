package engine_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Broderick-Westrope/chimera/internal/engine"
	"github.com/Broderick-Westrope/chimera/internal/mutation"
)

// TestFixtureEnginesAgree runs the whole pipeline on the fixture module,
// with every operator on, and re-judges every mutant with the classic
// engine.
func TestFixtureEnginesAgree(t *testing.T) {
	if testing.Short() {
		t.Skip("rebuilds the fixture once per mutant")
	}
	dir, err := filepath.Abs("../../testdata/fixture")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := engine.Run(context.Background(), engine.Config{
		Dir:       dir,
		Patterns:  []string{"./..."},
		Operators: allOperators(),
		Verify:    1000,
		NoCache:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range rep.Disagreements {
		t.Errorf("%s: schemata %s, classic %s", d.Mutant.StableID, d.Schemata, d.Classic)
	}
	byID := map[string]*mutation.Mutant{}
	for _, m := range rep.Mutants {
		byID[m.StableID] = m
		if m.Status == mutation.Flaky {
			t.Errorf("%s is FLAKY: %s", m.StableID, m.Reason)
		}
		expectedClassic := m.Site.ClassicOnly != "" || m.Site.Func == "buf" || (m.Site.Func == "Forever" && m.Operator == mutation.InvertLoopCtrl)
		if (m.Engine == mutation.EngineClassic) != expectedClassic {
			t.Errorf("%s: engine %s (%s)", m.StableID, m.Engine, m.Reason)
		}
	}
	if rep.Verified == 0 {
		t.Fatal("nothing was verified")
	}
	forms := map[string]struct{}{}
	for _, m := range rep.Mutants {
		if m.Engine == mutation.EngineSchemata {
			forms[m.Operator.String()+"/"+m.Form] = struct{}{}
		}
	}
	for _, form := range []string{"NIL_ERROR/nil-error", "ZERO_BODY/zero-body", "REMOVE_DEFER/remove-defer", "INCREMENT_DECREMENT/stmt-step"} {
		if _, ok := forms[form]; !ok {
			t.Errorf("no schemata mutant uses the form %s", form)
		}
	}

	want := map[string]mutation.Status{
		"calc/calc.go:Clamp:CONDITIONALS_BOUNDARY#1":    mutation.Lived,
		"calc/calc.go:Clamp:CONDITIONALS_NEGATION#1":    mutation.Killed,
		"calc/calc.go:NotEqual:CONDITIONALS_NEGATION#1": mutation.NotCovered,
		"calc/calc.go:Both:INVERT_LOGICAL#1":            mutation.Killed,
		"calc/calc.go:Either:INVERT_LOGICAL#1":          mutation.Killed,
		"calc/calc.go:IsNil:CONDITIONALS_NEGATION#1":    mutation.Killed,
		"calc/calc.go:Shift:INVERT_BITWISE#1":           mutation.Killed,
		"calc/calc.go:Sum:INCREMENT_DECREMENT#1":        mutation.Killed,
		"calc/calc.go:Neg:INVERT_NEGATIVES#1":           mutation.Killed,
		"calc/calc.go:Pos:ARITHMETIC_BASE#1":            mutation.NotCovered,
		"calc/calc.go:FirstNegative:INVERT_LOOPCTRL#1":  mutation.Killed,
		"calc/calc.go:CountNonZero:INVERT_LOOPCTRL#1":   mutation.Killed,
		"calc/calc.go:Max:CONDITIONALS_NEGATION#1":      mutation.Killed,
		"calc/calc.go:Concat:REMOVE_SELF_ASSIGNMENTS#1": mutation.Killed,
		"calc/calc.go:Concat:INVERT_ASSIGNMENTS#1":      mutation.NotViable,
		"calc/calc.go:Step:INVERT_ASSIGNMENTS#1":        mutation.TimedOut,
		"calc/calc.go:Kind:CONDITIONALS_NEGATION#2":     mutation.Killed,
		"calc/calc.go:Total:INVERT_ASSIGNMENTS#1":       mutation.Killed,
		"calc/calc.go:Positive:CONDITIONALS_NEGATION#1": mutation.Killed,
		"calc/calc.go:Same:CONDITIONALS_NEGATION#1":     mutation.Killed,
		"calc/calc.go:Timeout:ARITHMETIC_BASE#1":        mutation.Killed,
		"calc/calc.go:Ratio:ARITHMETIC_BASE#1":          mutation.Killed,
		"calc/calc.go:Folded:ARITHMETIC_BASE#1":         mutation.Killed,
		"calc/calc.go:Rotate:REMOVE_SELF_ASSIGNMENTS#1": mutation.Killed,
		"calc/calc.go:Repeat:REMOVE_SELF_ASSIGNMENTS#1": mutation.Killed,
		"calc/calc.go:Forever:INVERT_LOOPCTRL#1":        mutation.NotViable,
		"calc/calc.go:Fused:ARITHMETIC_BASE#1":          mutation.Killed,
		"calc/calc.go:Labelled:INVERT_LOOPCTRL#1":       mutation.Killed,
		"calc/calc.go:Join:INVERT_BITWISE#1":            mutation.Killed,
		"calc/calc.go:Join:INVERT_BITWISE#2":            mutation.Killed,

		// The classic engine judges constants with the tests their probes
		// saw reach them, and Limit, which only a test reads, with every
		// test.
		"consts/consts.go:Wait:ARITHMETIC_BASE#1":                  mutation.Killed,
		"consts/consts.go:Double:ARITHMETIC_BASE#1":                mutation.Killed,
		"consts/consts.go:A:INVERT_BITWISE#1":                      mutation.Killed,
		"consts/consts.go:Limit:ARITHMETIC_BASE#1":                 mutation.Killed,
		"consts/consts.go:Ratio:ARITHMETIC_BASE#1":                 mutation.Killed,
		"consts/consts.go:Counter.Release:INCREMENT_DECREMENT#1":   mutation.Killed,
		"consts/consts.go:pauseFor:ARITHMETIC_BASE#1":              mutation.Lived,
		"consts/consts.go:size:ARITHMETIC_BASE#1":                  mutation.NotViable,
		"consts/consts.go:buf:ARITHMETIC_BASE#1":                   mutation.Killed,
		"consts/consts.go:Steps:INCREMENT_DECREMENT#1":             mutation.Killed,
		"consts/consts.go:Steps:INCREMENT_DECREMENT#2":             mutation.Killed,
		"consts/consts.go:Steps:INCREMENT_DECREMENT#3":             mutation.Killed,
		"consts/consts.go:Counter.Release:CONDITIONALS_NEGATION#1": mutation.Killed,

		"gooperators/nilerr.go:Parse:NIL_ERROR#1":         mutation.Killed,
		"gooperators/nilerr.go:Atoi:NIL_ERROR#1":          mutation.Lived,
		"gooperators/nilerr.go:Fetch:NIL_ERROR#1":         mutation.Killed,
		"gooperators/nilerr.go:Lookup:NIL_ERROR#1":        mutation.Killed,
		"gooperators/nilerr.go:Positive:NIL_ERROR#1":      mutation.Lived,
		"gooperators/check.go:Check:NIL_ERROR#1":          mutation.Lived,
		"gooperators/zerobody.go:Describe:ZERO_BODY#1":    mutation.Lived,
		"gooperators/zerobody.go:Touch:ZERO_BODY#1":       mutation.Lived,
		"gooperators/zerobody.go:Split:ZERO_BODY#1":       mutation.Killed,
		"gooperators/zerobody.go:Largest:ZERO_BODY#1":     mutation.Killed,
		"gooperators/zerobody.go:ParseURL:ZERO_BODY#1":    mutation.Killed,
		"gooperators/zerobody.go:parseURL:ZERO_BODY#1":    mutation.Killed,
		"gooperators/zerobody.go:Deadline:ZERO_BODY#1":    mutation.Killed,
		"gooperators/zerobody.go:Wait:ZERO_BODY#1":        mutation.Killed,
		"gooperators/defer.go:Counter.Inc:REMOVE_DEFER#1": mutation.TimedOut,
		"gooperators/defer.go:Gauge.Set:REMOVE_DEFER#1":   mutation.Lived,
	}
	for id, status := range want {
		m := byID[id]
		if m == nil {
			t.Errorf("no mutant %s", id)
			continue
		}
		if m.Status != status {
			t.Errorf("%s: got %s, want %s (%s)", id, m.Status, status, m.Reason)
		}
	}
}

// TestFixtureGaps checks what the trace says let each surviving mutant
// live.
func TestFixtureGaps(t *testing.T) {
	var log lockedBuilder
	dir, err := filepath.Abs("../../testdata/fixture")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := engine.Run(context.Background(), engine.Config{
		Dir:      dir,
		Patterns: []string{"./gaps", "./setup", "./setupmain", "./calc"},
		NoCache:  true,
		Log:      &log,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Warnings) > 0 {
		t.Errorf("warnings: %v", rep.Warnings)
	}
	if !strings.Contains(log.String(), "chimera: 0 killed mutants had no traced execution that could kill them\n") {
		t.Errorf("the trace missed a kill:\n%s", log.String())
	}
	type want struct {
		status     mutation.Status
		gap        mutation.Gap
		hint       string
		infectedBy []string
	}
	cases := map[string]want{
		"gaps/gaps.go:Over:CONDITIONALS_BOUNDARY#1":        {mutation.Lived, mutation.GapInput, "no test runs this with `x` equal to `limit`: add one, or the code behaves the same there", nil},
		"gaps/gaps.go:Over:CONDITIONALS_NEGATION#1":        {mutation.Killed, "", "", nil},
		"gaps/gaps.go:Scale:ARITHMETIC_BASE#1":             {mutation.Lived, mutation.GapPropagation, "TestScale changed this value, but nothing it checks saw the difference: add a case where the change reaches a result, or assert on what it affects (or the code is redundant)", []string{"TestScale"}},
		"gaps/gaps.go:Name:CONDITIONALS_NEGATION#1":        {mutation.Lived, mutation.GapInput, "no test runs this with `p == nil` true: add one, or the code behaves the same there", []string{"TestName"}},
		"gaps/gaps.go:Sign:CONDITIONALS_NEGATION#1":        {mutation.Lived, mutation.GapPropagation, "TestSign ran this with `x == 0` both true and false and passed with it flipped, so nothing they check depends on which way it goes: add a case where it does, or assert on what each way does (or the code is redundant)", []string{"TestSign"}},
		"gaps/gaps.go:Flip:INVERT_NEGATIVES#1":             {mutation.Lived, mutation.GapUnknown, "the trace can't compare float zeros' signs or NaNs, and no other run changed the value: add a case where `-x` and `+x` give different values, such as `x` nonzero, or the code behaves the same there", nil},
		"gaps/gaps.go:Times:ARITHMETIC_BASE#1":             {mutation.Killed, "", "", nil},
		"setup/setup.go:build:ARITHMETIC_BASE#1":           {mutation.Lived, mutation.GapPropagation, "changed during package setup (init or TestMain), which every test runs; tests may also change it, but nothing they check saw the difference: add a case where the change reaches a result, or assert on what it affects (or the code is redundant)", nil},
		"setup/setup.go:first:INVERT_LOOPCTRL#1":           {mutation.Lived, mutation.GapPropagation, "changed during package setup (init or TestMain), which every test runs; tests may also change it, but nothing they check saw the difference: add a case where the change reaches a result, or assert on what it affects (or the code is redundant)", nil},
		"setup/setup.go:first:INCREMENT_DECREMENT#1":       {mutation.Lived, mutation.GapPropagation, "changed during package setup (init or TestMain), which every test runs; tests may also change it, but nothing they check saw the difference: add a case where the change reaches a result, or assert on what it affects (or the code is redundant)", nil},
		"gaps/gaps.go:Any:CONDITIONALS_NEGATION#1":         {mutation.Lived, mutation.GapInput, "no test runs this with `p == nil` true and `ok` false: add one, or the code behaves the same there", []string{"TestAny"}},
		"gaps/gaps.go:Any:INVERT_LOGICAL#1":                {mutation.Lived, mutation.GapInput, "no test runs this with `p == nil` false and `ok` true: add one, or the code behaves the same there", nil},
		"gaps/gaps.go:Gate:CONDITIONALS_NEGATION#1":        {mutation.Lived, mutation.GapInput, "no test runs this with `a == b` false and `ok` true: add one, or the code behaves the same there", []string{"TestGate"}},
		"gaps/gaps.go:Both3:INVERT_LOGICAL#1":              {mutation.Lived, mutation.GapPropagation, "TestBoth3 changed this value, but nothing it checks saw the difference: add a case where the change reaches a result, or assert on what it affects (or the code is redundant)", []string{"TestBoth3"}},
		"gaps/gaps.go:Loop:INVERT_LOOPCTRL#1":              {mutation.Lived, mutation.GapPropagation, "TestLoop ran this with `continue` in effect, but nothing it checks saw the difference: add a case where the change reaches a result, or assert on what it affects (or the code is redundant)", []string{"TestLoop"}},
		"gaps/gaps.go:Loop:INCREMENT_DECREMENT#1":          {mutation.Lived, mutation.GapPropagation, "TestLoop ran this with `--` in effect, but nothing it checks saw the difference: add a case where the change reaches a result, or assert on what it affects (or the code is redundant)", []string{"TestLoop"}},
		"gaps/gaps.go:Bump:INCREMENT_DECREMENT#1":          {mutation.Lived, mutation.GapUnknown, "the guard can't see into this statement's operands, so the trace can't tell whether the mutant changed anything", nil},
		"gaps/gaps.go:Acc:INVERT_ASSIGNMENTS#1":            {mutation.Lived, mutation.GapUnknown, "the guard can't see into this statement's operands, so the trace can't tell whether the mutant changed anything", nil},
		"gaps/gaps.go:Acc:REMOVE_SELF_ASSIGNMENTS#1":       {mutation.Lived, mutation.GapUnknown, "the guard can't see into this statement's operands, so the trace can't tell whether the mutant changed anything", nil},
		"gaps/gaps.go:Mask2:INVERT_BITWISE#1":              {mutation.Lived, mutation.GapInput, "no test runs this where `a & b` and `a | b` give different values: add one, or the code behaves the same there", nil},
		"gaps/gaps.go:Sh:INVERT_BITWISE#1":                 {mutation.Lived, mutation.GapInput, "no test runs this where `x << n` and `x >> n` give different values: add one, or the code behaves the same there", nil},
		"setupmain/setupmain.go:Prepare:ARITHMETIC_BASE#1": {mutation.Lived, mutation.GapPropagation, "changed during package setup (init or TestMain), which every test runs; tests may also change it, but nothing they check saw the difference: add a case where the change reaches a result, or assert on what it affects (or the code is redundant)", nil},
		"gaps/gaps.go:Guard:CONDITIONALS_NEGATION#1":       {mutation.Lived, mutation.GapInput, "no test runs this with `ok` true: add one, or the code behaves the same there", nil},
		"gaps/gaps.go:Guard:INVERT_LOGICAL#1":              {mutation.Killed, "", "", nil},
		"gaps/gaps.go:Pair:INVERT_LOGICAL#1":               {mutation.Lived, mutation.GapInput, "no test runs this with `a` true and `b` false: add one, or the code behaves the same there", nil},
		"gaps/gaps.go:Chain:CONDITIONALS_NEGATION#1":       {mutation.Lived, mutation.GapInput, "no test runs this with `a > 0` false and `b > 0` true and `c > 0` true: add one, or the code behaves the same there", []string{"TestChain"}},
		"gaps/gaps.go:Chain:CONDITIONALS_NEGATION#2":       {mutation.Lived, mutation.GapInput, "no test runs this with `b > 0` false and `c > 0` true: add one, or the code behaves the same there", []string{"TestChain"}},
		"gaps/gaps.go:Inverse:CONDITIONALS_NEGATION#1":     {mutation.Lived, mutation.GapInput, "no test runs this with `a == b` true and `ok` true: add one, or the code behaves the same there", []string{"TestInverse"}},
		"gaps/gaps.go:Note:INVERT_LOGICAL#1":               {mutation.Lived, mutation.GapUnknown, "the mutant skips `count(n)`, whose side effects the trace can't see: assert on them, or add a case with `ok` true and `count(n)` false", nil},
		"gaps/gaps.go:Drift:ARITHMETIC_BASE#1":             {mutation.Lived, mutation.GapUnknown, "the trace can't compare float zeros' signs or NaNs, and no other run changed the value: add a case where `a + b` and `a - b` give different values, such as `b` nonzero, or the code behaves the same there", nil},
		"gaps/gaps.go:Below:CONDITIONALS_NEGATION#1":       {mutation.Lived, mutation.GapInput, "no test runs this with `x < y` true or false: add one, or the code behaves the same there", nil},
		"gaps/gaps.go:BelowOr:CONDITIONALS_NEGATION#1":     {mutation.Lived, mutation.GapInput, "no test runs this with `x < y` true and `ok` false: add one, or the code behaves the same there", []string{"TestBelowOr"}},
		"gaps/gaps.go:Nest:INVERT_LOGICAL#2":               {mutation.Lived, mutation.GapPropagation, "TestNest changed this value, but nothing it checks saw the difference: add a case with `c` true so the change reaches a result, or assert on what it affects (or the code is redundant)", []string{"TestNest"}},
		"gaps/gaps.go:Edge:CONDITIONALS_BOUNDARY#1":        {mutation.Lived, mutation.GapPropagation, "TestEdge changed this value, but nothing it checks saw the difference: add a case with `ok` true so the change reaches a result, or assert on what it affects (or the code is redundant)", []string{"TestEdge"}},
		"gaps/gaps.go:Or2:INVERT_LOGICAL#1":                {mutation.Lived, mutation.GapPropagation, "TestOr2 changed this value, but nothing it checks saw the difference: add a case where the change reaches a result, or assert on what it affects (or the code is redundant)", []string{"TestOr2"}},
		"gaps/gaps.go:Shout:REMOVE_SELF_ASSIGNMENTS#1":     {mutation.Lived, mutation.GapPropagation, "TestShout changed this value, but nothing it checks saw the difference: add a case where the change reaches a result, or assert on what it affects (or the code is redundant)", []string{"TestShout"}},
		"gaps/gaps.go:Back:INVERT_BITWISE#1":               {mutation.Lived, mutation.GapInput, "no test runs this where `x << n` and `x >> n` give different values: add one, or the code behaves the same there", nil},
		"gaps/gaps.go:Chain:CONDITIONALS_NEGATION#3":       {mutation.Lived, mutation.GapInput, "no test runs this with `c > 0` false: add one, or the code behaves the same there", []string{"TestChain"}},
	}
	byID := map[string]*mutation.Mutant{}
	for _, m := range rep.Mutants {
		byID[m.StableID] = m
		if m.Status == mutation.Lived && (m.Gap == "" || m.Hint == "") {
			t.Errorf("%s lived with no gap or hint: %q %q", m.StableID, m.Gap, m.Hint)
		}
	}
	for id, w := range cases {
		m := byID[id]
		if m == nil {
			t.Errorf("no mutant %s", id)
			continue
		}
		if m.Engine != mutation.EngineSchemata {
			t.Errorf("%s: engine %s (%s)", id, m.Engine, m.Reason)
		}
		if m.Status != w.status || m.Gap != w.gap || m.Hint != w.hint || !slices.Equal(m.InfectedBy, w.infectedBy) {
			t.Errorf("%s:\ngot  %s %q %q %v\nwant %s %q %q %v", id, m.Status, m.Gap, m.Hint, m.InfectedBy, w.status, w.gap, w.hint, w.infectedBy)
		}
	}
}

// lockedBuilder is a strings.Builder the run's goroutines can share as its
// log.
type lockedBuilder struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuilder) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuilder) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestUncatchableKillIsLogged checks the run counts a kill the trace said
// nothing could make: here only tests run together change the state the
// mutant needs.
func TestUncatchableKillIsLogged(t *testing.T) {
	var log lockedBuilder
	dir, err := filepath.Abs("../../testdata/fixture")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := engine.Run(context.Background(), engine.Config{
		Dir:      dir,
		Patterns: []string{"./shared"},
		NoCache:  true,
		Log:      &log,
	})
	if err != nil {
		t.Fatal(err)
	}
	const id = "shared/shared.go:Busy:CONDITIONALS_BOUNDARY#1"
	for _, m := range rep.Mutants {
		if m.StableID == id && m.Status != mutation.Killed {
			t.Fatalf("%s: got %s, want KILLED", id, m.Status)
		}
	}
	if want := "chimera: 1 killed mutants had no traced execution that could kill them: " + id + "\n"; !strings.Contains(log.String(), want) {
		t.Errorf("missing %q in:\n%s", want, log.String())
	}
}

func writeModule(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files["go.mod"] = "module example.com/m\n\ngo 1.27.4\n"
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestConstMutantBreakingAnotherFile checks a mutant whose compile error
// lands outside its own file is NOT VIABLE, not blamed on the machine.
func TestConstMutantBreakingAnotherFile(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"p/a.go":      "package p\n\nconst N = 1 + 2\n",
		"p/b.go":      "package p\n\nvar Arr [N]int\n",
		"p/p_test.go": "package p\n\nimport \"testing\"\n\nfunc TestArr(t *testing.T) {\n\tif len(Arr) != 3 {\n\t\tt.Fatal(len(Arr))\n\t}\n}\n",
	})
	rep, err := engine.Run(context.Background(), engine.Config{Dir: dir, NoCache: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range rep.Mutants {
		if m.StableID != "p/a.go:N:ARITHMETIC_BASE#1" {
			continue
		}
		if m.Status != mutation.NotViable || !strings.Contains(m.Reason, "b.go:3:") {
			t.Fatalf("got %s (%s), want NOT VIABLE from b.go", m.Status, m.Reason)
		}
		return
	}
	t.Fatal("no mutant p/a.go:N:ARITHMETIC_BASE#1")
}

// TestMutantKeepsLogicalParent checks --mutant on a negation on the left of
// && still traces the && it needs for its gap, without judging it.
func TestMutantKeepsLogicalParent(t *testing.T) {
	dir, err := filepath.Abs("../../testdata/fixture")
	if err != nil {
		t.Fatal(err)
	}
	const id = "gaps/gaps.go:Guard:CONDITIONALS_NEGATION#1"
	rep, err := engine.Run(context.Background(), engine.Config{
		Dir:      dir,
		Patterns: []string{"./gaps"},
		Mutant:   id,
		NoCache:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Mutants) != 1 || rep.Mutants[0].StableID != id {
		t.Fatalf("reported %d mutants, want only %s", len(rep.Mutants), id)
	}
	m := rep.Mutants[0]
	const hint = "no test runs this with `ok` true: add one, or the code behaves the same there"
	if m.Status != mutation.Lived || m.Gap != mutation.GapInput || m.Hint != hint {
		t.Errorf("got %s %q %q (%s), want LIVED input %q", m.Status, m.Gap, m.Hint, m.Reason, hint)
	}
}

// TestSetupTraceFailureWarns checks a setup trace that fails says so,
// since gaps then can't tell setup's changes from the tests'.
func TestSetupTraceFailureWarns(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"p/p.go": "package p\n\nfunc Add(a, b int) int { return a + b }\n",
		"p/p_test.go": `package p

import (
	"flag"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	flag.Parse()
	if flag.Lookup("test.run").Value.String() == "^$" {
		os.Exit(2)
	}
	os.Exit(m.Run())
}

func TestAdd(t *testing.T) {
	if Add(1, 2) != 3 {
		t.Fatal("Add")
	}
}
`,
	})
	rep, err := engine.Run(context.Background(), engine.Config{Dir: dir, NoCache: true})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(rep.Warnings, func(w string) bool { return strings.Contains(w, "package setup failed while tracing") }) {
		t.Errorf("no warning about the setup trace: %v", rep.Warnings)
	}
}

// TestJudgeTestsRestrictsJudging judges a package with one of its two tests
// and checks only the mutants that test reaches are judged, by it alone.
func TestJudgeTestsRestrictsJudging(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"p/p.go":      "package p\n\nfunc Add(a, b int) int { return a + b }\n\nfunc Less(a, b int) bool { return a < b }\n",
		"p/a_test.go": "package p\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 3) != 5 {\n\t\tt.Fatal(Add(2, 3))\n\t}\n}\n",
		"p/l_test.go": "package p\n\nimport \"testing\"\n\nfunc TestLess(t *testing.T) {\n\tif !Less(1, 2) || Less(2, 1) {\n\t\tt.Fatal(Less(1, 2))\n\t}\n}\n",
	})
	var log lockedBuilder
	rep, err := engine.Run(context.Background(), engine.Config{Dir: dir, NoCache: true, Log: &log, JudgeTests: map[string][]string{"example.com/m/p": {"TestLess"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range rep.Mutants {
		switch m.Site.Func {
		case "Add":
			if m.Status != mutation.NotCovered {
				t.Errorf("%s is %s, want NOT COVERED: only TestAdd reaches it", m.StableID, m.Status)
			}
		case "Less":
			if m.Status == mutation.Killed && m.KilledBy != "TestLess" {
				t.Errorf("%s was killed by %s", m.StableID, m.KilledBy)
			}
			if m.Status == mutation.NotCovered {
				t.Errorf("%s wasn't judged", m.StableID)
			}
		}
	}
	if want := "chimera: example.com/m/p: judging with 1 of its 2 tests, which reach 2 of its 3 mutants\n"; !strings.Contains(log.String(), want) {
		t.Errorf("missing %q in:\n%s", want, log.String())
	}
}

func allOperators() map[mutation.Operator]bool {
	enabled := map[mutation.Operator]bool{}
	for _, op := range mutation.AllOperators() {
		enabled[op] = true
	}
	return enabled
}

// TestFixtureGoOperators checks the Go operators' verdicts and what the
// trace says let each survivor live.
func TestFixtureGoOperators(t *testing.T) {
	var log lockedBuilder
	dir, err := filepath.Abs("../../testdata/fixture")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := engine.Run(context.Background(), engine.Config{
		Dir:       dir,
		Patterns:  []string{"./gooperators"},
		Operators: allOperators(),
		NoCache:   true,
		Log:       &log,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Warnings) > 0 {
		t.Errorf("warnings: %v", rep.Warnings)
	}
	if !strings.Contains(log.String(), "chimera: 0 killed mutants had no traced execution that could kill them\n") {
		t.Errorf("the trace missed a kill:\n%s", log.String())
	}
	type want struct {
		status     mutation.Status
		gap        mutation.Gap
		hint       string
		infectedBy []string
	}
	const fromSetup = "changed during package setup (init or TestMain), which every test runs; tests may also change it, but nothing they check saw the difference: add a case where the change reaches a result, or assert on what it affects (or the code is redundant)"
	cases := map[string]want{
		"gooperators/nilerr.go:Parse:NIL_ERROR#1":         {mutation.Killed, "", "", nil},
		"gooperators/nilerr.go:Atoi:NIL_ERROR#1":          {mutation.Lived, mutation.GapInput, "no test returns a non-nil error here: add a case where `err` is non-nil, or the code behaves the same there", nil},
		"gooperators/nilerr.go:Run:NIL_ERROR#1":           {mutation.Killed, "", "", nil},
		"gooperators/nilerr.go:Fetch:NIL_ERROR#1":         {mutation.Killed, "", "", nil},
		"gooperators/nilerr.go:Lookup:NIL_ERROR#1":        {mutation.Killed, "", "", nil},
		"gooperators/nilerr.go:Positive:NIL_ERROR#1":      {mutation.Lived, mutation.GapInput, "no test returns a non-nil error here: add a case where `Check(n)` fails, or the code behaves the same there", nil},
		"gooperators/check.go:Check:NIL_ERROR#1":          {mutation.Lived, mutation.GapPropagation, "TestCheck got nil in place of a non-nil error here, but nothing it checks saw the difference: add a case where the change reaches a result, or assert on what it affects (or the code is redundant)", []string{"TestCheck"}},
		"gooperators/zerobody.go:Describe:ZERO_BODY#1":    {mutation.Lived, mutation.GapPropagation, "TestDescribe called this with its body replaced by zero results, but nothing it checks saw the difference: add a case where the change reaches a result, or assert on what it affects (or the code is redundant)", []string{"TestDescribe"}},
		"gooperators/zerobody.go:Touch:ZERO_BODY#1":       {mutation.Lived, mutation.GapPropagation, "TestTouch called this with its body skipped, but nothing it checks saw the difference: add a case where the change reaches a result, or assert on what it affects (or the code is redundant)", []string{"TestTouch"}},
		"gooperators/zerobody.go:Split:ZERO_BODY#1":       {mutation.Killed, "", "", nil},
		"gooperators/zerobody.go:Largest:ZERO_BODY#1":     {mutation.Killed, "", "", nil},
		"gooperators/zerobody.go:ParseURL:ZERO_BODY#1":    {mutation.Killed, "", "", nil},
		"gooperators/zerobody.go:parseURL:ZERO_BODY#1":    {mutation.Killed, "", "", nil},
		"gooperators/zerobody.go:Deadline:ZERO_BODY#1":    {mutation.Killed, "", "", nil},
		"gooperators/zerobody.go:Wait:ZERO_BODY#1":        {mutation.Killed, "", "", nil},
		"gooperators/defer.go:Counter.Inc:REMOVE_DEFER#1": {mutation.TimedOut, "", "", nil},
		"gooperators/defer.go:Gauge.Set:REMOVE_DEFER#1":   {mutation.Lived, mutation.GapPropagation, "TestGauge ran this without the defer, but nothing it checks saw the difference: add a case where the change reaches a result, or assert on what it affects (or the code is redundant)", []string{"TestGauge"}},
		"gooperators/setup.go:load:ZERO_BODY#1":           {mutation.Lived, mutation.GapPropagation, fromSetup, nil},
		"gooperators/setup.go:countLoad:ZERO_BODY#1":      {mutation.Lived, mutation.GapPropagation, fromSetup, nil},
		"gooperators/setup.go:load:REMOVE_DEFER#1":        {mutation.Lived, mutation.GapPropagation, fromSetup, nil},
	}
	byID := map[string]*mutation.Mutant{}
	for _, m := range rep.Mutants {
		byID[m.StableID] = m
	}
	for id, w := range cases {
		m := byID[id]
		if m == nil {
			t.Errorf("no mutant %s", id)
			continue
		}
		if m.Engine != mutation.EngineSchemata {
			t.Errorf("%s: engine %s (%s)", id, m.Engine, m.Reason)
		}
		if m.Status != w.status || m.Gap != w.gap || m.Hint != w.hint || !slices.Equal(m.InfectedBy, w.infectedBy) {
			t.Errorf("%s:\ngot  %s %q %q %v\nwant %s %q %q %v", id, m.Status, m.Gap, m.Hint, m.InfectedBy, w.status, w.gap, w.hint, w.infectedBy)
		}
	}
}

// TestMutantEnablesItsOperator re-judges a Go operator's mutant by ID
// without enabling the Go operators, as a --mutant run copied from a report
// would.
func TestMutantEnablesItsOperator(t *testing.T) {
	dir, err := filepath.Abs("../../testdata/fixture")
	if err != nil {
		t.Fatal(err)
	}
	const id = "gooperators/nilerr.go:Atoi:NIL_ERROR#1"
	rep, err := engine.Run(context.Background(), engine.Config{Dir: dir, Patterns: []string{"./gooperators"}, Mutant: id, NoCache: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Mutants) != 1 || rep.Mutants[0].StableID != id || rep.Mutants[0].Status != mutation.Lived {
		t.Fatalf("got %v, want %s LIVED", rep.Mutants, id)
	}
}
