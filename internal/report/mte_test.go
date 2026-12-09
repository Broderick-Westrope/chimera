package report_test

import (
	"context"
	"encoding/json"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Broderick-Westrope/chimera/internal/engine"
	"github.com/Broderick-Westrope/chimera/internal/mutation"
	"github.com/Broderick-Westrope/chimera/internal/report"
)

type mtePosition struct {
	Line   int
	Column int
}

type mteMutant struct {
	ID           string
	Replacement  string
	Status       string
	StatusReason string
	Description  string
	CoveredBy    []string
	Location     struct {
		Start mtePosition
		End   mtePosition
	}
}

type mteReport struct {
	SchemaVersion string
	Files         map[string]struct {
		Language string
		Source   string
		Mutants  []mteMutant
	}
}

// readMTE writes the run with report.MTE and decodes what it wrote.
func readMTE(t *testing.T, rep *engine.Report) mteReport {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mte.json")
	if err := report.MTE(path, rep); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got mteReport
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return got
}

func TestMTE(t *testing.T) {
	dir, err := filepath.Abs("../../testdata/fixture")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := engine.Run(context.Background(), engine.Config{Dir: dir, Patterns: []string{"./gaps"}, NoCache: true})
	if err != nil {
		t.Fatal(err)
	}
	got := readMTE(t, rep)
	if got.SchemaVersion != "2" {
		t.Errorf("schema version %q", got.SchemaVersion)
	}
	file, ok := got.Files["gaps/gaps.go"]
	if !ok || file.Language != "go" || !strings.Contains(file.Source, "func Over") {
		t.Fatalf("no gaps/gaps.go entry with its source: %v", ok)
	}
	statuses := map[string]struct{}{"Killed": {}, "Survived": {}, "NoCoverage": {}, "CompileError": {}, "RuntimeError": {}, "Timeout": {}, "Ignored": {}, "Pending": {}}
	var over *mteMutant
	for i, m := range file.Mutants {
		if _, ok := statuses[m.Status]; !ok {
			t.Errorf("%s: status %q isn't in the schema", m.ID, m.Status)
		}
		if m.Location.Start.Line < 1 || m.Location.Start.Column < 1 || m.Location.End.Column <= m.Location.Start.Column {
			t.Errorf("%s: location %+v", m.ID, m.Location)
		}
		if m.ID == "gaps/gaps.go:Over:CONDITIONALS_BOUNDARY#1" {
			over = &file.Mutants[i]
		}
	}
	if over == nil {
		t.Fatal("no Over boundary mutant")
	}
	if over.Status != "Survived" || over.Replacement != ">=" || !strings.HasPrefix(over.Description, "input gap: ") || len(over.CoveredBy) == 0 {
		t.Errorf("Over boundary mutant: %+v", *over)
	}
	if over.Location.Start.Line != 6 {
		t.Errorf("Over boundary mutant on line %d, want 6", over.Location.Start.Line)
	}
	for _, id := range over.CoveredBy {
		if !strings.HasSuffix(id, ".TestOver") {
			t.Errorf("covered by %q, want TestOver", id)
		}
	}

	for _, m := range rep.Mutants {
		if m.StableID == over.ID {
			m.Status = mutation.Weakened
			m.KilledOnBaseBy = "TestOverBase"
		}
	}
	for _, m := range readMTE(t, rep).Files["gaps/gaps.go"].Mutants {
		if m.ID == over.ID && (m.Status != "Survived" || !strings.Contains(m.StatusReason, "killed on the base by TestOverBase")) {
			t.Errorf("weakened mutant: status %q, reason %q", m.Status, m.StatusReason)
		}
	}

	path := filepath.Join(t.TempDir(), "report.html")
	if err := report.HTML(path, rep); err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body := string(page)
	if !strings.Contains(body, "<mutation-test-report-app") || strings.Count(body, "</script>") != 2 {
		t.Errorf("the page doesn't embed the report safely:\n%s", body[:min(len(body), 400)])
	}
}

// TestMTEColumnsAreUTF16 checks columns count UTF-16 code units, as the
// viewer's JavaScript does, on a line with non-ASCII text before the
// mutant, and that the page embeds a source holding </script> safely.
func TestMTEColumnsAreUTF16(t *testing.T) {
	const src = "package p\n\nfunc Add(a, b int) int { _ = \"é😀</script>\"; return a + b }\n"
	fset := token.NewFileSet()
	tf := fset.AddFile("p.go", -1, len(src))
	tf.SetLinesForContent([]byte(src))
	file := &mutation.File{Path: "/m/p/p.go", Rel: "p/p.go", Src: []byte(src), Pkg: &mutation.Package{Path: "example.com/m/p", Fset: fset}}
	plus := strings.Index(src, "+ b")
	site := &mutation.Site{File: file, Tok: token.ADD, OpPos: tf.Pos(plus), Func: "Add"}
	rep := &engine.Report{Reached: map[string][]string{}, Mutants: []*mutation.Mutant{
		{StableID: "p/p.go:Add:ARITHMETIC_BASE#1", Site: site, Operator: mutation.ArithmeticBase, Edits: []mutation.Edit{{Start: plus, End: plus + 1, Text: "-"}}, Status: mutation.Lived, Engine: mutation.EngineSchemata},
	}}
	lineStart := strings.LastIndexByte(src[:plus], '\n') + 1
	// é is one code unit and 😀 two, where they're two and four bytes.
	want := plus - lineStart + 1 - 1 - 2
	got := readMTE(t, rep).Files["p/p.go"].Mutants
	if len(got) != 1 {
		t.Fatalf("got %d mutants", len(got))
	}
	loc := got[0].Location
	if loc.Start != (mtePosition{Line: 3, Column: want}) || loc.End != (mtePosition{Line: 3, Column: want + 1}) {
		t.Errorf("location %+v, want columns %d to %d on line 3", loc, want, want+1)
	}

	path := filepath.Join(t.TempDir(), "report.html")
	if err := report.HTML(path, rep); err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(page), "</script>"); n != 2 {
		t.Errorf("the page has %d </script> tags, want the 2 it opens", n)
	}
}

func TestDashWritesToStdout(t *testing.T) {
	tests := map[string]struct {
		write func(string, *engine.Report) error
		want  string
	}{
		"json": {write: report.JSON, want: "{"},
		"mte":  {write: report.MTE, want: "{"},
		"html": {write: report.HTML, want: "<!DOCTYPE html>"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			out, err := os.Create("stdout")
			if err != nil {
				t.Fatal(err)
			}
			stdout := os.Stdout
			os.Stdout = out
			err = tc.write("-", &engine.Report{Reached: map[string][]string{}})
			os.Stdout = stdout
			out.Close()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat("-"); err == nil {
				t.Error("wrote a file named -")
			}
			got, err := os.ReadFile("stdout")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(string(got), tc.want) {
				t.Errorf("stdout = %q, want it to start with %q", got, tc.want)
			}
		})
	}
}
