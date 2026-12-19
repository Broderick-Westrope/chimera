package mutation_test

import (
	"go/ast"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Broderick-Westrope/chimera/internal/mutation"
)

func writeModule(t *testing.T, src string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":      "module example.com/m\n\ngo 1.27.4\n",
		"p/p.go":      src,
		"p/p_test.go": "package p\n",
	}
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

func findAll(t *testing.T, src string) map[string]*mutation.Mutant {
	t.Helper()
	return findWith(t, src, mutation.FindConfig{})
}

func findWith(t *testing.T, src string, cfg mutation.FindConfig) map[string]*mutation.Mutant {
	t.Helper()
	prog, err := mutation.Load(mutation.LoadConfig{Dir: writeModule(t, src), Patterns: []string{"./..."}})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*mutation.Mutant{}
	for _, s := range mutation.Find(prog, cfg) {
		for _, m := range s.Mutants {
			out[m.StableID] = m
		}
	}
	return out
}

func TestStableIDsSurviveUnrelatedEdits(t *testing.T) {
	base := "package p\n\nfunc Clamp(x, lo int) int {\n\tif x < lo {\n\t\treturn lo\n\t}\n\treturn x + 1\n}\n"
	edited := strings.Replace(base, "package p\n", "package p\n\nfunc Other(a, b int) bool { return a < b && a+b > 0 }\n", 1)
	before, after := findAll(t, base), findAll(t, edited)
	for id, m := range before {
		got := after[id]
		if got == nil {
			t.Errorf("%s disappeared after an unrelated edit", id)
			continue
		}
		if got.Original() != m.Original() || got.Mutated() != m.Mutated() {
			t.Errorf("%s now names a different mutant: %q", id, got.Mutated())
		}
	}
}

func TestViabilityAndSkips(t *testing.T) {
	src := `package p

type Num interface{ ~int | ~float64 }

func F(s string, x int, f float64, xs []int) (string, int, float64) {
	s += "x"
	x *= 0
	f *= 0
	for _, v := range xs {
		switch v {
		case 1:
			x++
			continue
		}
	}
	for {
		switch x {
		case 2:
			break
		}
		return s, x * 0, f
	}
}
`
	got := findAll(t, src)
	tests := map[string]struct {
		status mutation.Status
		absent bool
	}{
		"p/p.go:F:INVERT_ASSIGNMENTS#1": {status: mutation.NotViable}, // s -= "x"
		"p/p.go:F:INVERT_ASSIGNMENTS#2": {status: mutation.NotViable}, // x /= 0
		"p/p.go:F:INVERT_ASSIGNMENTS#3": {status: mutation.Pending},   // f /= 0 is legal
		"p/p.go:F:ARITHMETIC_BASE#1":    {status: mutation.NotViable}, // x / 0
		"p/p.go:F:INVERT_LOOPCTRL#1":    {status: mutation.Pending},   // the break in the second loop
		"p/p.go:F:INVERT_LOOPCTRL#2":    {absent: true},               // the tail continue in a case is skipped
		"p/p.go:Num:INVERT_BITWISE#1":   {absent: true},               // type set, not an operator
	}
	for id, tc := range tests {
		m := got[id]
		if tc.absent {
			if m != nil {
				t.Errorf("%s should not be a mutant", id)
			}
			continue
		}
		if m == nil {
			t.Errorf("no mutant %s", id)
			continue
		}
		if m.Status != tc.status {
			t.Errorf("%s: got %s, want %s (%s)", id, m.Status, tc.status, m.Reason)
		}
	}
}

func TestConstantOverflowIsNotViable(t *testing.T) {
	src := `package p

import "math"

func F() (uint8, int, uint8, uint8) {
	var m uint8 = 255 - 1
	x := math.MaxInt64 - 1
	var below uint8 = 3 + 4
	var fine uint8 = 4 + 3
	return m, x, below, fine
}
`
	got := findAll(t, src)
	tests := map[string]mutation.Status{
		"p/p.go:F:ARITHMETIC_BASE#1": mutation.NotViable, // uint8(255 + 1)
		"p/p.go:F:ARITHMETIC_BASE#2": mutation.NotViable, // math.MaxInt64 + 1
		"p/p.go:F:ARITHMETIC_BASE#3": mutation.NotViable, // uint8(3 - 4)
		"p/p.go:F:ARITHMETIC_BASE#4": mutation.Pending,   // uint8(4 - 3)
	}
	for id, want := range tests {
		m := got[id]
		if m == nil {
			t.Errorf("no mutant %s", id)
			continue
		}
		if m.Status != want {
			t.Errorf("%s: got %s, want %s (%s)", id, m.Status, want, m.Reason)
		}
	}
}

