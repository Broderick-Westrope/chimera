package schemata_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Broderick-Westrope/chimera/internal/mutation"
	"github.com/Broderick-Westrope/chimera/internal/schemata"
)

func TestFixtureRewriteCompiles(t *testing.T) {
	dir, err := filepath.Abs("../../testdata/fixture")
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
	for s, reason := range res.Fallback {
		t.Errorf("fell back at %s: %s", s.Position(), reason)
	}
	overlay := map[string]map[string]string{"Replace": {}}
	tmp := t.TempDir()
	i := 0
	for path, src := range res.Overlay {
		p := filepath.Join(tmp, filepath.Base(path))
		if err := os.WriteFile(p, src, 0o644); err != nil {
			t.Fatal(err)
		}
		overlay["Replace"][path] = p
		i++
		if os.Getenv("SHOW") != "" && filepath.Base(path) == "calc.go" {
			t.Log(string(src))
		}
	}
	data, _ := json.Marshal(overlay)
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
