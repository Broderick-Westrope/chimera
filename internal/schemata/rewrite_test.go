package schemata_test

import (
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Broderick-Westrope/chimera/internal/mutation"
	"github.com/Broderick-Westrope/chimera/internal/schemata"
)

func TestFixtureRewriteCompiles(t *testing.T) {
	prog, sites := loadFixture(t)
	overlays := map[string]map[string]string{"judge": {}, "trace": {}}
	tmp := t.TempDir()
	forms := map[string]struct{}{}
	for i, pkg := range prog.Packages {
		res, err := schemata.Rewrite(prog, pkg, sites, nil, maxID(sites))
		if err != nil {
			t.Fatal(err)
		}
		// Only these sites may fall back: constant expressions, which Go
		// must evaluate exactly at compile time (buf's is an array
		// length), and a continue turned into break in Forever, which
		// makes it miss a return.
		for s, reason := range res.Fallback {
			if s.ClassicOnly != "" || s.Func == "buf" || (s.Func == "Forever" && s.Kind == mutation.KindBranch) {
				continue
			}
			t.Errorf("fell back at %s: %s", s.Position(), reason)
		}
		for _, s := range sites {
			for _, m := range s.Mutants {
				if s.File.Pkg == pkg && m.Form != "" {
					forms[m.Operator.String()+"/"+m.Form] = struct{}{}
				}
			}
		}
		for name, files := range map[string]map[string][]byte{"judge": res.Overlay, "trace": res.TraceOverlay} {
			for path, src := range files {
				p := filepath.Join(tmp, fmt.Sprintf("%s-%d-%s", name, i, filepath.Base(path)))
				if err := os.WriteFile(p, src, 0o644); err != nil {
					t.Fatal(err)
				}
				overlays[name][path] = p
				if orig, err := os.ReadFile(path); err == nil {
					checkLines(t, path, orig, src)
				}
			}
		}
	}
	for _, form := range []string{"NIL_ERROR/nil-error", "ZERO_BODY/zero-body", "REMOVE_DEFER/remove-defer"} {
		if _, ok := forms[form]; !ok {
			t.Errorf("no mutant uses the form %s", form)
		}
	}
	for name, files := range overlays {
		t.Run(name, func(t *testing.T) {
			data, _ := json.Marshal(map[string]map[string]string{"Replace": files})
			ov := filepath.Join(tmp, name+"-overlay.json")
			if err := os.WriteFile(ov, data, 0o644); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("go", "test", "-count=1", "-overlay", ov, "./...")
			cmd.Dir = prog.ModuleDir
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("go test with the overlay: %v\n%s", err, out)
			}
		})
	}
}

// TestJudgeRuntimeHasNoRecorders keeps the recorders out of the runtime
// mutants are judged with, so its helpers stay as cheap to inline as they
// were before tracing recorded facts.
func TestJudgeRuntimeHasNoRecorders(t *testing.T) {
	prog, sites := loadFixture(t)
	for _, pkg := range prog.Packages {
		res, err := schemata.Rewrite(prog, pkg, sites, nil, maxID(sites))
		if err != nil {
			t.Fatal(err)
		}
		runtimePath := filepath.Join(pkg.Dir, schemata.RuntimeFileName)
		judge, trace := string(res.Overlay[runtimePath]), string(res.TraceOverlay[runtimePath])
		if judge == "" || trace == "" {
			t.Fatalf("%s: no runtime in the overlays", pkg.Path)
		}
		for _, recorder := range []string{"_chimeraRec", "_chimeraFact"} {
			if strings.Contains(judge, recorder) {
				t.Errorf("%s: the judge runtime calls %s", pkg.Path, recorder)
			}
			if !strings.Contains(trace, recorder) {
				t.Errorf("%s: the trace runtime doesn't call %s", pkg.Path, recorder)
			}
		}
		for path, src := range res.Overlay {
			if path != runtimePath && string(res.TraceOverlay[path]) != string(src) {
				t.Errorf("%s differs between the judge and trace overlays", path)
			}
		}
	}
}

func loadFixture(t *testing.T) (*mutation.Program, []*mutation.Site) {
	t.Helper()
	dir, err := filepath.Abs("../../testdata/fixture")
	if err != nil {
		t.Fatal(err)
	}
	prog, err := mutation.Load(mutation.LoadConfig{Dir: dir, Patterns: []string{"./..."}})
	if err != nil {
		t.Fatal(err)
	}
	enabled := map[mutation.Operator]bool{}
	for _, op := range mutation.AllOperators() {
		enabled[op] = true
	}
	return prog, mutation.Find(prog, mutation.FindConfig{Operators: enabled})
}