func TestLogicalPosition(t *testing.T) {
	type pos struct {
		logical  mutation.LogicalPos
		parent   string
		inverted bool
	}
	tests := map[string]struct {
		expr string
		want map[string]pos
	}{
		"a && b": {
			expr: "a > 0 && b > 0",
			want: map[string]pos{
				"a > 0 && b > 0": {mutation.LogicalNone, "", false},
				"a > 0":          {mutation.LogicalLeft, "a > 0 && b > 0", false},
				"b > 0":          {mutation.LogicalRight, "a > 0 && b > 0", false},
			},
		},
		"a && b && c": {
			expr: "a > 0 && b > 0 && c > 0",
			want: map[string]pos{
				"a > 0 && b > 0 && c > 0": {mutation.LogicalNone, "", false},
				"a > 0 && b > 0":          {mutation.LogicalLeft, "a > 0 && b > 0 && c > 0", false},
				"a > 0":                   {mutation.LogicalNested, "a > 0 && b > 0", false},
				"b > 0":                   {mutation.LogicalNested, "a > 0 && b > 0", false},
				"c > 0":                   {mutation.LogicalRight, "a > 0 && b > 0 && c > 0", false},
			},
		},
		"a && (b || c)": {
			expr: "a > 0 && (b > 0 || c > 0)",
			want: map[string]pos{
				"a > 0 && (b > 0 || c > 0)": {mutation.LogicalNone, "", false},
				"a > 0":                     {mutation.LogicalLeft, "a > 0 && (b > 0 || c > 0)", false},
				"b > 0 || c > 0":            {mutation.LogicalRight, "a > 0 && (b > 0 || c > 0)", false},
				"b > 0":                     {mutation.LogicalNested, "b > 0 || c > 0", false},
				"c > 0":                     {mutation.LogicalNested, "b > 0 || c > 0", false},
			},
		},
		"!(a < b) && c": {
			expr: "!(a < b) && c > 0",
			want: map[string]pos{
				"!(a < b) && c > 0": {mutation.LogicalNone, "", false},
				"a < b":             {mutation.LogicalLeft, "!(a < b) && c > 0", true},
				"c > 0":             {mutation.LogicalRight, "!(a < b) && c > 0", false},
			},
		},
		"(a < b) || c": {
			expr: "(a < b) || c > 0",
			want: map[string]pos{
				"(a < b) || c > 0": {mutation.LogicalNone, "", false},
				"a < b":            {mutation.LogicalLeft, "(a < b) || c > 0", false},
				"c > 0":            {mutation.LogicalRight, "(a < b) || c > 0", false},
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			src := "package p\n\nfunc F(a, b, c int) bool { return " + tc.expr + " }\n"
			prog, err := mutation.Load(mutation.LoadConfig{Dir: writeModule(t, src), Patterns: []string{"./..."}})
			if err != nil {
				t.Fatal(err)
			}
			text := func(f *mutation.File, n ast.Node) string {
				if n == nil {
					return ""
				}
				fset := f.Pkg.Fset
				return string(f.Src[fset.Position(n.Pos()).Offset:fset.Position(n.End()).Offset])
			}
			got := map[string]pos{}
			for _, s := range mutation.Find(prog, mutation.FindConfig{}) {
				var parent ast.Node
				if s.LogicalParent != nil {
					parent = s.LogicalParent
				}
				got[text(s.File, s.Node)] = pos{s.Logical, text(s.File, parent), s.LogicalInverted}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %v\nwant %v", got, tc.want)
			}
		})
	}
}

