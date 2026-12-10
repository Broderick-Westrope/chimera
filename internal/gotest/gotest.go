// Package gotest runs the go command and compiled test binaries.
package gotest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// WriteOverlay writes files into dir and returns the path of an overlay
// file mapping each original path to its copy, for go's -overlay flag.
func WriteOverlay(dir string, files map[string][]byte) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create overlay directory: %w", err)
	}
	replace := map[string]string{}
	i := 0
	for path, src := range files {
		copyPath := filepath.Join(dir, fmt.Sprintf("%d_%s", i, filepath.Base(path)))
		i++
		if err := os.WriteFile(copyPath, src, 0o644); err != nil {
			return "", fmt.Errorf("write overlay file for %s: %w", path, err)
		}
		replace[path] = copyPath
	}
	data, err := json.Marshal(map[string]map[string]string{"Replace": replace})
	if err != nil {
		return "", fmt.Errorf("encode overlay: %w", err)
	}
	overlay := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlay, data, 0o644); err != nil {
		return "", fmt.Errorf("write overlay: %w", err)
	}
	return overlay, nil
}

// BuildError is a build that failed, with the go command's output.
type BuildError struct {
	Pkg    string
	Output string
}

func (e *BuildError) Error() string {
	return fmt.Sprintf("build tests of %s:\n%s", e.Pkg, e.Output)
}

// BuildTest compiles the test binary of the package in pkgDir to out, with
// an optional overlay. It returns false when the package has no tests.
func BuildTest(ctx context.Context, pkgDir, overlay, out, tags string, env []string) (bool, error) {
	args := []string{"test", "-c", "-vet=off", "-o", out}
	if overlay != "" {
		args = append(args, "-overlay", overlay)
	}
	if tags != "" {
		args = append(args, "-tags", tags)
	}
	args = append(args, ".")
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = pkgDir
	cmd.Env = cleanEnv(pkgDir, env)
	inGroup(cmd)
	output, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, &BuildError{Pkg: pkgDir, Output: string(output)}
	}
	if _, err := os.Stat(out); err != nil {
		return false, nil
	}
	return true, nil
}

// CompileTests builds the tests of the package in dir to out, which may be
// os.DevNull, in its own process group, and returns the go command's
// output. It reports every compile error rather than the first ten, so one
// build names every file that doesn't compile. It returns the context's
// error when the context ended.
func CompileTests(ctx context.Context, dir, out, tags string, env []string) ([]byte, error) {
	if out != os.DevNull {
		_ = os.Remove(out)
	}
	args := []string{"test", "-c", "-o", out, "-vet=off", "-gcflags=-e"}
	if tags != "" {
		args = append(args, "-tags", tags)
	}
	cmd := exec.CommandContext(ctx, "go", append(args, ".")...)
	cmd.Dir = dir
	cmd.Env = cleanEnv(dir, env)
	inGroup(cmd)
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return output, ctx.Err()
	}
	return output, err
}

var compileError = regexp.MustCompile(`(?m)^(\S[^:\n]*\.go):\d+:\d+: (.*)$`)

// CompileErrors maps each Go file a failed build's output names an error
// in, as the go command wrote its path, to the messages of its errors.
func CompileErrors(output []byte) map[string][]string {
	errs := map[string][]string{}
	for _, m := range compileError.FindAllSubmatch(output, -1) {
		errs[string(m[1])] = append(errs[string(m[1])], string(m[2]))
	}
	return errs
}

// ListTests returns the tests, examples and fuzz targets a test binary
// runs, without benchmarks.
func ListTests(ctx context.Context, bin, dir string) ([]string, error) {
	cmd := exec.CommandContext(ctx, bin, "-test.list=.")
	cmd.Dir = dir
	cmd.Env = cleanEnv(dir, nil)
	inGroup(cmd)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("list tests of %s: %w", bin, err)
	}
	var names []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "Benchmark") {
			continue
		}
		if strings.HasPrefix(line, "Test") || strings.HasPrefix(line, "Example") || strings.HasPrefix(line, "Fuzz") {
			names = append(names, line)
		}
	}
	return names, nil
}

