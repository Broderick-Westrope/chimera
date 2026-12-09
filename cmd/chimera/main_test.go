package main

import (
	"os"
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
