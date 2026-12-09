package report_test

import (
	"encoding/json"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Broderick-Westrope/chimera/internal/engine"
	"github.com/Broderick-Westrope/chimera/internal/mutation"
	"github.com/Broderick-Westrope/chimera/internal/report"
)

const src = "package p\n\nfunc Add(a, b int) int { return a + b }\n\nfunc Less(a, b int) bool { return a < b }\n"

// gapReport has a LIVED mutant of each gap, and one KILLED, in a file p.go
// holding src.
func gapReport(t *testing.T) *engine.Report {
	t.Helper()
	fset := token.NewFileSet()
	tf := fset.AddFile("p.go", -1, len(src))
	tf.SetLinesForContent([]byte(src))
	file := &mutation.File{Path: "/m/p/p.go", Rel: "p/p.go", Src: []byte(src), Pkg: &mutation.Package{Path: "example.com/m/p", Fset: fset}}
	site := func(fn string, tok token.Token, op string) *mutation.Site {
		return &mutation.Site{File: file, Tok: tok, OpPos: tf.Pos(strings.Index(src, op)), Func: fn}
	}
	swap := func(s *mutation.Site, to token.Token) []mutation.Edit {
		at := tf.Offset(s.OpPos)
		return []mutation.Edit{{Start: at, End: at + len(s.Tok.String()), Text: to.String()}}
	}
	add := site("Add", token.ADD, "+ b")
	less := site("Less", token.LSS, "< b")
	mutants := []*mutation.Mutant{
		{StableID: "p/p.go:Add:ARITHMETIC_BASE#1", Site: add, Operator: mutation.ArithmeticBase, Edits: swap(add, token.SUB), Status: mutation.Lived, Engine: mutation.EngineSchemata,
			TestsRun: []string{"TestAdd"}, Gap: mutation.GapPropagation, Hint: "TestAdd changed this value and passed", InfectedBy: []string{"TestAdd"}},
		{StableID: "p/p.go:Less:CONDITIONALS_BOUNDARY#1", Site: less, Operator: mutation.ConditionalsBoundary, Edits: swap(less, token.LEQ), Status: mutation.Lived, Engine: mutation.EngineSchemata,
			TestsRun: []string{"TestLess"}, Gap: mutation.GapInput, Hint: "no test runs this with `a` equal to `b`"},
		{StableID: "p/p.go:Less:CONDITIONALS_NEGATION#1", Site: less, Operator: mutation.ConditionalsNegation, Edits: swap(less, token.GEQ), Status: mutation.Lived, Engine: mutation.EngineClassic,
			TestsRun: []string{"TestLess"}, Gap: mutation.GapUnknown, Hint: "the classic engine judged it"},
		{StableID: "p/p.go:Add:INVERT_NEGATIVES#1", Site: add, Operator: mutation.InvertNegatives, Edits: swap(add, token.ADD), Status: mutation.Killed, Engine: mutation.EngineSchemata, KilledBy: "TestAdd"},
	}
	return &engine.Report{Mutants: mutants, Reached: map[string][]string{}}
}

func TestTextGaps(t *testing.T) {
	var b strings.Builder
	report.Text(&b, gapReport(t))
	got := b.String()
	for _, want := range []string{
		"LIVED       p/p.go:3:35 ARITHMETIC_BASE\n            id: p/p.go:Add:ARITHMETIC_BASE#1\n            - func Add(a, b int) int { return a + b }\n            + func Add(a, b int) int { return a - b }\n            reached by TestAdd\n            propagation gap: TestAdd changed this value and passed\n",
		"            input gap: no test runs this with `a` equal to `b`\n",
		"            unknown gap: the classic engine judged it\n",
		"Lived by gap:\n  ARITHMETIC_BASE          propagation 1\n  CONDITIONALS_BOUNDARY    input 1\n  CONDITIONALS_NEGATION    unknown 1\nEngines:",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing:\n%s\nin:\n%s", want, got)
		}
	}
	if strings.Count(got, " gap: ") != 3 {
		t.Errorf("want a gap line for each LIVED mutant only:\n%s", got)
	}
}

