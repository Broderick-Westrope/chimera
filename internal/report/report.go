// Package report prints a run's results for people and for tools.
package report

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Broderick-Westrope/chimera/internal/engine"
	"github.com/Broderick-Westrope/chimera/internal/mutation"
)

// Text writes a summary, then every mutant that needs attention.
func Text(w io.Writer, r *engine.Report) {
	for _, warning := range r.Warnings {
		fmt.Fprintf(w, "warning: %s\n", warning)
	}
	if len(r.Warnings) > 0 {
		fmt.Fprintln(w)
	}

	counts := map[mutation.Status]int{}
	engines := map[mutation.Engine]int{}
	for _, m := range r.Mutants {
		counts[m.Status]++
		if m.Status != mutation.NotViable {
			engines[m.Engine]++
		}
	}
	attention := sorted(r.Mutants, func(m *mutation.Mutant) bool {
		switch m.Status {
		case mutation.Lived, mutation.NotCovered, mutation.Flaky, mutation.Weakened:
			return true
		}
		return false
	})
	writeMutant := func(m *mutation.Mutant) {
		pos := m.Site.Position()
		fmt.Fprintf(w, "%-11s %s:%d:%d %s\n", m.Status, m.Site.File.Rel, pos.Line, pos.Column, m.Operator)
		fmt.Fprintf(w, "            id: %s\n", m.StableID)
		fmt.Fprintf(w, "            - %s\n", strings.TrimSpace(m.Original()))
		fmt.Fprintf(w, "            + %s\n", strings.TrimSpace(m.Mutated()))
		if m.Status == mutation.Weakened {
			fmt.Fprintf(w, "            killed on the base by %s; the branch's tests don't catch it\n", m.KilledOnBaseBy)
		}
		lived := m.Status == mutation.Lived || m.Status == mutation.Weakened
		if len(m.TestsRun) > 0 && lived {
			fmt.Fprintf(w, "            reached by %s\n", summarise(m.TestsRun, 5))
		}
		if lived && m.Gap != "" {
			fmt.Fprintf(w, "            %s gap: %s\n", m.Gap, m.Hint)
		}
		if m.Reason != "" && m.Status != mutation.NotCovered {
			fmt.Fprintf(w, "            %s\n", m.Reason)
		}
	}
	type killer struct {
		pkg, test string
	}
	weakened := map[killer][]*mutation.Mutant{}
	for _, m := range attention {
		if m.Status != mutation.Weakened {
			writeMutant(m)
			continue
		}
		k := killer{pkg: m.Site.File.Pkg.Path, test: m.KilledOnBaseBy}
		weakened[k] = append(weakened[k], m)
	}
	// One header per base test whose kills were lost, the most first: many
	// losses to one test usually share one cause.
	killers := slices.SortedFunc(maps.Keys(weakened), func(a, b killer) int {
		if n := len(weakened[b]) - len(weakened[a]); n != 0 {
			return n
		}
		return cmp.Or(strings.Compare(a.test, b.test), strings.Compare(a.pkg, b.pkg))
	})
	for _, k := range killers {
		ms := weakened[k]
		noun := "mutants"
		if len(ms) == 1 {
			noun = "mutant"
		}
		fmt.Fprintf(w, "Killed on the base by %s (%s), %d %s", k.test, k.pkg, len(ms), noun)
		if ms[0].KillerFileUnchanged {
			fmt.Fprint(w, "; its file is unchanged, so what changed is shared test code: helpers, TestMain or testdata")
		}
		fmt.Fprintln(w, ":")
		for _, m := range ms {
			writeMutant(m)
		}
	}
	if len(attention) > 0 {
		fmt.Fprintln(w)
	}
	if r.Ratchet != nil {
		for _, list := range []struct {
			title string
			items []string
		}{
			{"Base tests that failed in the base copy, so weren't compared (a changed expectation, or files the copy doesn't have):", r.Ratchet.TestsDropped},
			{"Base test files that don't compile against the branch, so weren't compared:", r.Ratchet.FilesNotCompared},
			{"Packages whose base tests don't compile against the branch, so weren't compared:", r.Ratchet.PackagesNotCompared},
		} {
			if len(list.items) == 0 {
				continue
			}
			fmt.Fprintln(w, list.title)
			for _, item := range list.items {
				fmt.Fprintf(w, "  %s\n", item)
			}
			fmt.Fprintln(w)
		}
	}
	if f := r.FailToPass; f != nil {
		if f.Untested {
			fmt.Fprintf(w, "%-11s no test fails when this change is undone\n", "UNTESTED")
			fmt.Fprintf(w, "            changed: %s\n", summarise(f.Changed, 10))
			fmt.Fprintln(w)
		}
		for _, p := range f.Packages {
			fmt.Fprintf(w, "Fail-to-pass %s:\n", p.ImportPath)
			for _, list := range []struct {
				title string
				items []string
			}{
				{"regression tests", p.RegressionTests},
				{"timed out on the old code", p.TimedOut},
				{"failing for other reasons, on the old code and the branch's", p.FailingForOtherReasons},
				{"test files left out, since they need the branch's code", p.FilesLeftOut},
				{"test files left out, since they use one left out", p.FilesLeftOutTransitively},
				{"failed once on the old code and passed when run again", p.FlakyOnOld},
			} {
				if len(list.items) > 0 {
					fmt.Fprintf(w, "  %s: %s\n", list.title, summarise(list.items, 5))
				}
			}
			if p.TestedByCompilation {
				verb := "don't"
				if len(p.NewTestsNotBuilt) == 1 {
					verb = "doesn't"
				}
				fmt.Fprintf(w, "  tested by compilation: %s, new on the branch, %s build without the branch's code\n", summarise(p.NewTestsNotBuilt, 5), verb)
				for _, line := range strings.Split(strings.TrimRight(p.CompileErrors, "\n"), "\n") {
					fmt.Fprintf(w, "    %s\n", line)
				}
			}
			if p.OutputTruncated {
				fmt.Fprintln(w, "  test output passed 256 KiB and was cut, so tests whose results it lost were run again")
			}
			if p.NotBuilt {
				fmt.Fprintln(w, "  not checked: its tests still don't build on the old code after leaving test files out for five rounds")
				for _, line := range strings.Split(strings.TrimRight(p.CompileErrors, "\n"), "\n") {
					fmt.Fprintf(w, "    %s\n", line)
				}
			}
			switch {
			case p.NotBuilt:
			case p.NoTests:
				fmt.Fprintln(w, "  no tests")
			case len(p.RegressionTests) == 0 && !p.TestedByCompilation:
				fmt.Fprintln(w, "  no test fails on the old code and passes on the branch's")
			}
		}
		lists := []struct {
			title string
			items []string
		}{
			{"changed files not checked on this platform", f.NotChecked},
			{"changed files undone, but in no package whose tests ran", f.Unmapped},
			{"changed files kept as the branch has them", f.KeptFromBranch},
		}
		listed := false
		if f.BaseModules {
			fmt.Fprintln(w, "Fail-to-pass: the old code imports a dependency the branch removed, so the old run used the merge base's go.mod, go.sum and vendor/")
			listed = true
		}
		for _, list := range lists {
			if len(list.items) > 0 {
				fmt.Fprintf(w, "Fail-to-pass: %s: %s\n", list.title, summarise(list.items, 10))
				listed = true
			}
		}
		if len(f.Packages) > 0 || listed {
			fmt.Fprintln(w)
		}
	}

	for _, d := range r.Disagreements {
		pos := d.Mutant.Site.Position()
		fmt.Fprintf(w, "DISAGREE    %s:%d:%d %s: schemata %s, classic %s\n", d.Mutant.Site.File.Rel, pos.Line, pos.Column, d.Mutant.StableID, d.Schemata, d.Classic)
	}

	fmt.Fprintf(w, "Killed: %d, Lived: %d, Not covered: %d, Timed out: %d, Flaky: %d, Not viable: %d",
		counts[mutation.Killed], counts[mutation.Lived], counts[mutation.NotCovered],
		counts[mutation.TimedOut], counts[mutation.Flaky], counts[mutation.NotViable])
	if r.Ratchet != nil {
		fmt.Fprintf(w, ", Weakened: %d", counts[mutation.Weakened])
	}
	fmt.Fprintln(w)
	judged := counts[mutation.Killed] + counts[mutation.Lived] + counts[mutation.Weakened] + counts[mutation.TimedOut]
	if judged > 0 {
		fmt.Fprintf(w, "Test efficacy: %.2f%%\n", 100*float64(counts[mutation.Killed]+counts[mutation.TimedOut])/float64(judged))
	}
	runnable := judged + counts[mutation.NotCovered]
	if runnable > 0 {
		fmt.Fprintf(w, "Mutator coverage: %.2f%%\n", 100*float64(judged)/float64(runnable))
	}
	if gaps := gapCounts(r.Mutants); len(gaps) > 0 {
		fmt.Fprintln(w, "Lived by gap:")
		ops := make([]string, 0, len(gaps))
		for op := range gaps {
			ops = append(ops, op)
		}
		sort.Strings(ops)
		for _, op := range ops {
			var parts []string
			for _, g := range []mutation.Gap{mutation.GapInput, mutation.GapPropagation, mutation.GapUnknown} {
				if n := gaps[op][g]; n > 0 {
					parts = append(parts, fmt.Sprintf("%s %d", g, n))
				}
			}
			fmt.Fprintf(w, "  %-24s %s\n", op, strings.Join(parts, ", "))
		}
	}
	fmt.Fprintf(w, "Engines: %d schemata, %d classic\n", engines[mutation.EngineSchemata], engines[mutation.EngineClassic])
	if r.StageOneTried > 0 {
		fmt.Fprintf(w, "Stage one killed %d of %d mutants (%.0f%%)\n", r.StageOneKilled, r.StageOneTried, 100*float64(r.StageOneKilled)/float64(r.StageOneTried))
	}
	if r.Verified > 0 {
		fmt.Fprintf(w, "Verified %d mutants against the classic engine: %d disagreements\n", r.Verified, len(r.Disagreements))
	}
	for _, o := range r.Overheads {
		fmt.Fprintf(w, "Overhead %s: original suite %s, rewritten %s (%.2fx)\n", o.Pkg,
			o.Original.Round(time.Millisecond), o.Rewritten.Round(time.Millisecond), float64(o.Rewritten)/float64(o.Original))
	}
	if r.Ratchet != nil {
		fmt.Fprintf(w, "Ratchet: compared the base's tests of %d packages with the branch's (%s)\n", len(r.Ratchet.Packages), r.Ratchet.BaseTime.Round(time.Millisecond))
	}
	if f := r.FailToPass; f != nil {
		if len(f.Changed) == 0 {
			fmt.Fprintln(w, "Fail-to-pass: nothing checked: no changed file goes into the build of a package whose tests the run's patterns name, on this platform")
		} else {
			regressions := 0
			byCompilation := 0
			changed := 0
			untested := 0
			for _, p := range f.Packages {
				regressions += len(p.RegressionTests)
				if p.TestedByCompilation {
					byCompilation++
				}
				if p.CodeChanged {
					changed++
					if len(p.RegressionTests) == 0 && !p.TestedByCompilation {
						untested++
					}
				}
			}
			noun := "packages"
			if byCompilation == 1 {
				noun = "package"
			}
			fmt.Fprintf(w, "Fail-to-pass: %d regression tests, %d %s tested by compilation; %d of %d changed packages have no regression test (%s)\n",
				regressions, byCompilation, noun, untested, changed, f.Time.Round(time.Millisecond))
		}
	}
	var phases []string
	for _, p := range r.Phases {
		phases = append(phases, fmt.Sprintf("%s %s", p.Name, p.Duration.Round(time.Millisecond)))
	}
	fmt.Fprintf(w, "Time: %s on %d workers (%s)\n", r.Total.Round(time.Millisecond), r.Workers, strings.Join(phases, ", "))
}