// Result is how a process ended.
type Result struct {
	Passed   bool
	TimedOut bool
	// Spinning is true for a timed-out process that used most of its wall
	// time on the CPU, which suggests an infinite loop rather than a
	// starved machine.
	Spinning bool
	// Hung is true for a timed-out process that used almost no CPU: a
	// deadlock, or a process a saturated machine barely scheduled.
	Hung bool
	// NoTests is true when the test binary ran nothing, which means the
	// selection was wrong.
	NoTests     bool
	BuildFailed bool
	Wall        time.Duration
	CPU         time.Duration
	// FirstFail is the first top-level test that printed --- FAIL.
	FirstFail string
	Output    string
	// Truncated is true when the process wrote more than Output keeps.
	Truncated bool
	Err       error
}

const maxOutput = 256 << 10

var failLine = regexp.MustCompile(`(?m)^\s*--- FAIL: ([^\s/]+)`)

// Exec runs a command in its own process group with a timeout, and kills
// the whole group when it ends so no test child outlives it.
func Exec(ctx context.Context, dir string, timeout time.Duration, env []string, name string, args ...string) Result {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = cleanEnv(dir, env)
	var out limitedBuffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// A test can leave a child holding the output pipe open; without a
	// delay Wait would block until that child exits, and a passing run
	// would look like a timeout.
	cmd.WaitDelay = waitDelay

	start := time.Now()
	if err := cmd.Start(); err != nil {
		return Result{Err: fmt.Errorf("start %s: %w", name, err)}
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var waitErr error
	timedOut := false
	select {
	case waitErr = <-done:
	case <-timer.C:
		timedOut = true
		killGroup(cmd)
		waitErr = <-done
	case <-ctx.Done():
		killGroup(cmd)
		<-done
		return Result{Err: ctx.Err()}
	}
	killGroup(cmd)

	res := Result{Wall: time.Since(start), Output: out.String(), Truncated: out.truncated, TimedOut: timedOut}
	if cmd.ProcessState != nil {
		res.CPU = cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()
	}
	if timedOut {
		res.Spinning = res.CPU >= res.Wall/2
		res.Hung = res.CPU < res.Wall/50
		return res
	}
	if m := failLine.FindStringSubmatch(res.Output); m != nil {
		res.FirstFail = m[1]
	}
	res.NoTests = strings.Contains(res.Output, "testing: warning: no tests to run")
	res.BuildFailed = strings.Contains(res.Output, "[build failed]") || strings.Contains(res.Output, "[setup failed]")
	var exitErr *exec.ExitError
	switch {
	case waitErr == nil, errors.Is(waitErr, exec.ErrWaitDelay) && cmd.ProcessState.Success():
		res.Passed = true
	case errors.As(waitErr, &exitErr):
		res.Passed = false
	default:
		res.Err = waitErr
	}
	return res
}

// waitDelay is how long Exec waits for a finished process's output pipes
// to close before closing them itself.
const waitDelay = 2 * time.Second

// inGroup starts cmd in its own process group and makes cancelling its
// context kill the whole group, so the go command's compiler and linker
// children stop too.
func inGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		killGroup(cmd)
		return nil
	}
	cmd.WaitDelay = waitDelay
}

func killGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

// cleanEnv is the inherited environment without Chimera's own variables,
// with PWD set to dir, plus extra. The go command takes its working
// directory from PWD when PWD names it, and overlay paths only match when
// that spelling of the path (/tmp, not /private/tmp) is the one go/packages
// reported.
func cleanEnv(dir string, extra []string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "CHIMERA_") || strings.HasPrefix(kv, "PWD=") {
			continue
		}
		env = append(env, kv)
	}
	if dir != "" {
		env = append(env, "PWD="+dir)
	}
	return append(env, extra...)
}

// limitedBuffer keeps the first maxOutput bytes of a process's output.
type limitedBuffer struct {
	buf       bytes.Buffer
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if room := maxOutput - b.buf.Len(); n > room {
		b.truncated = true
		p = p[:max(room, 0)]
	}
	b.buf.Write(p)
	return n, nil
}

func (b *limitedBuffer) String() string {
	return b.buf.String()
}

// RunPattern is a -test.run pattern matching exactly the named top-level
// tests. Pass it as one argument, -test.run=PATTERN, the way go test does:
// as two, the pattern lands in os.Args where a CLI under test would read it
// as a positional argument.
func RunPattern(tests []string) string {
	quoted := make([]string, len(tests))
	for i, t := range tests {
		quoted[i] = regexp.QuoteMeta(t)
	}
	return "^(" + strings.Join(quoted, "|") + ")$"
}
