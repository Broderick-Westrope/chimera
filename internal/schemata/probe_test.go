package schemata_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Broderick-Westrope/chimera/internal/mutation"
	"github.com/Broderick-Westrope/chimera/internal/schemata"
)

// TestProbesMarkWhereAConstantIsRead checks the probes of a constant's
// mutant: one before the innermost statement that reads it or a constant
// built from it, an init function for a read outside any function, and
// none for a read inside another constant's declaration.
func TestProbesMarkWhereAConstantIsRead(t *testing.T) {
	src := `package p

import "time"

const (
	Wait   = 2 * time.Millisecond
	Double = Wait * 2
)

var start = Double

func Deadline() time.Duration {
	d := Double
	return d
}

func Twice() time.Duration {
	if Wait > 0 {
		return Wait + Wait
	}
	return 0
}

func Other() int { return 1 + 2 }
`
	prog, sites := loadSource(t, src, mutation.ArithmeticBase)
	wait := siteIn(t, sites, "Wait")
	id := wait.Mutants[0].ID
	double := siteIn(t, sites, "Double").Mutants[0].ID
	res, err := schemata.Rewrite(prog, prog.Packages[0], sites, nil, maxID(sites))
	if err != nil {
		t.Fatal(err)
	}
	if res.Fallback[wait] == "" {
		t.Fatal("the constant's site isn't left to the classic engine")
	}
	got := string(res.TraceOverlay[filepath.Join(prog.Packages[0].Dir, "p.go")])
	probe := fmt.Sprintf("_chimeraHit1(%d); ", id)
	for _, want := range []string{
		// Double's own mutant reads it there too.
		"\t" + probe + fmt.Sprintf("_chimeraHit1(%d); d := Double\n", double),
		"\t" + probe + "if Wait > 0 {\n",
		"\t\t" + probe + "return ",
		"func init() { " + probe,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	if n := strings.Count(got, probe); n != 4 {
		t.Errorf("%d probes for the mutant, want 4 (three reading statements, one init):\n%s", n, got)
	}
	checkLines(t, "p.go", []byte(src), []byte(got))
}

// TestClassicOverlayAppliesTheMutantAndItsProbes checks the classic build
// of one mutant: the mutated declaration, the mutant's own probes, and the
// runtime they call.
func TestClassicOverlayAppliesTheMutantAndItsProbes(t *testing.T) {
	src := `package p

const Limit = 10 + 5

func Over(n int) bool {
	return n > Limit
}
`
	prog, sites := loadSource(t, src, mutation.ArithmeticBase)
	m := siteIn(t, sites, "Limit").Mutants[0]
	pkg := prog.Packages[0]
	files := schemata.ClassicOverlay(pkg, m, maxID(sites))
	got := string(files[filepath.Join(pkg.Dir, "p.go")])
	if !strings.Contains(got, "const Limit = 10  -  5") {
		t.Errorf("the mutant isn't applied:\n%s", got)
	}
	if want := fmt.Sprintf("\t_chimeraHit1(%d); return n > Limit\n", m.ID); !strings.Contains(got, want) {
		t.Errorf("no %q in:\n%s", want, got)
	}
	if _, ok := files[filepath.Join(pkg.Dir, schemata.RuntimeFileName)]; !ok {
		t.Error("no runtime for the probes")
	}
}

// TestStepRewritesAnIncDecOfAComplexOperand checks that x-- on a map
// element in an if's init becomes x += step, which evaluates the element
// once, and that an unsigned element compiles.
func TestStepRewritesAnIncDecOfAComplexOperand(t *testing.T) {
	src := `package p

func Release(m map[string]uint, k string) bool {
	if m[k]--; m[k] == 0 {
		return true
	}
	return false
}
`
	prog, sites := loadSource(t, src, mutation.IncrementDecrement)
	res, err := schemata.Rewrite(prog, prog.Packages[0], sites, nil, maxID(sites))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Fallback) > 0 {
		t.Fatalf("fell back: %v", res.Fallback)
	}
	got := string(res.Overlay[filepath.Join(prog.Packages[0].Dir, "p.go")])
	want := fmt.Sprintf("if m[k] += _chimeraStep[uint](%d, -1); m[k] == 0 {", sites[0].Mutants[0].ID)
	if !strings.Contains(got, want) {
		t.Errorf("no %q in:\n%s", want, got)
	}
}

func loadSource(t *testing.T, src string, ops ...mutation.Operator) (*mutation.Program, []*mutation.Site) {
	t.Helper()
	dir := t.TempDir()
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
	enabled := map[mutation.Operator]bool{}
	for _, op := range ops {
		enabled[op] = true
	}
	return prog, mutation.Find(prog, mutation.FindConfig{Operators: enabled})
}

func siteIn(t *testing.T, sites []*mutation.Site, fn string) *mutation.Site {
	t.Helper()
	for _, s := range sites {
		if s.Func == fn {
			return s
		}
	}
	t.Fatalf("no site in %s", fn)
	return nil
}
