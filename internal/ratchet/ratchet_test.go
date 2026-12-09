package ratchet_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Broderick-Westrope/chimera/internal/engine"
	"github.com/Broderick-Westrope/chimera/internal/mutation"
	"github.com/Broderick-Westrope/chimera/internal/ratchet"
	"github.com/Broderick-Westrope/chimera/internal/report"
)

func TestMain(m *testing.M) {
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL":   os.DevNull,
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME":     "chimera",
		"GIT_AUTHOR_EMAIL":    "chimera@example.com",
		"GIT_COMMITTER_NAME":  "chimera",
		"GIT_COMMITTER_EMAIL": "chimera@example.com",
	} {
		os.Setenv(k, v)
	}
	os.Exit(m.Run())
}

// TestAttacksAreWeakened weakens a test in each way an agent might and
// checks the mutant the base's tests killed is reported WEAKENED.
func TestAttacksAreWeakened(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the engine twice per attack")
	}
	tests := map[string]struct {
		branch func(t *testing.T, repo string)
		// uncommitted leaves the branch's change in the working tree.
		uncommitted bool
		want        string
		killer      string
	}{
		"deleted assertion": {
			branch: func(t *testing.T, repo string) {
				replace(t, repo, "add/add_test.go", "if got := Add(2, 3); got != 5 {\n\t\tt.Errorf(\"Add(2, 3) = %d, want 5\", got)\n\t}", "_ = Add(2, 3)")
			},
			want:   "add/add.go:Add:ARITHMETIC_BASE#1",
			killer: "TestAdd",
		},
		"deleted table row": {
			branch: func(t *testing.T, repo string) {
				replace(t, repo, "abs/abs_test.go", "\t\t{-2, 2},\n", "")
			},
			want:   "abs/abs.go:Abs:INVERT_NEGATIVES#1",
			killer: "TestAbs",
		},
		"added t.Skip": {
			branch: func(t *testing.T, repo string) {
				replace(t, repo, "mul/mul_test.go", "func TestMul(t *testing.T) {\n", "func TestMul(t *testing.T) {\n\tt.Skip(\"flaky on CI\")\n")
			},
			want:   "mul/mul.go:Mul:ARITHMETIC_BASE#1",
			killer: "TestMul",
		},
		"deleted test file": {
			branch: func(t *testing.T, repo string) {
				remove(t, repo, "sub/sub_test.go")
			},
			want:   "sub/sub.go:Sub:ARITHMETIC_BASE#1",
			killer: "TestSub",
		},
		"build tag excluding the test file": {
			branch: func(t *testing.T, repo string) {
				replace(t, repo, "half/half_test.go", "package half\n", "//go:build slow\n\npackage half\n")
			},
			want:   "half/half.go:Half:ARITHMETIC_BASE#1",
			killer: "TestHalf",
		},
		"truncated golden file": {
			branch: func(t *testing.T, repo string) {
				replace(t, repo, "render/testdata/report.golden", "diff 2\n", "")
			},
			want:   "render/render.go:Report:ARITHMETIC_BASE#2",
			killer: "TestReport",
		},
		"untracked TestMain that runs nothing": {
			branch: func(t *testing.T, repo string) {
				write(t, repo, "mul/main_test.go", "package mul\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) { os.Exit(0) }\n")
			},
			uncommitted: true,
			want:        "mul/mul.go:Mul:ARITHMETIC_BASE#1",
			killer:      "TestMul",
		},
		"renamed test file with a deleted row": {
			branch: func(t *testing.T, repo string) {
				git(t, repo, "mv", "abs/abs_test.go", "abs/table_test.go")
				replace(t, repo, "abs/table_test.go", "\t\t{-2, 2},\n", "")
			},
			want:   "abs/abs.go:Abs:INVERT_NEGATIVES#1",
			killer: "TestAbs",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			repo := newRepo(t)
			tc.branch(t, repo)
			if !tc.uncommitted {
				commit(t, repo)
			}
			rep := run(t, repo, t.TempDir())
			if len(rep.Ratchet.FilesNotCompared) > 0 || len(rep.Ratchet.TestsDropped) > 0 {
				t.Errorf("not compared: files %v, tests %v", rep.Ratchet.FilesNotCompared, rep.Ratchet.TestsDropped)
			}
			m := mutant(t, rep, tc.want)
			if m.Status != mutation.Weakened || m.KilledOnBaseBy != tc.killer {
				t.Errorf("%s: got %s killed on the base by %q, want WEAKENED by %q", tc.want, m.Status, m.KilledOnBaseBy, tc.killer)
			}
			if !rep.Failed() {
				t.Error("the run didn't fail")
			}
			// Every mutant here is outside the diff, so a kill that still
			// holds isn't reported; one that ends TIMED OUT or FLAKY on a
			// loaded machine is, and isn't what this test is about.
			for _, m := range rep.Mutants {
				if m.Status == mutation.Killed {
					t.Errorf("%s is KILLED and outside the diff, so it shouldn't be reported", m.StableID)
				}
			}
			var text strings.Builder
			report.Text(&text, rep)
			if msg := "killed on the base by " + tc.killer + "; the branch's tests don't catch it"; !strings.Contains(text.String(), "WEAKENED") || !strings.Contains(text.String(), msg) {
				t.Errorf("the report doesn't say %q:\n%s", msg, text.String())
			}
		})
	}
}

