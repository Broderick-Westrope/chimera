package gotest_test

import (
	"context"
	"testing"
	"time"

	"github.com/Broderick-Westrope/chimera/internal/gotest"
)

func TestExec(t *testing.T) {
	tests := map[string]struct {
		script   string
		timeout  time.Duration
		passed   bool
		timedOut bool
		spinning bool
		maxWall  time.Duration
	}{
		"pass":                         {script: "exit 0", timeout: 5 * time.Second, passed: true, maxWall: 2 * time.Second},
		"fail":                         {script: "echo '--- FAIL: TestX (0.00s)'; exit 1", timeout: 5 * time.Second, maxWall: 2 * time.Second},
		"a leaked child doesn't hold":  {script: "sleep 30 & echo done", timeout: 10 * time.Second, passed: true, maxWall: 5 * time.Second},
		"a blocked process times out":  {script: "sleep 30", timeout: 500 * time.Millisecond, timedOut: true, maxWall: 5 * time.Second},
		"a spinning process times out": {script: "while :; do :; done", timeout: time.Second, timedOut: true, spinning: true, maxWall: 5 * time.Second},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := gotest.Exec(context.Background(), t.TempDir(), tc.timeout, nil, "sh", "-c", tc.script)
			if res.Err != nil {
				t.Fatal(res.Err)
			}
			if res.Passed != tc.passed || res.TimedOut != tc.timedOut || res.Spinning != tc.spinning {
				t.Errorf("got passed=%v timedOut=%v spinning=%v (cpu %s, wall %s)", res.Passed, res.TimedOut, res.Spinning, res.CPU, res.Wall)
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