func TestIncludeAdmitsMutantsOutsideTheLines(t *testing.T) {
	src := "package p\n\nfunc Add(a, b int) int { return a + b }\n\nfunc Less(a, b int) bool { return a < b }\n"
	prog, err := mutation.Load(mutation.LoadConfig{Dir: writeModule(t, src), Patterns: []string{"./..."}})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]*mutation.Mutant{}
	sites := mutation.Find(prog, mutation.FindConfig{
		Lines:      func(_ string, line int) bool { return line == 3 },
		IncludeIDs: map[string]struct{}{"p/p.go:Less:CONDITIONALS_NEGATION#1": {}},
	})
	for _, s := range sites {
		for _, m := range s.Mutants {
			got[m.StableID] = m
		}
	}
	want := map[string]bool{
		"p/p.go:Add:ARITHMETIC_BASE#1":        false,
		"p/p.go:Less:CONDITIONALS_NEGATION#1": true,
	}
	if ids := slices.Sorted(maps.Keys(got)); !slices.Equal(ids, slices.Sorted(maps.Keys(want))) {
		t.Fatalf("mutants = %v, want %v", ids, slices.Sorted(maps.Keys(want)))
	}
	for id, includedOnly := range want {
		if got[id].IncludedOnly != includedOnly {
			t.Errorf("%s: IncludedOnly = %v, want %v", id, got[id].IncludedOnly, includedOnly)
		}
	}
}

func TestIncludeAdmitsGoOperatorMutantsOutsideTheLines(t *testing.T) {
	src := "package p\n\nimport \"errors\"\n\nfunc Run(f func()) error {\n\tdefer f()\n\tf()\n\treturn errors.New(\"x\")\n}\n"
	want := []string{"p/p.go:Run:NIL_ERROR#1", "p/p.go:Run:REMOVE_DEFER#1", "p/p.go:Run:ZERO_BODY#1"}
	include := map[string]struct{}{}
	for _, id := range want {
		include[id] = struct{}{}
	}
	got := findWith(t, src, mutation.FindConfig{
		Operators:  map[mutation.Operator]bool{mutation.NilError: true, mutation.ZeroBody: true, mutation.RemoveDefer: true},
		Lines:      func(string, int) bool { return false },
		IncludeIDs: include,
	})
	ids := slices.Sorted(maps.Keys(got))
	if !slices.Equal(ids, want) {
		t.Errorf("mutants = %v, want %v", ids, want)
	}
	for _, m := range got {
		if !m.IncludedOnly {
			t.Errorf("%s isn't marked IncludedOnly", m.StableID)
		}
	}
}

func TestTokenSwapIsOneEdit(t *testing.T) {
	src := "package p\n\nfunc Inc(x int) int {\n\treturn x+1\n}\n"
	m := findAll(t, src)["p/p.go:Inc:ARITHMETIC_BASE#1"]
	if m == nil {
		t.Fatal("no mutant")
	}
	plus := strings.Index(src, "+")
	want := []mutation.Edit{{Start: plus, End: plus + 1, Text: "-"}}
	if !slices.Equal(m.Edits, want) {
		t.Errorf("edits: got %v, want %v", m.Edits, want)
	}
	if got := m.Mutated(); got != "\treturn x-1" {
		t.Errorf("mutated line: got %q", got)
	}
	if got := string(m.MutatedSource()); got != strings.Replace(src, "x+1", "x - 1", 1) {
		t.Errorf("mutated source: got %q", got)
	}
}

// TestARegroupingSwapKeepsTheSyntaxTree checks that the classic source of
// a swap to an operator that binds differently keeps the node's operands
// grouped as parsed, as the schemata judges it.
func TestARegroupingSwapKeepsTheSyntaxTree(t *testing.T) {
	src := "package p\n\nfunc Join(a, b, c int) int {\n\treturn a | b | c\n}\n"
	m := findAll(t, src)["p/p.go:Join:INVERT_BITWISE#1"]
	if m == nil {
		t.Fatal("no mutant")
	}
	if got, want := string(m.MutatedSource()), strings.Replace(src, "a | b | c", "((a | b) & (c))", 1); got != want {
		t.Errorf("mutated source: got %q, want %q", got, want)
	}
}

