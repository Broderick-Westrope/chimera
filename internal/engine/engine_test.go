package engine_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Broderick-Westrope/chimera/internal/engine"
	"github.com/Broderick-Westrope/chimera/internal/mutation"
)

// TestFixtureEnginesAgree runs the whole pipeline on the fixture module and
// re-judges every mutant with the classic engine.
func TestFixtureEnginesAgree(t *testing.T) {
	if testing.Short() {
		t.Skip("rebuilds the fixture once per mutant")
	}
	dir, err := filepath.Abs("../../testdata/fixture")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := engine.Run(context.Background(), engine.Config{
		Dir:      dir,
		Patterns: []string{"./..."},
		Verify:   1000,
		NoCache:  true,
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
		if m.Engine == mutation.EngineClassic {
			t.Errorf("%s fell back to the classic engine: %s", m.StableID, m.Reason)
		}
	}
	if rep.Verified == 0 {
		t.Fatal("nothing was verified")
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
