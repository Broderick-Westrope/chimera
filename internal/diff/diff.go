// Package diff reads which lines a branch added, from git.
package diff

import (
	"bufio"
	"bytes"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Lines maps absolute file paths, with symlinks resolved, to the line
// numbers added since a ref.
type Lines map[string]map[int]bool

// Contains reports whether the line was added.
func (l Lines) Contains(path string, line int) bool {
	return l[path][line]
}

// Changed returns the Go lines added since the merge base of ref and the
// working tree, the same scope gremlins' --diff uses.
func Changed(dir, ref string) (Lines, error) {
	top, err := git(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	root := strings.TrimSpace(string(top))
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	out, err := git(root, "diff", "--merge-base", ref, "-U0", "--no-color", "--no-ext-diff", "--", "*.go")
	if err != nil {
		return nil, err
	}
	return parse(root, out)
}

func parse(root string, out []byte) (Lines, error) {
	lines := Lines{}
	var file string
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		text := sc.Text()
		switch {
		case strings.HasPrefix(text, "+++ "):
			name := strings.TrimPrefix(text, "+++ ")
			if name == "/dev/null" {
				file = ""
				continue
			}
			file = filepath.Join(root, strings.TrimPrefix(name, "b/"))
		case strings.HasPrefix(text, "@@ ") && file != "":
			start, count, err := addedRange(text)
			if err != nil {
				return nil, err
			}
			if lines[file] == nil {
				lines[file] = map[int]bool{}
			}
			for i := start; i < start+count; i++ {
				lines[file][i] = true
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read git diff: %w", err)
	}
	return lines, nil
}

// addedRange parses the "+start,count" part of a hunk header.
func addedRange(header string) (int, int, error) {
	fields := strings.Fields(header)
	if len(fields) < 3 || !strings.HasPrefix(fields[2], "+") {
		return 0, 0, fmt.Errorf("unexpected hunk header %q", header)
	}
	spec := strings.TrimPrefix(fields[2], "+")
	startText, countText, hasCount := strings.Cut(spec, ",")
	start, err := strconv.Atoi(startText)
	if err != nil {
		return 0, 0, fmt.Errorf("hunk header %q: %w", header, err)
	}
	count := 1
	if hasCount {
		count, err = strconv.Atoi(countText)
		if err != nil {
			return 0, 0, fmt.Errorf("hunk header %q: %w", header, err)
		}
	}
	return start, count, nil
}

func git(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		var stderr string
		if ee, ok := err.(*exec.ExitError); ok {
			stderr = strings.TrimSpace(string(ee.Stderr))
		}
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, stderr)
	}
	return out, nil
}
