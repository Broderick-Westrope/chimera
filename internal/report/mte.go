package report

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"slices"
	"unicode/utf16"

	"github.com/Broderick-Westrope/chimera/internal/engine"
	"github.com/Broderick-Westrope/chimera/internal/mutation"
)

// The mutation-testing-elements report schema, which Stryker's HTML report
// and the Stryker Dashboard read:
// https://github.com/stryker-mutator/mutation-testing-elements/tree/master/packages/report-schema
type mteReport struct {
	SchemaVersion string                 `json:"schemaVersion"`
	Thresholds    mteThresholds          `json:"thresholds"`
	ProjectRoot   string                 `json:"projectRoot,omitempty"`
	Files         map[string]mteFile     `json:"files"`
	TestFiles     map[string]mteTestFile `json:"testFiles,omitempty"`
	Framework     mteFramework           `json:"framework"`
}

type mteThresholds struct {
	High int `json:"high"`
	Low  int `json:"low"`
}

type mteFramework struct {
	Name string `json:"name"`
}

type mteFile struct {
	Language string      `json:"language"`
	Source   string      `json:"source"`
	Mutants  []mteMutant `json:"mutants"`
}

type mteMutant struct {
	ID             string      `json:"id"`
	MutatorName    string      `json:"mutatorName"`
	Replacement    string      `json:"replacement"`
	Location       mteLocation `json:"location"`
	Status         string      `json:"status"`
	StatusReason   string      `json:"statusReason,omitempty"`
	Description    string      `json:"description,omitempty"`
	CoveredBy      []string    `json:"coveredBy,omitempty"`
	KilledBy       []string    `json:"killedBy,omitempty"`
	TestsCompleted int         `json:"testsCompleted,omitempty"`
	Duration       float64     `json:"duration,omitempty"`
}

type mteLocation struct {
	Start mtePosition `json:"start"`
	End   mtePosition `json:"end"`
}

type mtePosition struct {
	Line   int `json:"line"`
	Column int `json:"column"`
}

type mteTestFile struct {
	Tests []mteTest `json:"tests"`
}

type mteTest struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

var mteStatus = map[mutation.Status]string{
	mutation.Killed:     "Killed",
	mutation.Lived:      "Survived",
	mutation.NotCovered: "NoCoverage",
	mutation.TimedOut:   "Timeout",
	mutation.NotViable:  "CompileError",
	mutation.Flaky:      "RuntimeError",
	mutation.Pending:    "Pending",
	// The schema has no status for a kill only the base's tests made, and
	// the branch's tests let it live.
	mutation.Weakened: "Survived",
}

// buildMTE converts a run to the mutation-testing-elements schema. Test
// IDs are package path and test name, since tests are only unique within
// a package.
func buildMTE(r *engine.Report) mteReport {
	out := mteReport{
		SchemaVersion: "2",
		Thresholds:    mteThresholds{High: 80, Low: 60},
		ProjectRoot:   r.ModuleDir,
		Files:         map[string]mteFile{},
		TestFiles:     map[string]mteTestFile{},
		Framework:     mteFramework{Name: "Chimera"},
	}
	tests := map[string]map[string]struct{}{}
	testID := func(pkg, name string) string {
		if tests[pkg] == nil {
			tests[pkg] = map[string]struct{}{}
		}
		tests[pkg][name] = struct{}{}
		return pkg + "." + name
	}
	for _, m := range sorted(r.Mutants, func(*mutation.Mutant) bool { return true }) {
		f := m.Site.File
		file, ok := out.Files[f.Rel]
		if !ok {
			file = mteFile{Language: "go", Source: string(f.Src)}
		}
		replacement, location := mteEdit(m)
		mm := mteMutant{
			ID:             m.StableID,
			MutatorName:    m.Operator.String(),
			Replacement:    replacement,
			Location:       location,
			Status:         mteStatus[m.Status],
			TestsCompleted: len(m.TestsRun),
			Duration:       float64(m.Duration.Milliseconds()),
		}
		pkg := f.Pkg.Path
		for _, t := range r.Reached[m.StableID] {
			mm.CoveredBy = append(mm.CoveredBy, testID(pkg, t))
		}
		if m.KilledBy != "" {
			mm.KilledBy = []string{testID(pkg, m.KilledBy)}
			mm.StatusReason = "killed by " + m.KilledBy
		}
		if m.Reason != "" {
			mm.StatusReason = m.Reason
		}
		if m.Status == mutation.Weakened {
			mm.StatusReason = "weakened: killed on the base by " + m.KilledOnBaseBy + "; the branch's tests don't catch it"
		}
		if m.Hint != "" {
			mm.Description = fmt.Sprintf("%s gap: %s", m.Gap, m.Hint)
		}
		file.Mutants = append(file.Mutants, mm)
		out.Files[f.Rel] = file
	}
	for pkg, names := range tests {
		var tf mteTestFile
		sortedNames := make([]string, 0, len(names))
		for n := range names {
			sortedNames = append(sortedNames, n)
		}
		slices.Sort(sortedNames)
		for _, n := range sortedNames {
			tf.Tests = append(tf.Tests, mteTest{ID: pkg + "." + n, Name: n})
		}
		out.TestFiles[pkg] = tf
	}
	return out
}

