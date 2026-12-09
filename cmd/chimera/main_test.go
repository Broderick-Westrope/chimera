package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestOneReportOnStdout(t *testing.T) {
	tests := map[string]struct {
		opts    options
		wantErr string
	}{
		"json":         {opts: options{json: "-"}},
		"html":         {opts: options{html: "-"}},
		"mte":          {opts: options{mte: "-", json: "r.json"}},
		"html and mte": {opts: options{html: "-", mte: "-"}, wantErr: "only one of"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := tc.opts.config(nil)
			if tc.wantErr == "" && err != nil {
				t.Fatal(err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("err = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestCopyRootWithoutAUserCacheDir(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	if got := copyRoot(); got != os.TempDir() {
		t.Errorf("copyRoot() = %q, want %q", got, os.TempDir())
	}
}

func TestFailToPassFlags(t *testing.T) {
	tests := map[string]struct {
		args    []string
		wantErr string
	}{
		"with diff":        {args: []string{"--fail-to-pass", "--diff", "main"}},
		"without diff":     {args: []string{"--fail-to-pass"}, wantErr: "--fail-to-pass needs --diff"},
		"with mutant":      {args: []string{"--fail-to-pass", "--diff", "main", "--mutant", "a.go:F:ARITHMETIC_BASE#1"}, wantErr: "--fail-to-pass can't be combined with --mutant"},
		"with the ratchet": {args: []string{"--fail-to-pass", "--ratchet", "--diff", "main"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			var opts options
			if err := newFlags(&opts).Parse(tc.args); err != nil {
				t.Fatal(err)
			}
			_, err := opts.config(nil)
			if tc.wantErr == "" && err != nil {
				t.Fatal(err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("err = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

// TestFailToPassExitCode runs chimera on a fix with and without a test that
// fails on the code before it.
func TestFailToPassExitCode(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the engine and a module copy")
	}
	out, err := exec.Command("go", "env", "GOCACHE", "GOMODCACHE", "GOPATH").Output()
	if err != nil {
		t.Fatal(err)
	}
	env := strings.Split(strings.TrimSpace(string(out)), "\n")
	for i, name := range []string{"GOCACHE", "GOMODCACHE", "GOPATH"} {
		t.Setenv(name, env[i])
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	tests := map[string]struct {
		withTest bool
		// brokenCache puts the copy where it can't be created, so the
		// check errors after the mutation run.
		brokenCache bool
		want        int
	}{
		"fix with its regression test": {withTest: true, want: 0},
		"fix without a test":           {want: 1},
		"check that errors":            {withTest: true, brokenCache: true, want: 2},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			repo := t.TempDir()
			write := func(rel, content string) {
				path := filepath.Join(repo, rel)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			git := func(args ...string) {
				cmd := exec.Command("git", append([]string{"-c", "user.name=chimera", "-c", "user.email=chimera@example.com"}, args...)...)
				cmd.Dir = repo
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
			write("go.mod", "module example.com/exit\n\ngo 1.24\n")
			write("clamp.go", "package clamp\n\n// Clamp limits x to at most 10.\nfunc Clamp(x int) int { return min(x, 11) }\n")
			git("init", "-q", "-b", "main")
			git("add", "-A")
			git("commit", "-q", "-m", "base")
			git("checkout", "-q", "-b", "feat")
			write("clamp.go", "package clamp\n\n// Clamp limits x to at most 10.\nfunc Clamp(x int) int { return min(x, 10) }\n")
			if tc.withTest {
				write("clamp_test.go", "package clamp\n\nimport \"testing\"\n\nfunc TestClamp(t *testing.T) {\n\tif Clamp(20) != 10 {\n\t\tt.Error(\"Clamp(20) != 10\")\n\t}\n}\n")
			}
			git("add", "-A")
			git("commit", "-q", "-m", "fix")
			if tc.brokenCache {
				file := filepath.Join(t.TempDir(), "file")
				if err := os.WriteFile(file, nil, 0o644); err != nil {
					t.Fatal(err)
				}
				t.Setenv("HOME", file)
				t.Setenv("XDG_CACHE_HOME", file)
			}
			stdout := filepath.Join(t.TempDir(), "stdout")
			f, err := os.Create(stdout)
			if err != nil {
				t.Fatal(err)
			}
			saved := os.Stdout
			os.Stdout = f
			got := run([]string{"run", "--fail-to-pass", "--diff", "main", "--quiet", "--no-cache", "--shared-build-cache", "-C", repo})
			os.Stdout = saved
			f.Close()
			if got != tc.want {
				t.Errorf("exit code = %d, want %d", got, tc.want)
			}
			text, err := os.ReadFile(stdout)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(text), "Killed: ") {
				t.Errorf("the report wasn't printed:\n%s", text)
			}
			if tc.brokenCache && !strings.Contains(string(text), "fail-to-pass check failed") {
				t.Errorf("the report doesn't say the check failed:\n%s", text)
			}
		})
	}
}
