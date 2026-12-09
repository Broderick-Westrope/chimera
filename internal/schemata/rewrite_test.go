package schemata_test

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Broderick-Westrope/chimera/internal/mutation"
	"github.com/Broderick-Westrope/chimera/internal/schemata"
)

func TestFixtureRewriteCompiles(t *testing.T) {
	fixture := "../../testdata/fixture"
	if dir := os.Getenv("CHIMERA_FIXTURE"); dir != "" {
		fixture = dir
	}
	dir, err := filepath.Abs(fixture)
	if err != nil {
		t.Fatal(err)
	}
	prog, err := mutation.Load(mutation.LoadConfig{Dir: dir, Patterns: []string{"./..."}})
	if err != nil {
		t.Fatal(err)
	}
	sites := mutation.Find(prog, mutation.FindConfig{})
	maxID := 0
	for _, s := range sites {
		for _, m := range s.Mutants {
			maxID = max(maxID, m.ID)
		}
	}
	res, err := schemata.Rewrite(prog, prog.Packages[0], sites, nil, maxID)
	if err != nil {
		t.Fatal(err)
	}
	// Only these sites may fall back: a float constant can't be evaluated
	// at run time exactly, and a continue turned into break in Forever
	// makes it miss a return.
	for s, reason := range res.Fallback {
		if s.Func == "Ratio" || (s.Func == "Forever" && s.Kind == mutation.KindBranch) {
			continue
		}
		t.Errorf("fell back at %s: %s", s.Position(), reason)
	}
	overlay := map[string]map[string]string{"Replace": {}}
	tmp := t.TempDir()
	for path, src := range res.Overlay {
		p := filepath.Join(tmp, filepath.Base(path))
		if err := os.WriteFile(p, src, 0o644); err != nil {
			t.Fatal(err)
		}
		overlay["Replace"][path] = p
		if orig, err := os.ReadFile(path); err == nil {
			checkLines(t, path, orig, src)
		}
	}
	data, _ := json.Marshal(overlay)
	if dump := os.Getenv("CHIMERA_DUMP"); dump != "" {
		tmp = dump
		for path, src := range res.Overlay {
			p := filepath.Join(tmp, filepath.Base(path))
			_ = os.WriteFile(p, src, 0o644)
			overlay["Replace"][path] = p
		}
		data, _ = json.Marshal(overlay)
	}
	ov := filepath.Join(tmp, "overlay.json")
	if err := os.WriteFile(ov, data, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "test", "-count=1", "-overlay", ov, "./...")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go test with the overlay: %v\n%s", err, out)
	}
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
	want, got := lines(orig), lines(rewritten)
	if !slices.Equal(want, got) {
		t.Errorf("%s: declaration lines moved in the rewrite:\nwant %v\ngot  %v", path, want, got)
	}
}