func TestJSONGaps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.json")
	if err := report.JSON(path, gapReport(t)); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Gaps    map[string]map[string]int `json:"gaps"`
		Mutants []struct {
			ID         string   `json:"id"`
			Gap        string   `json:"gap"`
			Hint       string   `json:"hint"`
			InfectedBy []string `json:"infected_by"`
		} `json:"mutants"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	wantGaps := map[string]map[string]int{
		"ARITHMETIC_BASE":       {"propagation": 1},
		"CONDITIONALS_BOUNDARY": {"input": 1},
		"CONDITIONALS_NEGATION": {"unknown": 1},
	}
	if !reflect.DeepEqual(got.Gaps, wantGaps) {
		t.Errorf("gaps: got %v, want %v", got.Gaps, wantGaps)
	}
	byID := map[string]int{}
	for i, m := range got.Mutants {
		byID[m.ID] = i
	}
	add := got.Mutants[byID["p/p.go:Add:ARITHMETIC_BASE#1"]]
	if add.Gap != "propagation" || add.Hint != "TestAdd changed this value and passed" || !slices.Equal(add.InfectedBy, []string{"TestAdd"}) {
		t.Errorf("propagation mutant: got %+v", add)
	}
	if b := got.Mutants[byID["p/p.go:Less:CONDITIONALS_BOUNDARY#1"]]; b.Gap != "input" || b.InfectedBy != nil {
		t.Errorf("input mutant: got %+v", b)
	}
	if k := got.Mutants[byID["p/p.go:Add:INVERT_NEGATIVES#1"]]; k.Gap != "" || k.Hint != "" {
		t.Errorf("killed mutant has a gap: %+v", k)
	}
	if !strings.Contains(string(data), `"infected_by": [`) {
		t.Errorf("no infected_by field:\n%s", data)
	}
}

// TestWeakenedCountsAsASurvivor checks a WEAKENED mutant counts against
// efficacy and by its gap, as a LIVED one does.
func TestWeakenedCountsAsASurvivor(t *testing.T) {
	rep := gapReport(t)
	rep.Ratchet = &engine.Ratchet{}
	rep.Mutants[0].Status = mutation.Weakened
	rep.Mutants[0].KilledOnBaseBy = "TestAddBase"
	var b strings.Builder
	report.Text(&b, rep)
	for _, want := range []string{"Test efficacy: 25.00%\n", "  ARITHMETIC_BASE          propagation 1\n"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in:\n%s", want, b.String())
		}
	}
}

// TestWeakenedIsGroupedByKiller checks WEAKENED mutants are listed under
// one header per base test that killed them, the largest group first, and
// that a header says when the killer's own file is unchanged.
func TestWeakenedIsGroupedByKiller(t *testing.T) {
	rep := gapReport(t)
	rep.Ratchet = &engine.Ratchet{}
	for i, killer := range []string{"TestShared", "TestLess", "TestShared"} {
		m := rep.Mutants[i]
		m.Status = mutation.Weakened
		m.KilledOnBaseBy = killer
		m.KillerFileUnchanged = killer == "TestShared"
	}
	var b strings.Builder
	report.Text(&b, rep)
	got := b.String()
	shared := strings.Index(got, "Killed on the base by TestShared (example.com/m/p), 2 mutants; its file is unchanged, so what changed is shared test code: helpers, TestMain or testdata:\n")
	less := strings.Index(got, "Killed on the base by TestLess (example.com/m/p), 1 mutant:\n")
	if shared < 0 || less < 0 || shared > less {
		t.Fatalf("want the TestShared group, then the TestLess one:\n%s", got)
	}
	group := got[shared:less]
	if strings.Count(group, "\nWEAKENED ") != 2 || !strings.Contains(group, "p/p.go:Add:ARITHMETIC_BASE#1") || !strings.Contains(group, "p/p.go:Less:CONDITIONALS_NEGATION#1") {
		t.Errorf("the TestShared group doesn't hold its two mutants:\n%s", group)
	}
}

func failToPassReport() *engine.Report {
	return &engine.Report{Reached: map[string][]string{}, FailToPass: &engine.FailToPass{
		Changed:        []string{"clamp/clamp.go", "clamp/limit.go"},
		NotChecked:     []string{"clamp/clamp_linux.go"},
		Unmapped:       []string{"other/other.go"},
		KeptFromBranch: []string{"README.md", "go.mod"},
		BaseModules:    true,
		Packages: []engine.FailToPassPackage{
			{
				ImportPath:               "example.com/m/clamp",
				CodeChanged:              true,
				RegressionTests:          []string{"TestA", "TestB", "TestC", "TestD", "TestE", "TestF"},
				FilesLeftOut:             []string{"clamp/export_test.go"},
				FilesLeftOutTransitively: []string{"clamp/limit_test.go"},
				FailingForOtherReasons:   []string{"TestGit"},
				TimedOut:                 []string{"TestHang"},
				FlakyOnOld:               []string{"TestFlaky"},
			},
			{ImportPath: "example.com/m/limit", CodeChanged: true, TestedByCompilation: true, NewTestsNotBuilt: []string{"TestNew"}, CompileErrors: "./limit_test.go:5:9: undefined: New\n"},
			{ImportPath: "example.com/m/empty", CodeChanged: true, NoTests: true, OutputTruncated: true},
			{ImportPath: "example.com/m/integration"},
			{ImportPath: "example.com/m/chain", CodeChanged: true, NotBuilt: true, CompileErrors: "./h6_test.go:3:30: undefined: h5\n"},
		},
	}}
}

func TestTextFailToPass(t *testing.T) {
	var b strings.Builder
	report.Text(&b, failToPassReport())
	got := b.String()
	for _, want := range []string{
		"Fail-to-pass example.com/m/clamp:\n" +
			"  regression tests: TestA, TestB, TestC, TestD, TestE and 1 more\n" +
			"  timed out on the old code: TestHang\n" +
			"  failing for other reasons, on the old code and the branch's: TestGit\n" +
			"  test files left out, since they need the branch's code: clamp/export_test.go\n" +
			"  test files left out, since they use one left out: clamp/limit_test.go\n",
		"Fail-to-pass example.com/m/limit:\n  tested by compilation: TestNew, new on the branch, doesn't build without the branch's code\n    ./limit_test.go:5:9: undefined: New\n",
		"Fail-to-pass example.com/m/empty:\n  test output passed 256 KiB and was cut, so tests whose results it lost were run again\n  no tests\n",
		"  failed once on the old code and passed when run again: TestFlaky\n",
		"Fail-to-pass example.com/m/chain:\n  not checked: its tests still don't build on the old code after leaving test files out for five rounds\n    ./h6_test.go:3:30: undefined: h5\n",
		"Fail-to-pass: changed files not checked on this platform: clamp/clamp_linux.go\n",
		"Fail-to-pass: changed files undone, but in no package whose tests ran: other/other.go\n",
		"Fail-to-pass: changed files kept as the branch has them: README.md, go.mod\n",
		"Fail-to-pass: the old code imports a dependency the branch removed, so the old run used the merge base's go.mod, go.sum and vendor/\n",
		"Fail-to-pass: 6 regression tests, 1 package tested by compilation; 2 of 4 changed packages have no regression test",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing:\n%s\nin:\n%s", want, got)
		}
	}
	if strings.Contains(got, "UNTESTED") {
		t.Errorf("a tested change is reported UNTESTED:\n%s", got)
	}
}

func TestTextUntestedChange(t *testing.T) {
	rep := &engine.Report{Reached: map[string][]string{}, FailToPass: &engine.FailToPass{
		Untested: true,
		Changed:  []string{"clamp/clamp.go"},
		Packages: []engine.FailToPassPackage{{ImportPath: "example.com/m/clamp"}},
	}}
	var b strings.Builder
	report.Text(&b, rep)
	for _, want := range []string{
		"UNTESTED    no test fails when this change is undone\n            changed: clamp/clamp.go\n",
		"Fail-to-pass example.com/m/clamp:\n  no test fails on the old code and passes on the branch's\n",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing:\n%s\nin:\n%s", want, b.String())
		}
	}
}

func TestTextNothingToUndo(t *testing.T) {
	rep := &engine.Report{Reached: map[string][]string{}, FailToPass: &engine.FailToPass{NotChecked: []string{"x_linux.go"}}}
	var b strings.Builder
	report.Text(&b, rep)
	if want := "Fail-to-pass: nothing checked: no changed file goes into the build of a package whose tests the run's patterns name, on this platform\n"; !strings.Contains(b.String(), want) {
		t.Errorf("missing:\n%s\nin:\n%s", want, b.String())
	}
}

func TestJSONFailToPass(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.json")
	if err := report.JSON(path, failToPassReport()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	type pkg struct {
		Package                string   `json:"package"`
		CodeChanged            bool     `json:"code_changed"`
		RegressionTests        []string `json:"regression_tests"`
		TestedByCompilation    bool     `json:"tested_by_compilation"`
		CompileErrors          string   `json:"compile_errors"`
		NewTestsNotBuilt       []string `json:"new_tests_not_built"`
		FilesLeftOut           []string `json:"files_left_out"`
		FilesTransitively      []string `json:"files_left_out_transitively"`
		FailingForOtherReasons []string `json:"failing_for_other_reasons"`
		TimedOut               []string `json:"timed_out"`
		FlakyOnOld             []string `json:"flaky_on_old"`
		NotBuilt               bool     `json:"not_built"`
		Truncated              bool     `json:"output_truncated"`
		NoTests                bool     `json:"no_tests"`
	}
	var got struct {
		FailToPass struct {
			Untested   bool     `json:"untested"`
			Changed    []string `json:"changed"`
			NotChecked []string `json:"not_checked"`
			Unmapped   []string `json:"unmapped"`
			Kept       []string `json:"kept_from_branch"`
			Base       bool     `json:"base_modules"`
			Packages   []pkg    `json:"packages"`
		} `json:"fail_to_pass"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	f := got.FailToPass
	if f.Untested || !slices.Equal(f.Changed, []string{"clamp/clamp.go", "clamp/limit.go"}) || !slices.Equal(f.NotChecked, []string{"clamp/clamp_linux.go"}) || !slices.Equal(f.Unmapped, []string{"other/other.go"}) || !slices.Equal(f.Kept, []string{"README.md", "go.mod"}) || len(f.Packages) != 5 {
		t.Fatalf("fail_to_pass = %+v", f)
	}
	want := pkg{Package: "example.com/m/clamp", CodeChanged: true, RegressionTests: []string{"TestA", "TestB", "TestC", "TestD", "TestE", "TestF"}, NewTestsNotBuilt: []string{}, FilesLeftOut: []string{"clamp/export_test.go"}, FilesTransitively: []string{"clamp/limit_test.go"}, FailingForOtherReasons: []string{"TestGit"}, TimedOut: []string{"TestHang"}, FlakyOnOld: []string{"TestFlaky"}}
	if !reflect.DeepEqual(f.Packages[0], want) {
		t.Errorf("package = %+v, want %+v", f.Packages[0], want)
	}
	if p := f.Packages[1]; !p.TestedByCompilation || p.CompileErrors == "" || p.RegressionTests == nil || !slices.Equal(p.NewTestsNotBuilt, []string{"TestNew"}) {
		t.Errorf("tested-by-compilation package = %+v, want its errors and an empty list of regression tests", p)
	}
	if !f.Packages[2].Truncated {
		t.Errorf("empty = %+v, want its output marked truncated", f.Packages[2])
	}
	if !f.Base {
		t.Error("base_modules is false")
	}
	if !f.Packages[4].NotBuilt {
		t.Errorf("chain = %+v, want not built", f.Packages[4])
	}
	if !strings.Contains(string(data), `"fail_to_pass": {`) {
		t.Errorf("no fail_to_pass field:\n%s", data)
	}
}