// mteAt is the position of a byte offset in src, with the column counted in
// UTF-16 code units from 1, as the viewer's JavaScript counts them.
func mteAt(src []byte, offset int) mtePosition {
	before := src[:offset]
	lineStart := bytes.LastIndexByte(before, '\n') + 1
	units := len(utf16.Encode([]rune(string(before[lineStart:]))))
	return mtePosition{Line: bytes.Count(before, []byte{'\n'}) + 1, Column: units + 1}
}

// mteEdit is the source a mutant replaces, from its first edit's start to
// its last one's end, and that range's text with the edits made.
func mteEdit(m *mutation.Mutant) (string, mteLocation) {
	src := m.Site.File.Src
	if len(m.Edits) == 0 {
		at := mteAt(src, m.Site.File.Pkg.Fset.Position(m.Site.OpPos).Offset)
		return "", mteLocation{Start: at, End: at}
	}
	lo := m.Edits[0].Start
	hi := m.Edits[len(m.Edits)-1].End
	text, _ := m.MutatedRange(lo, hi)
	return text, mteLocation{Start: mteAt(src, lo), End: mteAt(src, hi)}
}

// MTE writes the run in the mutation-testing-elements schema, which the
// Stryker Dashboard accepts as an upload, to path, or to stdout for -.
func MTE(path string, r *engine.Report) error {
	data, err := json.MarshalIndent(buildMTE(r), "", "  ")
	if err != nil {
		return fmt.Errorf("encode the mutation-testing-elements report: %w", err)
	}
	if err := writeOut(path, append(data, '\n')); err != nil {
		return fmt.Errorf("write the mutation-testing-elements report: %w", err)
	}
	return nil
}

// HTML writes, to path or to stdout for -, a standalone page that renders the run with Stryker's
// mutation-testing-elements viewer. The report is embedded, since browsers
// refuse to fetch a file:// JSON; the viewer's script loads from unpkg.
func HTML(path string, r *engine.Report) error {
	data, err := json.Marshal(buildMTE(r))
	if err != nil {
		return fmt.Errorf("encode the HTML report: %w", err)
	}
	// json.Marshal escapes <, > and &, so no </script> can end the embed.
	page := fmt.Sprintf(`<!DOCTYPE html>
<html>
<head>
<meta charset="utf-8">
<title>%s</title>
<script defer src="https://www.unpkg.com/mutation-testing-elements"></script>
</head>
<body>
<mutation-test-report-app title-postfix="Chimera"></mutation-test-report-app>
<script>
document.querySelector('mutation-test-report-app').report = %s;
</script>
</body>
</html>
`, html.EscapeString("Mutation report: "+r.ModuleDir), data)
	if err := writeOut(path, []byte(page)); err != nil {
		return fmt.Errorf("write the HTML report: %w", err)
	}
	return nil
}
