package engine_test

import (
	"context"
	"io/fs"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Broderick-Westrope/chimera/internal/engine"
	"github.com/Broderick-Westrope/chimera/internal/gocache"
)

// TestCacheProgLeavesAnEmptyUserCacheEmpty runs the whole pipeline, the
// classic engine included, against an empty user cache and checks none of
// its go commands added to it.
func TestCacheProgLeavesAnEmptyUserCacheEmpty(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the standard library from an empty cache")
	}
	exe := filepath.Join(t.TempDir(), "chimera")
	out, err := exec.Command("go", "build", "-o", exe, "../../cmd/chimera").CombinedOutput()
	if err != nil {
		t.Fatalf("build chimera: %v\n%s", err, out)
	}
	userCache := t.TempDir()
	t.Setenv("GOCACHE", userCache)
	t.Setenv("GOCACHEPROG", "")
	dir := writeModule(t, map[string]string{
		"p/p.go":      "package p\n\nfunc Add(a, b int) int { return a + b }\n",
		"p/p_test.go": "package p\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal(Add(1, 2))\n\t}\n}\n",
	})
	rep, err := engine.Run(context.Background(), engine.Config{
		Dir:       dir,
		NoCache:   true,
		Verify:    1,
		CacheProg: "'" + exe + "' " + gocache.Command,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Warnings) > 0 {
		t.Errorf("warnings: %v", rep.Warnings)
	}
	err = filepath.WalkDir(userCache, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		switch d.Name() {
		case "README", "trim.txt":
			return nil
		}
		rel, _ := filepath.Rel(userCache, path)
		t.Errorf("a go command added %s to the user's cache", rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
