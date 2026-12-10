package engine

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Broderick-Westrope/chimera/internal/schemata"
)

func TestFactLetters(t *testing.T) {
	for i := range schemata.FactKinds {
		if got, want := testFacts(1<<i).String(), string(schemata.FactKinds[i]); got != want {
			t.Errorf("fact %d is %q, the runtime writes %q", i, got, want)
		}
	}
}

func TestReadTrace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trace")
	if err := os.WriteFile(path, []byte("3\ni 3\nt 4\n\nx 5\ni\n7 7\n12"), 0o644); err != nil {
		t.Fatal(err)
	}
	ids, facts, malformed := readTrace(path)
	if !slices.Equal(ids, []int{3, 12}) || len(facts) != 2 || facts[3] != factInfected || facts[4] != factTrue || malformed != 4 {
		t.Errorf("got %v %v %d", ids, facts, malformed)
	}
}