func maxID(sites []*mutation.Site) int {
	n := 0
	for _, s := range sites {
		for _, m := range s.Mutants {
			n = max(n, m.ID)
		}
	}
	return n
}

// checkLines requires every top-level declaration and statement to report
// the same line in the rewrite, line directives included, as in the
// original.
func checkLines(t *testing.T, path string, orig, rewritten []byte) {
	t.Helper()
	lines := func(src []byte) []int {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		var out []int
		for _, d := range f.Decls {
			out = append(out, fset.Position(d.Pos()).Line, fset.Position(d.End()).Line)
		}
		return out
	}
	// A probe's init function may follow the original declarations.
	want, got := lines(orig), lines(rewritten)
	if len(got) > len(want) {
		got = got[:len(want)]
	}
	if !slices.Equal(want, got) {
		t.Errorf("%s: declaration lines moved in the rewrite:\nwant %v\ngot  %v", path, want, got)
	}
}

// TestImpureRightOperand checks which && right operands the rewrite treats
// as having side effects the mutant would skip.
func TestImpureRightOperand(t *testing.T) {
	tests := map[string]struct {
		right  string
		impure bool
	}{
		"comparison":     {right: "x > 0", impure: false},
		"len and cap":    {right: "len(s) > cap(s)", impure: false},
		"conversion":     {right: "int8(x) > 0", impure: false},
		"call":           {right: "f()", impure: true},
		"receive":        {right: "<-ch", impure: true},
		"function value": {right: "func() bool { return true }()", impure: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			src := "package p\n\nfunc f() bool { return true }\n\nfunc G(a bool, x int, s []int, ch chan bool) bool { return a && " + tc.right + " }\n"
			files := map[string]string{"go.mod": "module example.com/m\n\ngo 1.27.4\n", "p.go": src}
			for name, content := range files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			prog, err := mutation.Load(mutation.LoadConfig{Dir: dir, Patterns: []string{"./..."}})
			if err != nil {
				t.Fatal(err)
			}
			sites := mutation.Find(prog, mutation.FindConfig{Operators: map[mutation.Operator]bool{mutation.InvertLogical: true}})
			res, err := schemata.Rewrite(prog, prog.Packages[0], sites, nil, maxID(sites))
			if err != nil {
				t.Fatal(err)
			}
			got := string(res.Overlay[filepath.Join(prog.Packages[0].Dir, "p.go")])
			if !strings.Contains(got, "_chimeraAndR") {
				t.Fatalf("no && in the rewrite:\n%s", got)
			}
			if strings.Contains(got, "_chimeraAndRImpure(") != tc.impure {
				t.Errorf("impure %v, got:\n%s", tc.impure, got)
			}
		})
	}
}

// TestSitesWithTheSameSpanNest returns a sum that is itself an error, so the
// NIL_ERROR site and the + site cover the same bytes, and checks every
// rewrite puts the nil-error wrapper outside the operator, whatever order
// the sites come in.
func TestSitesWithTheSameSpanNest(t *testing.T) {
	dir := t.TempDir()
	src := "package p\n\ntype E int\n\nfunc (e E) Error() string { return \"e\" }\n\nfunc F(a, b E) error { return a + b }\n"
	files := map[string]string{"go.mod": "module example.com/m\n\ngo 1.27.4\n", "p.go": src}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	prog, err := mutation.Load(mutation.LoadConfig{Dir: dir, Patterns: []string{"./..."}})
	if err != nil {
		t.Fatal(err)
	}
	sites := mutation.Find(prog, mutation.FindConfig{Operators: map[mutation.Operator]bool{mutation.NilError: true, mutation.ArithmeticBase: true}})
	if len(sites) != 2 {
		t.Fatalf("got %d sites, want the nil error and the +", len(sites))
	}
	ids := map[mutation.Kind]int{}
	for _, s := range sites {
		ids[s.Kind] = s.Mutants[0].ID
	}
	want := fmt.Sprintf("_chimeraNilErr(%d, _chimeraAdd(%d, a, b))", ids[mutation.KindNilError], ids[mutation.KindBinary])
	for i := range 20 {
		order := sites
		if i%2 == 1 {
			order = []*mutation.Site{sites[1], sites[0]}
		}
		res, err := schemata.Rewrite(prog, prog.Packages[0], order, nil, maxID(sites))
		if err != nil {
			t.Fatal(err)
		}
		got := string(res.Overlay[filepath.Join(prog.Packages[0].Dir, "p.go")])
		if !strings.Contains(got, want) || len(res.Fallback) > 0 {
			t.Fatalf("run %d: want %s, got fallbacks %v and:\n%s", i, want, res.Fallback, got)
		}
	}
}