func TestDefaultOperatorsAreGremlins(t *testing.T) {
	want := []string{
		"ARITHMETIC_BASE", "CONDITIONALS_BOUNDARY", "CONDITIONALS_NEGATION",
		"INCREMENT_DECREMENT", "INVERT_ASSIGNMENTS", "INVERT_BITWISE",
		"INVERT_BWASSIGN", "INVERT_LOGICAL", "INVERT_LOOPCTRL",
		"INVERT_NEGATIVES", "REMOVE_SELF_ASSIGNMENTS",
	}
	var got []string
	for _, op := range mutation.DefaultOperators() {
		got = append(got, op.String())
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func only(ops ...mutation.Operator) mutation.FindConfig {
	enabled := map[mutation.Operator]bool{}
	for _, op := range ops {
		enabled[op] = true
	}
	return mutation.FindConfig{Operators: enabled}
}

func TestNilErrorSites(t *testing.T) {
	src := `package p

import "errors"

func pair() (int, error) { return 0, nil }

func F(fail bool) (int, error) {
	if fail {
		return 0, errors.New("x")
	}
	if !fail {
		return 0, (nil)
	}
	return pair()
}

func G() int {
	f := func() error { return errors.New("y") }
	_ = f()
	return 0
}

func H() error {
	error := 1
	_ = error
	return errors.New("z")
}

type MyErr error

func I(e MyErr) MyErr { return e }
`
	got := findWith(t, src, only(mutation.NilError))
	tests := map[string]struct {
		status  mutation.Status
		mutated string
		absent  bool
	}{
		"p/p.go:F:NIL_ERROR#1":    {status: mutation.Pending, mutated: "\t\treturn 0, func(error) error { return nil }(errors.New(\"x\"))"},
		"p/p.go:F:NIL_ERROR#2":    {absent: true},
		"p/p.go:G:NIL_ERROR#1":    {status: mutation.Pending, mutated: "\tf := func() error { return func(error) error { return nil }(errors.New(\"y\")) }"},
		"p/p.go:H:NIL_ERROR#1":    {status: mutation.NotViable},
		"p/p.go:I:NIL_ERROR#1":    {absent: true},
		"p/p.go:pair:NIL_ERROR#1": {absent: true},
	}
	for id, tc := range tests {
		m := got[id]
		if tc.absent {
			if m != nil {
				t.Errorf("%s should not be a mutant: %s", id, m.Mutated())
			}
			continue
		}
		if m == nil {
			t.Errorf("no mutant %s", id)
			continue
		}
		if m.Status != tc.status {
			t.Errorf("%s: got %s, want %s (%s)", id, m.Status, tc.status, m.Reason)
		}
		if tc.mutated != "" && m.Mutated() != tc.mutated {
			t.Errorf("%s: mutated\ngot  %q\nwant %q", id, m.Mutated(), tc.mutated)
		}
	}
	if len(got) != 3 {
		t.Errorf("got %d mutants, want 3", len(got))
	}
}

func TestGoOperatorsAreOptIn(t *testing.T) {
	src := "package p\n\nimport \"errors\"\n\nfunc F(x int) error {\n\tif x > 0 {\n\t\treturn errors.New(\"x\")\n\t}\n\treturn nil\n}\n"
	for id, m := range findAll(t, src) {
		if !slices.Contains(mutation.DefaultOperators(), m.Operator) {
			t.Errorf("%s is on by default", id)
		}
	}
	if m := findWith(t, src, only(mutation.NilError))["p/p.go:F:NIL_ERROR#1"]; m == nil {
		t.Error("NIL_ERROR can't be turned on")
	}
}

// TestDefaultStableIDsIgnoreGoOperators requires the eleven default
// operators' stable IDs on the fixture to name the same mutants whether or
// not the Go operators are on.
func TestDefaultStableIDsIgnoreGoOperators(t *testing.T) {
	dir, err := filepath.Abs("../../testdata/fixture")
	if err != nil {
		t.Fatal(err)
	}
	prog, err := mutation.Load(mutation.LoadConfig{Dir: dir, Patterns: []string{"./..."}})
	if err != nil {
		t.Fatal(err)
	}
	mutated := func(cfg mutation.FindConfig) map[string]string {
		out := map[string]string{}
		for _, s := range mutation.Find(prog, cfg) {
			for _, m := range s.Mutants {
				if slices.Contains(mutation.DefaultOperators(), m.Operator) {
					out[m.StableID] = m.Mutated()
				}
			}
		}
		return out
	}
	without := mutated(mutation.FindConfig{})
	with := mutated(only(mutation.AllOperators()...))
	if len(without) == 0 || !maps.Equal(without, with) {
		t.Errorf("the default operators' mutants changed with the Go operators on:\nwithout %v\nwith    %v", without, with)
	}
}

const zeroBodySrc = `package p

import (
	"log"
	"net/url"
	"os"
)

type T struct{ name string }

func init() { _ = os.Args }

func main() { _ = os.Args }

func (t T) String() string { return "t" + t.name }

func (t T) Name() string { return t.name }

func Answer() int { return 42 }

func Fail() { panic("no") }

func Exit() { log.Fatal("x"); os.Exit(1) }

func Empty() {}

func Unnamed(x int) (int, error) {
	x++
	return x, nil
}

func Single(x int) *url.URL { return &url.URL{Host: "h"} }

func Named() (n int) { n = 1; return }

func Max[T int | float64](a, b T) T { if a > b { return a }; return b }

func Parse(url string) (*url.URL, error) { _ = url; return nil, nil }

func (t *T) Set(s string) { t.name = s }
`

func TestZeroBodySites(t *testing.T) {
	got := findWith(t, zeroBodySrc, only(mutation.ZeroBody))
	tests := map[string]string{
		"p/p.go:Unnamed:ZERO_BODY#1": "func Unnamed(x int) (_ int, _ error) { if true { return };",
		"p/p.go:Single:ZERO_BODY#1":  "func Single(x int) (_ *url.URL) { if true { return }; return &url.URL{Host: \"h\"} }",
		"p/p.go:Named:ZERO_BODY#1":   "func Named() (n int) { if true { return }; n = 1; return }",
		"p/p.go:Max:ZERO_BODY#1":     "func Max[T int | float64](a, b T) (_ T) { if true { return }; if a > b { return a }; return b }",
		"p/p.go:Parse:ZERO_BODY#1":   "func Parse(url string) (_ *url.URL, _ error) { if true { return }; _ = url; return nil, nil }",
		"p/p.go:T.Set:ZERO_BODY#1":   "func (t *T) Set(s string) { if true { return }; t.name = s }",
	}
	for id, mutated := range tests {
		m := got[id]
		if m == nil {
			t.Errorf("no mutant %s", id)
			continue
		}
		if m.Status != mutation.Pending {
			t.Errorf("%s: %s (%s)", id, m.Status, m.Reason)
		}
		if m.Mutated() != mutated {
			t.Errorf("%s: mutated\ngot  %q\nwant %q", id, m.Mutated(), mutated)
		}
	}
	if len(got) != len(tests) {
		var ids []string
		for id := range got {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		t.Errorf("got mutants %v, want only %d", ids, len(tests))
	}
}

func TestZeroBodyDiffSelectsAnyBodyLine(t *testing.T) {
	body := strings.Count(zeroBodySrc[:strings.Index(zeroBodySrc, "\tx++")], "\n") + 1
	cfg := only(mutation.ZeroBody)
	cfg.Lines = func(_ string, line int) bool { return line == body }
	got := findWith(t, zeroBodySrc, cfg)
	if got["p/p.go:Unnamed:ZERO_BODY#1"] == nil || len(got) != 1 {
		t.Errorf("a change on line %d selected %v, want only Unnamed's ZERO_BODY", body, slices.Collect(maps.Keys(got)))
	}
}

func TestRemoveDeferSites(t *testing.T) {
	src := `package p

import (
	"context"
	"io"
	"log"
	"log/slog"
	"os"
	"sync"
	"time"
)

type logger struct{}

func (logger) Infof(string, ...any) {}

type span struct{}

func (span) End() {}

func F(mu *sync.Mutex, c io.Closer, t *time.Timer, l logger, s span) {
	mu.Lock()
	defer mu.Unlock()
	defer c.Close()
	defer t.Stop()
	defer s.End()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_ = ctx
	defer log.Printf("x")
	defer slog.Info("x")
	defer l.Infof("x")
	defer func() { _ = recover() }()
	defer os.Remove("x")
}
`
	got := findWith(t, src, only(mutation.RemoveDefer))
	tests := map[string]string{
		"p/p.go:F:REMOVE_DEFER#1": "\tif false { defer mu.Unlock() }",
		"p/p.go:F:REMOVE_DEFER#2": "\tif false { defer func() { _ = recover() }() }",
		"p/p.go:F:REMOVE_DEFER#3": "\tif false { defer os.Remove(\"x\") }",
	}
	for id, mutated := range tests {
		m := got[id]
		if m == nil {
			t.Errorf("no mutant %s", id)
			continue
		}
		if m.Mutated() != mutated {
			t.Errorf("%s: mutated\ngot  %q\nwant %q", id, m.Mutated(), mutated)
		}
	}
	if len(got) != len(tests) {
		t.Errorf("got mutants %v, want only %d", slices.Sorted(maps.Keys(got)), len(tests))
	}
}