// gapCounts counts LIVED and WEAKENED mutants by operator and gap.
func gapCounts(ms []*mutation.Mutant) map[string]map[mutation.Gap]int {
	out := map[string]map[mutation.Gap]int{}
	for _, m := range ms {
		if (m.Status != mutation.Lived && m.Status != mutation.Weakened) || m.Gap == "" {
			continue
		}
		op := m.Operator.String()
		if out[op] == nil {
			out[op] = map[mutation.Gap]int{}
		}
		out[op][m.Gap]++
	}
	return out
}

// nonNil makes an empty list encode as [] rather than null.
func nonNil(items []string) []string {
	if items == nil {
		return []string{}
	}
	return items
}

func summarise(items []string, n int) string {
	if len(items) <= n {
		return strings.Join(items, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(items[:n], ", "), len(items)-n)
}

func sorted(ms []*mutation.Mutant, keep func(*mutation.Mutant) bool) []*mutation.Mutant {
	var out []*mutation.Mutant
	for _, m := range ms {
		if keep(m) {
			out = append(out, m)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Site.Position(), out[j].Site.Position()
		if out[i].Site.File.Rel != out[j].Site.File.Rel {
			return out[i].Site.File.Rel < out[j].Site.File.Rel
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Column < b.Column
	})
	return out
}

type jsonReport struct {
	SchemaVersion  int            `json:"schema_version"`
	Module         string         `json:"module"`
	ElapsedSeconds float64        `json:"elapsed_seconds"`
	Workers        int            `json:"workers"`
	Phases         []jsonPhase    `json:"phases"`
	StageOne       jsonStageOne   `json:"stage_one"`
	Verified       int            `json:"verified"`
	Disagreements  []string       `json:"disagreements"`
	Warnings       []string       `json:"warnings"`
	Counts         map[string]int `json:"counts"`
	// Gaps counts LIVED mutants by operator and then gap.
	Gaps       map[string]map[string]int `json:"gaps"`
	Ratchet    *jsonRatchet              `json:"ratchet,omitempty"`
	FailToPass *jsonFailToPass           `json:"fail_to_pass,omitempty"`
	Mutants    []jsonMutant              `json:"mutants"`
}

type jsonFailToPass struct {
	Untested       bool                    `json:"untested"`
	Changed        []string                `json:"changed"`
	NotChecked     []string                `json:"not_checked"`
	Unmapped       []string                `json:"unmapped"`
	KeptFromBranch []string                `json:"kept_from_branch"`
	BaseModules    bool                    `json:"base_modules"`
	Packages       []jsonFailToPassPackage `json:"packages"`
	Seconds        float64                 `json:"seconds"`
}

type jsonFailToPassPackage struct {
	Package                  string   `json:"package"`
	CodeChanged              bool     `json:"code_changed"`
	RegressionTests          []string `json:"regression_tests"`
	TestedByCompilation      bool     `json:"tested_by_compilation"`
	NewTestsNotBuilt         []string `json:"new_tests_not_built"`
	CompileErrors            string   `json:"compile_errors,omitempty"`
	FilesLeftOut             []string `json:"files_left_out"`
	FilesLeftOutTransitively []string `json:"files_left_out_transitively"`
	FailingForOtherReasons   []string `json:"failing_for_other_reasons"`
	TimedOut                 []string `json:"timed_out"`
	FlakyOnOld               []string `json:"flaky_on_old"`
	NotBuilt                 bool     `json:"not_built"`
	OutputTruncated          bool     `json:"output_truncated"`
	NoTests                  bool     `json:"no_tests"`
}

type jsonRatchet struct {
	Packages            []string `json:"packages"`
	PackagesNotCompared []string `json:"packages_not_compared"`
	TestsDropped        []string `json:"tests_dropped"`
	FilesNotCompared    []string `json:"files_not_compared"`
	BaseSeconds         float64  `json:"base_seconds"`
}

type jsonPhase struct {
	Name    string  `json:"name"`
	Seconds float64 `json:"seconds"`
}

type jsonStageOne struct {
	Tried  int `json:"tried"`
	Killed int `json:"killed"`
}

type jsonMutant struct {
	ID                  string   `json:"id"`
	Status              string   `json:"status"`
	Type                string   `json:"type"`
	Package             string   `json:"package"`
	File                string   `json:"file"`
	Function            string   `json:"function"`
	Line                int      `json:"line"`
	Column              int      `json:"column"`
	Original            string   `json:"original"`
	Mutated             string   `json:"mutated"`
	Engine              string   `json:"engine,omitempty"`
	Form                string   `json:"form,omitempty"`
	TestsReached        []string `json:"tests_reached,omitempty"`
	TestsRun            []string `json:"tests_run,omitempty"`
	KilledBy            string   `json:"killed_by,omitempty"`
	Reason              string   `json:"reason,omitempty"`
	DurationSeconds     float64  `json:"duration_seconds,omitempty"`
	Gap                 string   `json:"gap,omitempty"`
	Hint                string   `json:"hint,omitempty"`
	InfectedBy          []string `json:"infected_by,omitempty"`
	KilledOnBaseBy      string   `json:"killed_on_base_by,omitempty"`
	KillerFileUnchanged bool     `json:"killer_file_unchanged,omitempty"`
}

// JSON writes every mutant, for agents and scripts.
func JSON(path string, r *engine.Report) error {
	out := jsonReport{
		SchemaVersion:  1,
		Module:         r.ModuleDir,
		ElapsedSeconds: r.Total.Seconds(),
		Workers:        r.Workers,
		StageOne:       jsonStageOne{Tried: r.StageOneTried, Killed: r.StageOneKilled},
		Verified:       r.Verified,
		Warnings:       r.Warnings,
		Counts:         map[string]int{},
		Gaps:           map[string]map[string]int{},
		Disagreements:  []string{},
	}
	for op, gaps := range gapCounts(r.Mutants) {
		out.Gaps[op] = map[string]int{}
		for g, n := range gaps {
			out.Gaps[op][string(g)] = n
		}
	}
	for _, p := range r.Phases {
		out.Phases = append(out.Phases, jsonPhase{Name: p.Name, Seconds: p.Duration.Seconds()})
	}
	if rt := r.Ratchet; rt != nil {
		out.Ratchet = &jsonRatchet{
			Packages:            nonNil(rt.Packages),
			PackagesNotCompared: nonNil(rt.PackagesNotCompared),
			TestsDropped:        nonNil(rt.TestsDropped),
			FilesNotCompared:    nonNil(rt.FilesNotCompared),
			BaseSeconds:         rt.BaseTime.Seconds(),
		}
	}
	if f := r.FailToPass; f != nil {
		out.FailToPass = &jsonFailToPass{
			Untested:       f.Untested,
			Changed:        nonNil(f.Changed),
			NotChecked:     nonNil(f.NotChecked),
			Unmapped:       nonNil(f.Unmapped),
			KeptFromBranch: nonNil(f.KeptFromBranch),
			BaseModules:    f.BaseModules,
			Packages:       []jsonFailToPassPackage{},
			Seconds:        f.Time.Seconds(),
		}
		for _, p := range f.Packages {
			out.FailToPass.Packages = append(out.FailToPass.Packages, jsonFailToPassPackage{
				Package:                  p.ImportPath,
				CodeChanged:              p.CodeChanged,
				RegressionTests:          nonNil(p.RegressionTests),
				TestedByCompilation:      p.TestedByCompilation,
				NewTestsNotBuilt:         nonNil(p.NewTestsNotBuilt),
				CompileErrors:            p.CompileErrors,
				FilesLeftOut:             nonNil(p.FilesLeftOut),
				FilesLeftOutTransitively: nonNil(p.FilesLeftOutTransitively),
				FailingForOtherReasons:   nonNil(p.FailingForOtherReasons),
				TimedOut:                 nonNil(p.TimedOut),
				FlakyOnOld:               nonNil(p.FlakyOnOld),
				NotBuilt:                 p.NotBuilt,
				OutputTruncated:          p.OutputTruncated,
				NoTests:                  p.NoTests,
			})
		}
	}
	for _, d := range r.Disagreements {
		out.Disagreements = append(out.Disagreements, fmt.Sprintf("%s: schemata %s, classic %s", d.Mutant.StableID, d.Schemata, d.Classic))
	}
	for _, m := range sorted(r.Mutants, func(*mutation.Mutant) bool { return true }) {
		pos := m.Site.Position()
		out.Counts[m.Status.String()]++
		out.Mutants = append(out.Mutants, jsonMutant{
			ID:                  m.StableID,
			Status:              m.Status.String(),
			Type:                m.Operator.String(),
			Package:             m.Site.File.Pkg.Path,
			File:                m.Site.File.Rel,
			Function:            m.Site.Func,
			Line:                pos.Line,
			Column:              pos.Column,
			Original:            m.Original(),
			Mutated:             m.Mutated(),
			Engine:              string(m.Engine),
			Form:                m.Form,
			TestsReached:        r.Reached[m.StableID],
			TestsRun:            m.TestsRun,
			KilledBy:            m.KilledBy,
			Reason:              m.Reason,
			DurationSeconds:     m.Duration.Seconds(),
			Gap:                 string(m.Gap),
			Hint:                m.Hint,
			InfectedBy:          m.InfectedBy,
			KilledOnBaseBy:      m.KilledOnBaseBy,
			KillerFileUnchanged: m.KillerFileUnchanged,
		})
	}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return fmt.Errorf("encode report: %w", err)
	}
	if err := writeOut(path, append(data, '\n')); err != nil {
		return fmt.Errorf("write report: %w", err)
	}
	return nil
}

// writeOut writes data to the file at path, or to stdout when path is -.
func writeOut(path string, data []byte) error {
	if path == "-" {
		_, err := os.Stdout.Write(data)
		return err
	}
	return os.WriteFile(path, data, 0o644)
}
