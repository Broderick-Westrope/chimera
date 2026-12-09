package report

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Broderick-Westrope/chimera/internal/engine"
)

func TestMTE(t *testing.T) {
	dir, err := filepath.Abs("../../testdata/fixture")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := engine.Run(context.Background(), engine.Config{Dir: dir, Patterns: []string{"./gaps"}, NoCache: true})
	if err != nil {
		t.Fatal(err)
	}
	got := buildMTE(rep)
	file, ok := got.Files["gaps/gaps.go"]
	if !ok || file.Language != "go" || !strings.Contains(file.Source, "func Over") {
		t.Fatalf("no gaps/gaps.go entry with its source: %v", ok)
	}
	statuses := map[string]bool{"Killed": true, "Survived": true, "NoCoverage": true, "CompileError": true, "RuntimeError": true, "Timeout": true, "Ignored": true, "Pending": true}
	var over *mteMutant
	for i, m := range file.Mutants {
		if !statuses[m.Status] {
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

	path := filepath.Join(t.TempDir(), "report.html")
	if err := HTML(path, rep); err != nil {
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
