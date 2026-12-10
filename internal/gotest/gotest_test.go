package gotest_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Broderick-Westrope/chimera/internal/gotest"
)

func TestExec(t *testing.T) {
	// The starved script burns a fixed slice of CPU per cycle and sleeps
	// the rest, so its CPU share stays well above a hung process's and
	// below a spinning one's however loaded the machine is.
	const starved = "while :; do i=0; while [ $i -lt 20000 ]; do i=$((i+1)); done; sleep 0.1; done"
	tests := map[string]struct {
		script   string
		timeout  time.Duration
		passed   bool
		timedOut bool
		spinning bool
		hung     bool
		maxWall  time.Duration
	}{
		"pass":                         {script: "exit 0", timeout: 5 * time.Second, passed: true, maxWall: 2 * time.Second},
		"fail":                         {script: "echo '--- FAIL: TestX (0.00s)'; exit 1", timeout: 5 * time.Second, maxWall: 2 * time.Second},
		"a leaked child doesn't hold":  {script: "sleep 30 & echo done", timeout: 10 * time.Second, passed: true, maxWall: 5 * time.Second},
		"a blocked process is hung":    {script: "sleep 30", timeout: 500 * time.Millisecond, timedOut: true, hung: true, maxWall: 5 * time.Second},
		"a spinning process times out": {script: "while :; do :; done", timeout: time.Second, timedOut: true, spinning: true, maxWall: 5 * time.Second},
		"a starved process isn't hung": {script: starved, timeout: 2 * time.Second, timedOut: true, maxWall: 6 * time.Second},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := gotest.Exec(context.Background(), t.TempDir(), tc.timeout, nil, "sh", "-c", tc.script)
			if res.Err != nil {
				t.Fatal(res.Err)
			}
			if res.Passed != tc.passed || res.TimedOut != tc.timedOut || res.Spinning != tc.spinning || res.Hung != tc.hung {
				t.Errorf("got passed=%v timedOut=%v spinning=%v hung=%v (cpu %s, wall %s)", res.Passed, res.TimedOut, res.Spinning, res.Hung, res.CPU, res.Wall)
			}
			if res.Wall > tc.maxWall {
				t.Errorf("took %s, want under %s", res.Wall, tc.maxWall)
			}
		})
	}
}

func TestExecReadsTheFirstFailure(t *testing.T) {
	res := gotest.Exec(context.Background(), t.TempDir(), 5*time.Second, nil, "sh", "-c",
		"echo '    --- FAIL: TestOuter/sub (0.00s)'; echo '--- FAIL: TestOuter (0.00s)'; exit 1")
	if res.FirstFail != "TestOuter" {
		t.Errorf("FirstFail = %q, want TestOuter", res.FirstFail)
	}
}

func TestRunPattern(t *testing.T) {
	if got := gotest.RunPattern([]string{"TestA", "ExampleB_c"}); got != "^(TestA|ExampleB_c)$" {
		t.Errorf("RunPattern = %q", got)
	}
}

func TestCompileTestsNamesEveryFileWithAnError(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":      "module example.com/c\n\ngo 1.24\n",
		"c.go":        "package c\n\nfunc One() int { return 1 }\n",
		"a_test.go":   "package c\n\nvar _ = Two()\n",
		"b_test.go":   "package c\n\nvar _ = Three()\n",
		"one_test.go": "package c\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) { _ = One() }\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := gotest.CompileTests(context.Background(), dir, os.DevNull, "", nil)
	if err == nil {
		t.Fatalf("the build passed:\n%s", out)
	}
	errs := gotest.CompileErrors(out)
	if len(errs) != 2 || !strings.Contains(strings.Join(errs["./a_test.go"], ""), "undefined: Two") || !strings.Contains(strings.Join(errs["./b_test.go"], ""), "undefined: Three") {
		t.Errorf("compile errors = %q, from:\n%s", errs, out)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := gotest.CompileTests(ctx, dir, os.DevNull, "", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want the cancellation", err)
	}
}

func TestExecSaysWhenItCutTheOutput(t *testing.T) {
	tests := map[string]struct {
		script    string
		truncated bool
	}{
		"short": {script: "echo hi"},
		"long":  {script: "head -c 300000 /dev/zero | tr '\\0' x", truncated: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			res := gotest.Exec(context.Background(), t.TempDir(), 10*time.Second, nil, "sh", "-c", tc.script)
			if res.Err != nil {
				t.Fatal(res.Err)
			}
			if res.Truncated != tc.truncated {
				t.Errorf("truncated = %v, want %v (output %d bytes)", res.Truncated, tc.truncated, len(res.Output))
			}
		})
	}
}