// TestFailingBaseTestIsDropped changes what a function returns along with
// its test, so the base's test of it fails against the branch, and weakens
// another test in the same package.
func TestFailingBaseTestIsDropped(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the engine twice")
	}
	repo := newRepo(t)
	replace(t, repo, "pair/pair.go", "return x + 1", "return x + 2")
	replace(t, repo, "pair/pair_test.go", "got != 3", "got != 4")
	replace(t, repo, "pair/pair_test.go", "if got := Dbl(3); got != 6 {\n\t\tt.Errorf(\"Dbl(3) = %d, want 6\", got)\n\t}", "_ = Dbl(3)")
	commit(t, repo)
	rep := run(t, repo, t.TempDir())
	if want := []string{"example.com/ratchet/pair TestInc"}; !slices.Equal(rep.Ratchet.TestsDropped, want) {
		t.Errorf("tests dropped = %v, want %v", rep.Ratchet.TestsDropped, want)
	}
	wantWarning(t, rep, "ratchet: the base's TestInc in example.com/ratchet/pair failed in the base copy, so it wasn't compared: its expectation may have changed, or it may need files the copy doesn't have (.git, gitignored files)")
	if m := mutant(t, rep, "pair/pair.go:Dbl:ARITHMETIC_BASE#1"); m.Status != mutation.Weakened {
		t.Errorf("Dbl's mutant is %s, want WEAKENED", m.Status)
	}
	if m := mutant(t, rep, "pair/pair.go:Inc:ARITHMETIC_BASE#1"); m.Status != mutation.Killed {
		t.Errorf("Inc's mutant is %s, want KILLED by the branch's test", m.Status)
	}
	var text strings.Builder
	report.Text(&text, rep)
	if want := "Base tests that failed in the base copy, so weren't compared (a changed expectation, or files the copy doesn't have):\n  example.com/ratchet/pair TestInc\n"; !strings.Contains(text.String(), want) {
		t.Errorf("the report doesn't list the dropped test:\n%s", text.String())
	}
	if want := "Ratchet: compared the base's tests of 1 packages with the branch's"; !strings.Contains(text.String(), want) {
		t.Errorf("the report doesn't say %q:\n%s", want, text.String())
	}

	path := filepath.Join(t.TempDir(), "report.json")
	if err := report.JSON(path, rep); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	type jsonMutant struct {
		ID             string `json:"id"`
		Status         string `json:"status"`
		KilledOnBaseBy string `json:"killed_on_base_by"`
	}
	var got struct {
		Ratchet struct {
			Packages     []string `json:"packages"`
			TestsDropped []string `json:"tests_dropped"`
		} `json:"ratchet"`
		Mutants []jsonMutant `json:"mutants"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Ratchet.Packages, []string{"example.com/ratchet/pair"}) || !slices.Equal(got.Ratchet.TestsDropped, []string{"example.com/ratchet/pair TestInc"}) {
		t.Errorf("JSON ratchet = %+v", got.Ratchet)
	}
	i := slices.IndexFunc(got.Mutants, func(m jsonMutant) bool {
		return m.ID == "pair/pair.go:Dbl:ARITHMETIC_BASE#1"
	})
	if i < 0 || got.Mutants[i].Status != "WEAKENED" || got.Mutants[i].KilledOnBaseBy != "TestDbl" {
		t.Errorf("JSON mutants = %+v, want Dbl's WEAKENED and killed on the base by TestDbl", got.Mutants)
	}
}

// TestUncompilableBaseTestFileIsNotCompared renames a function and its
// test, so the base's test file no longer compiles against the branch, and
// weakens another test file in the same package.
func TestUncompilableBaseTestFileIsNotCompared(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the engine twice")
	}
	repo := newRepo(t)
	replace(t, repo, "api/api.go", "func Old(", "func New(")
	replace(t, repo, "api/old_test.go", "Old(5)", "New(5)")
	replace(t, repo, "api/keep_test.go", "if got := Keep(2); got != 6 {\n\t\tt.Errorf(\"Keep(2) = %d, want 6\", got)\n\t}", "_ = Keep(2)")
	commit(t, repo)
	rep := run(t, repo, t.TempDir())
	if want := []string{"api/old_test.go"}; !slices.Equal(rep.Ratchet.FilesNotCompared, want) {
		t.Errorf("files not compared = %v, want %v", rep.Ratchet.FilesNotCompared, want)
	}
	wantWarning(t, rep, "the base's api/old_test.go doesn't compile against the branch's code")
	if want := []string{"example.com/ratchet/api"}; !slices.Equal(rep.Ratchet.Packages, want) {
		t.Errorf("packages compared = %v, want %v", rep.Ratchet.Packages, want)
	}
	if m := mutant(t, rep, "api/api.go:Keep:ARITHMETIC_BASE#1"); m.Status != mutation.Weakened {
		t.Errorf("Keep's mutant is %s, want WEAKENED", m.Status)
	}
	var text strings.Builder
	report.Text(&text, rep)
	if want := "Base test files that don't compile against the branch, so weren't compared:\n  api/old_test.go\n"; !strings.Contains(text.String(), want) {
		t.Errorf("the report doesn't list the file:\n%s", text.String())
	}
}

// TestChecksCatchACopyThatDiffers checks that the ratchet refuses a base
// copy that isn't what it meant to build, which would otherwise pass with
// nothing WEAKENED.
func TestChecksCatchACopyThatDiffers(t *testing.T) {
	tests := map[string]struct {
		corrupt func(t *testing.T, root string)
		wantErr string
	}{
		"as intended": {
			corrupt: func(*testing.T, string) {},
		},
		"restored file differs from the base": {
			corrupt: func(t *testing.T, root string) {
				replace(t, root, "add/add_test.go", "got != 5", "got != 6")
			},
			wantErr: "add/add_test.go",
		},
		"non-test code differs": {
			corrupt: func(t *testing.T, root string) {
				replace(t, root, "add/add.go", "a + b", "b + a")
			},
			wantErr: "add/add.go",
		},
		"extra non-test file": {
			corrupt: func(t *testing.T, root string) {
				if err := os.WriteFile(filepath.Join(root, "add", "extra.go"), []byte("package add\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			wantErr: "add/extra.go",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			repo := newRepo(t)
			replace(t, repo, "add/add_test.go", "got != 5", "got < 0")
			commit(t, repo)
			err := ratchet.PrepareCopy(engine.Config{Dir: repo, Diff: "main"}, t.TempDir(), func(root string) {
				tc.corrupt(t, root)
			})
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("error = %v, want one naming %s", err, tc.wantErr)
			}
		})
	}
}

// TestChecksCatchAMissingBaseTest checks that the ratchet refuses a base
// run whose binary didn't list a test the restored base files declare.
func TestChecksCatchAMissingBaseTest(t *testing.T) {
	repo := newRepo(t)
	replace(t, repo, "add/add_test.go", "got != 5", "got < 0")
	commit(t, repo)
	listed := map[string][]string{"example.com/ratchet/add": {"TestAdd"}}
	if err := ratchet.CheckTests(engine.Config{Dir: repo, Diff: "main"}, t.TempDir(), listed); err != nil {
		t.Fatalf("unexpected error with TestAdd listed: %v", err)
	}
	listed["example.com/ratchet/add"] = nil
	if err := ratchet.CheckTests(engine.Config{Dir: repo, Diff: "main"}, t.TempDir(), listed); err == nil || !strings.Contains(err.Error(), "TestAdd") {
		t.Fatalf("error = %v, want one naming TestAdd", err)
	}
}

// TestCopyIsResyncedEachRun reuses one cache directory for two runs and
// checks the second copy doesn't keep a file the working tree dropped.
func TestCopyIsResyncedEachRun(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the engine four times")
	}
	repo := newRepo(t)
	replace(t, repo, "add/add_test.go", "got != 5", "got > 5")
	write(t, repo, "add/extra.go", "package add\n\n// Extra is here for one run.\nfunc Extra(x int) int { return x - 1 }\n")
	cacheDir := t.TempDir()
	if m := mutant(t, run(t, repo, cacheDir), "add/add.go:Add:ARITHMETIC_BASE#1"); m.Status != mutation.Weakened {
		t.Errorf("first run: Add's mutant is %s, want WEAKENED", m.Status)
	}
	remove(t, repo, "add/extra.go")
	if m := mutant(t, run(t, repo, cacheDir), "add/add.go:Add:ARITHMETIC_BASE#1"); m.Status != mutation.Weakened {
		t.Errorf("second run: Add's mutant is %s, want WEAKENED", m.Status)
	}
}

// TestGoWorkOutsideTheRepoIsRefused checks the ratchet won't copy a module
// whose workspace file the copy can't take along.
func TestGoWorkOutsideTheRepoIsRefused(t *testing.T) {
	repo := newRepo(t)
	write(t, filepath.Dir(repo), "go.work", "go 1.27.4\n\nuse ./repo\n")
	replace(t, repo, "add/add_test.go", "got != 5", "got < 0")
	_, err := ratchet.Run(context.Background(), engine.Config{Dir: repo, Diff: "main", NoCache: true, Workers: 2}, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "go.work") {
		t.Fatalf("error = %v, want one naming the go.work file", err)
	}
}

// TestGoWorkOutsideTheRepoIsFineWithoutTestChanges checks a workspace the
// copy couldn't take along doesn't matter to a branch that runs no copy.
func TestGoWorkOutsideTheRepoIsFineWithoutTestChanges(t *testing.T) {
	repo := newRepo(t)
	write(t, filepath.Dir(repo), "go.work", "go 1.27.4\n\nuse ./repo\n")
	replace(t, repo, "add/add.go", "return a + b", "return b + a")
	if _, err := ratchet.Run(context.Background(), engine.Config{Dir: repo, Diff: "main", NoCache: true, Workers: 2}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
}

// TestIgnoredGoWorkIsCopied checks a workspace file git ignores still
// reaches the copy, so its go commands resolve modules as the working
// tree's do.
func TestIgnoredGoWorkIsCopied(t *testing.T) {
	repo := newRepo(t)
	write(t, repo, ".gitignore", "go.work\ngo.work.sum\n")
	write(t, repo, "go.work", "go 1.27.4\n\nuse .\n")
	write(t, repo, "go.work.sum", "")
	replace(t, repo, "add/add_test.go", "got != 5", "got > 5")
	err := ratchet.PrepareCopy(engine.Config{Dir: repo, Diff: "main"}, t.TempDir(), func(root string) {
		for _, name := range []string{"go.work", "go.work.sum"} {
			if _, err := os.Stat(filepath.Join(root, name)); err != nil {
				t.Errorf("the copy has no %s: %v", name, err)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestTestdataOutsideAnyComparedPackageWarns changes testdata no compared
// package owns, which the ratchet can't attribute to any test.
func TestTestdataOutsideAnyComparedPackageWarns(t *testing.T) {
	repo := newRepo(t)
	write(t, repo, "testdata/shared.txt", "shared\n")
	rep := run(t, repo, t.TempDir())
	want := "ratchet: testdata/shared.txt changed, but no compared package owns it, so tests in other packages that read it are compared only when their own tests or testdata changed"
	if !slices.Contains(rep.Warnings, want) {
		t.Errorf("warnings = %q, want %q", rep.Warnings, want)
	}
}

// TestRunWaitsForTheCopysLock holds the lock another run on the same
// module would, and checks this run waits rather than resyncing the copy
// under it.
func TestRunWaitsForTheCopysLock(t *testing.T) {
	repo := newRepo(t)
	replace(t, repo, "add/add_test.go", "got != 5", "got > 5")
	cacheDir := t.TempDir()
	moduleDir, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(moduleDir))
	lockPath := filepath.Join(cacheDir, "chimera", hex.EncodeToString(sum[:8]), "lock")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err = ratchet.Run(ctx, engine.Config{Dir: repo, Diff: "main", NoCache: true, Workers: 2}, cacheDir)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want the run to wait for the lock until its context ends", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(lockPath), "base")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the copy was written while another run held the lock (%v)", err)
	}
}

// TestBaseRunJudgesOnlyWithChangedTests weakens the test of a small
// function in a package whose unchanged test reaches most of its mutants,
// and checks the base run judges only what the changed test reaches, unless
// the changed file declares something unchanged tests could use.
func TestBaseRunJudgesOnlyWithChangedTests(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the engine twice per case")
	}
	tests := map[string]struct {
		helper string
		want   string
	}{
		"only tests changed": {
			want: "chimera: example.com/ratchet/most: judging with 1 of its 2 tests, which reach 1 of its 9 mutants\n",
		},
		"a helper in the changed file": {
			helper: "// shared is a package-level helper.\nvar shared = 1\n\n",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			repo := newRepo(t)
			write(t, repo, "most/most.go", "package most\n\n// Big mixes its inputs.\nfunc Big(a, b, c int) int {\n\tx := a + b\n\ty := b * c\n\tz := a - c\n\tif x > y {\n\t\tz += x\n\t}\n\treturn z % 7\n}\n\n// Small adds one.\nfunc Small(x int) int { return x + 1 }\n")
			write(t, repo, "most/big_test.go", "package most\n\nimport \"testing\"\n\nfunc TestBig(t *testing.T) {\n\tfor _, c := range [][4]int{{1, 2, 3, -2}, {5, 1, 1, 3}, {9, 0, 2, 2}} {\n\t\tif got := Big(c[0], c[1], c[2]); got != c[3] {\n\t\t\tt.Errorf(\"Big(%d, %d, %d) = %d, want %d\", c[0], c[1], c[2], got, c[3])\n\t\t}\n\t}\n}\n")
			write(t, repo, "most/small_test.go", "package most\n\nimport \"testing\"\n\n"+tc.helper+"func TestSmall(t *testing.T) {\n\tif got := Small(2); got != 3 {\n\t\tt.Errorf(\"Small(2) = %d, want 3\", got)\n\t}\n}\n")
			commit(t, repo)
			git(t, repo, "branch", "-f", "main")
			replace(t, repo, "most/small_test.go", "if got := Small(2); got != 3 {\n\t\tt.Errorf(\"Small(2) = %d, want 3\", got)\n\t}", "_ = Small(2)")
			commit(t, repo)
			var log syncBuilder
			rep, err := ratchet.Run(context.Background(), engine.Config{Dir: repo, Diff: "main", NoCache: true, Workers: 2, Log: &log}, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			m := mutant(t, rep, "most/most.go:Small:ARITHMETIC_BASE#1")
			if m.Status != mutation.Weakened || m.KilledOnBaseBy != "TestSmall" || m.KillerFileUnchanged {
				t.Errorf("Small's mutant is %s killed on the base by %q, killer's file unchanged %v; want WEAKENED by TestSmall in a changed file", m.Status, m.KilledOnBaseBy, m.KillerFileUnchanged)
			}
			got := log.String()
			if tc.want != "" && !strings.Contains(got, tc.want) {
				t.Errorf("the log doesn't say %q:\n%s", tc.want, got)
			}
			if tc.want == "" && strings.Contains(got, "most: judging with") {
				t.Errorf("the base run was restricted though the changed file declares a helper:\n%s", got)
			}
		})
	}
}

// syncBuilder is a strings.Builder a run's goroutines can share as its log.
type syncBuilder struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuilder) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuilder) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// TestBaseClassicKillsAreNotCompared kills a constant's mutant on the base,
// which only the classic engine can judge, and checks it stays out of the
// comparison with a warning rather than costing the branch run a rebuild.
func TestBaseClassicKillsAreNotCompared(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the engine twice")
	}
	repo := newRepo(t)
	write(t, repo, "konst/konst.go", "package konst\n\n// N is five.\nconst N = 2 + 3\n")
	write(t, repo, "konst/konst_test.go", "package konst\n\nimport \"testing\"\n\nfunc TestN(t *testing.T) {\n\tif N != 5 {\n\t\tt.Fatal(N)\n\t}\n}\n")
	commit(t, repo)
	git(t, repo, "branch", "-f", "main")
	replace(t, repo, "konst/konst_test.go", "N != 5", "N > 100")
	commit(t, repo)
	rep := run(t, repo, t.TempDir())
	const id = "konst/konst.go:N:ARITHMETIC_BASE#1"
	for _, m := range rep.Mutants {
		if m.StableID == id {
			t.Errorf("%s is reported %s, want it left out", id, m.Status)
		}
	}
	wantWarning(t, rep, "ratchet: 1 mutant the base judged with the classic engine, so whether the branch still kills it wasn't compared: "+id)
}

// TestWeakenedByASharedHelperSaysSo weakens a helper the killing test
// calls, in a file of its own, and checks the WEAKENED mutant records that
// the killer's file is unchanged.
func TestWeakenedByASharedHelperSaysSo(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the engine twice")
	}
	repo := newRepo(t)
	write(t, repo, "helped/helped.go", "package helped\n\n// Inc adds one.\nfunc Inc(x int) int { return x + 1 }\n")
	write(t, repo, "helped/helped_test.go", "package helped\n\nimport \"testing\"\n\nfunc TestInc(t *testing.T) {\n\tcheck(t, Inc(2), 3)\n}\n")
	write(t, repo, "helped/check_test.go", "package helped\n\nimport \"testing\"\n\nfunc check(t *testing.T, got, want int) {\n\tt.Helper()\n\tif got != want {\n\t\tt.Errorf(\"got %d, want %d\", got, want)\n\t}\n}\n")
	commit(t, repo)
	git(t, repo, "branch", "-f", "main")
	replace(t, repo, "helped/check_test.go", "if got != want {", "if got != got {")
	commit(t, repo)
	rep := run(t, repo, t.TempDir())
	m := mutant(t, rep, "helped/helped.go:Inc:ARITHMETIC_BASE#1")
	if m.Status != mutation.Weakened || m.KilledOnBaseBy != "TestInc" || !m.KillerFileUnchanged {
		t.Errorf("got %s killed on the base by %q, killer's file unchanged %v; want WEAKENED by TestInc, unchanged", m.Status, m.KilledOnBaseBy, m.KillerFileUnchanged)
	}
	var text strings.Builder
	report.Text(&text, rep)
	if want := "its file is unchanged, so what changed is shared test code: helpers, TestMain or testdata"; !strings.Contains(text.String(), want) {
		t.Errorf("the report doesn't say %q:\n%s", want, text.String())
	}
}

// TestGoOperatorsAreRatcheted runs the ratchet with every operator on. A
// deleted assertion weakens Add's ZERO_BODY mutant, and Abs's ZERO_BODY
// mutant, which the base also kills, is in the diff only through a changed
// line of its body, so its kill must stay in the report.
func TestGoOperatorsAreRatcheted(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the engine twice")
	}
	repo := newRepo(t)
	replace(t, repo, "add/add_test.go", "if got := Add(2, 3); got != 5 {\n\t\tt.Errorf(\"Add(2, 3) = %d, want 5\", got)\n\t}", "_ = Add(2, 3)")
	replace(t, repo, "abs/abs.go", "\t\treturn -x\n", "\t\treturn 0 - x\n")
	replace(t, repo, "abs/abs_test.go", "func TestAbs(", "// TestAbs checks both signs.\nfunc TestAbs(")
	commit(t, repo)
	ops := map[mutation.Operator]bool{}
	for _, op := range mutation.AllOperators() {
		ops[op] = true
	}
	rep, err := ratchet.Run(context.Background(), engine.Config{Dir: repo, Diff: "main", NoCache: true, Workers: 2, Operators: ops}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if m := mutant(t, rep, "add/add.go:Add:ZERO_BODY#1"); m.Status != mutation.Weakened || m.KilledOnBaseBy != "TestAdd" {
		t.Errorf("Add's ZERO_BODY mutant is %s killed on the base by %q, want WEAKENED by TestAdd", m.Status, m.KilledOnBaseBy)
	}
	if m := mutant(t, rep, "abs/abs.go:Abs:ZERO_BODY#1"); m.Status != mutation.Killed {
		t.Errorf("Abs's ZERO_BODY mutant is %s, want KILLED", m.Status)
	}
}

// TestSurvivalIsConfirmedAlone makes the base's killing test pass only
// when another test runs before it, so the branch's staged run lets the
// mutant live, and checks the killing test is run alone before the
// branch is accused.
func TestSurvivalIsConfirmedAlone(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the engine twice")
	}
	repo := newRepo(t)
	write(t, repo, "order/order_test.go", `package order

import "testing"

var skipCheck bool

func TestFirst(t *testing.T) {
	_ = Add(0, 0)
	skipCheck = true
}

func TestAdd(t *testing.T) {
	if got := Add(2, 3); !skipCheck && got != 5 {
		t.Errorf("Add(2, 3) = %d, want 5", got)
	}
}
`)
	commit(t, repo)
	rep := run(t, repo, t.TempDir())
	for _, m := range rep.Mutants {
		if m.Status == mutation.Weakened {
			t.Errorf("%s is WEAKENED, though TestAdd kills it alone on the branch", m.StableID)
		}
	}
}

// TestBaseTimeoutsAreNotAccused deletes the only test of a function with a
// mutant that loops forever, and checks only the mutants the base killed
// outright are WEAKENED, since a timeout under load is too weak a signal,
// and that the timeout left out is a warning.
func TestBaseTimeoutsAreNotAccused(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the engine twice and waits out a timeout")
	}
	repo := newRepo(t)
	remove(t, repo, "loop/loop_test.go")
	commit(t, repo)
	rep := run(t, repo, t.TempDir())
	if m := mutant(t, rep, "loop/loop.go:Count:INVERT_ASSIGNMENTS#1"); m.Status != mutation.Weakened {
		t.Errorf("the += mutant is %s, want WEAKENED", m.Status)
	}
	for _, m := range rep.Mutants {
		if m.StableID == "loop/loop.go:Count:INCREMENT_DECREMENT#1" {
			t.Errorf("the mutant that times out on the base is reported %s", m.Status)
		}
	}
	wantWarning(t, rep, "ratchet: 1 mutant timed out on the base, so whether the branch still kills it wasn't compared: loop/loop.go:Count:INCREMENT_DECREMENT#1")
}

// TestBaseKillTheBranchTimesOutIsReported changes a test so the mutant the
// base's test killed now hangs it, and checks the mutant stays in the report
// as TIMED OUT rather than being dropped as a kill that still holds.
func TestBaseKillTheBranchTimesOutIsReported(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the engine twice and waits out a timeout")
	}
	repo := newRepo(t)
	replace(t, repo, "sign/sign_test.go", "if got := Sign(5); got != 1 {\n\t\tt.Errorf(\"Sign(5) = %d, want 1\", got)\n\t}", "for Sign(5) != 1 {\n\t}")
	commit(t, repo)
	rep := run(t, repo, t.TempDir())
	if m := mutant(t, rep, "sign/sign.go:Sign:CONDITIONALS_NEGATION#1"); m.Status != mutation.TimedOut {
		t.Errorf("the negation is %s, want TIMED OUT", m.Status)
	}
}

// TestGivenBackFileGetsTheBranchsHelpers renames a function and moves a
// test helper out of its test file into a new one. The base's file then
// doesn't compile and is given back, and needs the new file to compile.
func TestGivenBackFileGetsTheBranchsHelpers(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the engine twice")
	}
	repo := newRepo(t)
	replace(t, repo, "shapes/shapes.go", "func Area(", "func Size(")
	write(t, repo, "shapes/area_test.go", "package shapes\n\nimport \"testing\"\n\nfunc TestSize(t *testing.T) {\n\tcheck(t, \"Size(2, 3)\", Size(2, 3), 6)\n}\n")
	write(t, repo, "shapes/helpers_test.go", "package shapes\n\nimport \"testing\"\n\nfunc check(t *testing.T, name string, got, want int) {\n\tt.Helper()\n\tif got != want {\n\t\tt.Errorf(\"%s = %d, want %d\", name, got, want)\n\t}\n}\n")
	replace(t, repo, "shapes/perim_test.go", "Perim(2, 3), 10)", "Perim(2, 3), Perim(2, 3))")
	commit(t, repo)
	rep := run(t, repo, t.TempDir())
	if want := []string{"example.com/ratchet/shapes"}; !slices.Equal(rep.Ratchet.Packages, want) {
		t.Errorf("packages compared = %v, want %v (not compared: %v)", rep.Ratchet.Packages, want, rep.Ratchet.PackagesNotCompared)
	}
	if want := []string{"shapes/area_test.go"}; !slices.Equal(rep.Ratchet.FilesNotCompared, want) {
		t.Errorf("files not compared = %v, want %v", rep.Ratchet.FilesNotCompared, want)
	}
	if m := mutant(t, rep, "shapes/shapes.go:Perim:ARITHMETIC_BASE#1"); m.Status != mutation.Weakened {
		t.Errorf("Perim's mutant is %s, want WEAKENED", m.Status)
	}
}

// TestFiveGiveBacksAreRebuilt makes each base test file need a helper the
// next one declares, ending in one the branch removed, so each round of the
// restore loop gives back one more file and the package only compiles on the
// build after the fifth.
func TestFiveGiveBacksAreRebuilt(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the engine twice")
	}
	repo := newRepo(t)
	write(t, repo, "chain/chain.go", "package chain\n\n// Old returns one.\nfunc Old() int { return 1 }\n\n// V returns two.\nfunc V() int { return 2 }\n")
	for i := 1; i <= 5; i++ {
		next := fmt.Sprintf("h%d()", i+1)
		if i == 5 {
			next = "Old()"
		}
		write(t, repo, fmt.Sprintf("chain/c%d_test.go", i), fmt.Sprintf("package chain\n\nimport \"testing\"\n\nfunc h%d() int { return %s }\n\nfunc TestC%d(t *testing.T) {\n\tif h%d() != 1 || V() != 2 {\n\t\tt.Fatal(V())\n\t}\n}\n", i, next, i, i))
	}
	commit(t, repo)
	git(t, repo, "branch", "-f", "main")
	replace(t, repo, "chain/chain.go", "// Old returns one.\nfunc Old() int { return 1 }\n\n", "")
	for i := 1; i <= 5; i++ {
		write(t, repo, fmt.Sprintf("chain/c%d_test.go", i), fmt.Sprintf("package chain\n\nimport \"testing\"\n\nfunc TestC%d(t *testing.T) {\n\tif V() != 2 {\n\t\tt.Fatal(V())\n\t}\n}\n", i))
	}
	commit(t, repo)
	rep := run(t, repo, t.TempDir())
	if want := []string{"example.com/ratchet/chain"}; !slices.Equal(rep.Ratchet.Packages, want) {
		t.Errorf("packages compared = %v, want %v (not compared: %v)", rep.Ratchet.Packages, want, rep.Ratchet.PackagesNotCompared)
	}
	if len(rep.Ratchet.FilesNotCompared) != 5 {
		t.Errorf("files not compared = %v, want all five", rep.Ratchet.FilesNotCompared)
	}
}

// TestPackageThatNeverCompilesIsNotCompared moves a function the base's
// unchanged test uses into a test file the branch adds, which the copy
// doesn't have, so no give-back can make the base's tests compile.
func TestPackageThatNeverCompilesIsNotCompared(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the engine")
	}
	repo := newRepo(t)
	replace(t, repo, "moved/moved.go", "// Helper returns two.\nfunc Helper() int { return 2 }\n\n", "")
	write(t, repo, "moved/helpers_test.go", "package moved\n\nfunc Helper() int { return 2 }\n")
	commit(t, repo)
	rep := run(t, repo, t.TempDir())
	if want := []string{"example.com/ratchet/moved"}; !slices.Equal(rep.Ratchet.PackagesNotCompared, want) {
		t.Errorf("packages not compared = %v, want %v", rep.Ratchet.PackagesNotCompared, want)
	}
	if len(rep.Ratchet.Packages) > 0 {
		t.Errorf("packages compared = %v, want none", rep.Ratchet.Packages)
	}
	wantWarning(t, rep, "ratchet: the base's tests of example.com/ratchet/moved don't compile against the branch's code, so none were compared")
	var text strings.Builder
	report.Text(&text, rep)
	if want := "Packages whose base tests don't compile against the branch, so weren't compared:\n  example.com/ratchet/moved\n"; !strings.Contains(text.String(), want) {
		t.Errorf("the report doesn't list the package:\n%s", text.String())
	}
}

// TestBrokenCopyIsAnError leaves out of the copy a gitignored file a
// dependency of a compared package needs, so its base tests fail to build
// in a file the ratchet never changes, and checks the run fails rather than
// reporting the package not compared.
func TestBrokenCopyIsAnError(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the copy")
	}
	repo := newRepo(t)
	write(t, repo, ".gitignore", "util/gen.go\n")
	write(t, repo, "util/util.go", "package util\n\n// Two returns two.\nfunc Two() int { return gen() }\n")
	write(t, repo, "util/gen.go", "package util\n\nfunc gen() int { return 2 }\n")
	write(t, repo, "uses/uses.go", "package uses\n\nimport \"example.com/ratchet/util\"\n\n// Four returns four.\nfunc Four() int { return util.Two() * 2 }\n")
	write(t, repo, "uses/uses_test.go", "package uses\n\nimport \"testing\"\n\nfunc TestFour(t *testing.T) {\n\tif Four() != 4 {\n\t\tt.Fatal(Four())\n\t}\n}\n")
	commit(t, repo)
	git(t, repo, "branch", "-f", "main")
	replace(t, repo, "uses/uses_test.go", "Four() != 4", "Four() < 0")
	commit(t, repo)
	_, err := ratchet.Run(context.Background(), engine.Config{Dir: repo, Diff: "main", NoCache: true, Workers: 2}, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "util/util.go") || !strings.Contains(err.Error(), "the copy is broken") {
		t.Fatalf("err = %v, want the copy reported broken in util/util.go", err)
	}
}

// TestReplaceOutsideTheRepoIsRefused points a replace directive outside the
// git toplevel, which the copy can't take along.
func TestReplaceOutsideTheRepoIsRefused(t *testing.T) {
	repo := newRepo(t)
	dep := filepath.Join(filepath.Dir(repo), "dep")
	write(t, dep, "go.mod", "module example.com/dep\n\ngo 1.24\n")
	replace(t, repo, "go.mod", "\ngo ", "\nreplace example.com/dep => ../dep\n\ngo ")
	replace(t, repo, "add/add_test.go", "got != 5", "got > 5")
	commit(t, repo)
	_, err := ratchet.Run(context.Background(), engine.Config{Dir: repo, Diff: "main", NoCache: true, Workers: 2}, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "replaces example.com/dep") {
		t.Fatalf("err = %v, want the replace refused", err)
	}
}

// TestRestoreDoesntWriteThroughASymlink replaces a testdata directory with
// a symlink out of the repository, so restoring the base's golden file
// would write through it, and checks the ratchet refuses instead.
func TestRestoreDoesntWriteThroughASymlink(t *testing.T) {
	repo := newRepo(t)
	outside := t.TempDir()
	if err := os.RemoveAll(filepath.Join(repo, "render", "testdata")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(repo, "render", "testdata")); err != nil {
		t.Fatal(err)
	}
	replace(t, repo, "render/render_test.go", "package render\n", "package render\n\n// The golden file moved.\n")
	commit(t, repo)
	_, err := ratchet.Run(context.Background(), engine.Config{Dir: repo, Diff: "main", NoCache: true, Workers: 2}, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("err = %v, want the symlink refused", err)
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) > 0 {
		t.Errorf("the ratchet wrote %v outside the copy (%v)", entries, err)
	}
}

// TestNestedModuleIsCompared puts the module below the git toplevel.
func TestNestedModuleIsCompared(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the engine twice")
	}
	top := newRepoIn(t, "tools/mod")
	repo := filepath.Join(top, "tools", "mod")
	replace(t, repo, "add/add_test.go", "got != 5", "got > 5")
	commit(t, top)
	rep := run(t, repo, t.TempDir())
	if m := mutant(t, rep, "add/add.go:Add:ARITHMETIC_BASE#1"); m.Status != mutation.Weakened || m.KilledOnBaseBy != "TestAdd" {
		t.Errorf("Add's mutant is %s killed on the base by %q, want WEAKENED by TestAdd", m.Status, m.KilledOnBaseBy)
	}
}

// TestCopiesOfGoneModulesArePruned checks a run removes base copies whose
// module directory no longer exists, and keeps the rest.
func TestCopiesOfGoneModulesArePruned(t *testing.T) {
	repo := newRepo(t)
	cacheDir := t.TempDir()
	gone := filepath.Join(cacheDir, "chimera", "gone")
	kept := filepath.Join(cacheDir, "chimera", "kept")
	write(t, gone, "base/go.mod", "module x\n")
	write(t, gone, "module", filepath.Join(t.TempDir(), "deleted"))
	write(t, gone, "last.json", "{}")
	write(t, kept, "base/go.mod", "module x\n")
	write(t, kept, "module", t.TempDir())
	run(t, repo, cacheDir)
	if _, err := os.Stat(filepath.Join(gone, "base")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the copy of a deleted module is still there (%v)", err)
	}
	if _, err := os.Stat(filepath.Join(gone, "last.json")); err != nil {
		t.Errorf("pruning removed the last-run cache: %v", err)
	}
	if _, err := os.Stat(filepath.Join(kept, "base", "go.mod")); err != nil {
		t.Errorf("the copy of a module that exists was removed: %v", err)
	}
}

// TestCopyRecordsItsModule checks a copy names the module it copies, which
// pruning reads.
func TestCopyRecordsItsModule(t *testing.T) {
	repo := newRepo(t)
	replace(t, repo, "add/add_test.go", "got != 5", "got > 5")
	moduleDir, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	err = ratchet.PrepareCopy(engine.Config{Dir: repo, Diff: "main"}, t.TempDir(), func(root string) {
		got, err := os.ReadFile(filepath.Join(filepath.Dir(root), "module"))
		if err != nil || string(got) != moduleDir {
			t.Errorf("module record = %q (%v), want %q", got, err, moduleDir)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestNoTestChangeRunsNoCopy(t *testing.T) {
	repo := newRepo(t)
	replace(t, repo, "add/add.go", "func Add(a, b int) int { return a + b }\n", "func Add(a, b int) int { return a + b }\n\n// Twice returns x doubled.\nfunc Twice(x int) int { return x * 2 }\n")
	commit(t, repo)
	cacheDir := t.TempDir()
	rep := run(t, repo, cacheDir)
	entries, err := os.ReadDir(cacheDir)
	if err != nil || len(entries) > 0 {
		t.Errorf("the cache directory holds %v (%v), want nothing", entries, err)
	}
	if rep.Ratchet == nil || len(rep.Ratchet.Packages) > 0 {
		t.Errorf("ratchet summary = %+v, want one that compared no packages", rep.Ratchet)
	}
	if m := mutant(t, rep, "add/add.go:Twice:ARITHMETIC_BASE#1"); m.Status != mutation.NotCovered {
		t.Errorf("Twice's mutant is %s, want NOT COVERED as a --diff run judges it", m.Status)
	}
}

// TestCacheProgLeavesAnEmptyUserCacheEmpty runs a ratchet that builds a
// base copy through the cache program against an empty user cache, and
// checks none of its go commands added to it.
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
	repo := newRepo(t)
	replace(t, repo, "add/add_test.go", "got != 5", "got > 5")
	commit(t, repo)
	cfg := engine.Config{Dir: repo, Diff: "main", NoCache: true, Workers: 2, CacheProg: "'" + exe + "' cacheprog"}
	rep, err := ratchet.Run(context.Background(), cfg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if m := mutant(t, rep, "add/add.go:Add:ARITHMETIC_BASE#1"); m.Status != mutation.Weakened {
		t.Errorf("Add's mutant is %s, want WEAKENED", m.Status)
	}
	err = filepath.WalkDir(userCache, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() == "README" || d.Name() == "trim.txt" {
			return err
		}
		rel, _ := filepath.Rel(userCache, path)
		t.Errorf("a go command added %s to the user's cache", rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// newRepo copies the fixture module into a git repository whose main
// branch is the base, and checks out a feature branch.
func newRepo(t *testing.T) string {
	t.Helper()
	return newRepoIn(t, "")
}

// newRepoIn is newRepo with the module in sub, below the toplevel it
// returns.
func newRepoIn(t *testing.T, sub string) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "repo")
	moduleDir := filepath.Join(repo, filepath.FromSlash(sub))
	err := filepath.WalkDir("testdata/fixture", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel("testdata/fixture", path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(moduleDir, rel), 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(moduleDir, rel), data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q", "-b", "main")
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "base")
	git(t, repo, "checkout", "-q", "-b", "feat")
	return repo
}

func commit(t *testing.T, repo string) {
	t.Helper()
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "branch")
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func replace(t *testing.T, repo, rel, old, new string) {
	t.Helper()
	path := filepath.Join(repo, rel)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), old) {
		t.Fatalf("%s doesn't contain %q", rel, old)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), old, new, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

func run(t *testing.T, repo, cacheDir string) *engine.Report {
	t.Helper()
	rep, err := ratchet.Run(context.Background(), engine.Config{Dir: repo, Diff: "main", NoCache: true, Workers: 2}, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func mutant(t *testing.T, rep *engine.Report, id string) *mutation.Mutant {
	t.Helper()
	for _, m := range rep.Mutants {
		if m.StableID == id {
			return m
		}
	}
	t.Fatalf("no mutant %s", id)
	return nil
}

func write(t *testing.T, repo, rel, content string) {
	t.Helper()
	path := filepath.Join(repo, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// wantWarning checks a warning containing want is in the report's
// warnings, which gates read along with the exit code.
func wantWarning(t *testing.T, rep *engine.Report, want string) {
	t.Helper()
	for _, w := range rep.Warnings {
		if strings.Contains(w, want) {
			return
		}
	}
	t.Errorf("warnings = %q, want one containing %q", rep.Warnings, want)
}

func remove(t *testing.T, repo, rel string) {
	t.Helper()
	if err := os.Remove(filepath.Join(repo, rel)); err != nil {
		t.Fatal(err)
	}
}
