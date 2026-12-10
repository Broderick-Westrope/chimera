package diff

import (
	"bytes"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
)

// Change is a file the working tree changed since the merge base.
type Change struct {
	// Path is relative to the git toplevel, with forward slashes.
	Path string
	// Added is true for a file the merge base doesn't have, including
	// files git doesn't track yet.
	Added bool
}

// Branch is the working tree compared with its merge base with a ref.
type Branch struct {
	// Root is the git toplevel, with symlinks resolved.
	Root string
	// Base is the merge base commit.
	Base    string
	Changes []Change
}

// Compare lists every file changed since the merge base of ref and HEAD,
// in the working tree, with untracked files counted as added. A rename
// is the old path deleted and the new one added.
func Compare(dir, ref string) (*Branch, error) {
	top, err := git(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	b := &Branch{Root: strings.TrimSpace(string(top))}
	resolved, err := filepath.EvalSymlinks(b.Root)
	if err == nil {
		b.Root = resolved
	}
	base, err := git(b.Root, "merge-base", ref, "HEAD")
	if err != nil {
		return nil, err
	}
	b.Base = strings.TrimSpace(string(base))
	out, err := git(b.Root, "diff", "--merge-base", ref, "--name-status", "--no-renames", "-z", "--no-ext-diff")
	if err != nil {
		return nil, err
	}
	fields := splitNUL(out)
	for i := 0; i+1 < len(fields); i += 2 {
		b.Changes = append(b.Changes, Change{Path: fields[i+1], Added: fields[i] == "A"})
	}
	untracked, err := git(b.Root, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	for _, path := range splitNUL(untracked) {
		b.Changes = append(b.Changes, Change{Path: path, Added: true})
	}
	return b, nil
}

// Files lists the working tree's files a normal build would see: tracked
// files that still exist and untracked files git doesn't ignore, relative
// to the toplevel.
func (b *Branch) Files() ([]string, error) {
	out, err := git(b.Root, "ls-files", "--cached", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	seen := map[string]struct{}{}
	var files []string
	for _, path := range splitNUL(out) {
		if _, ok := seen[path]; !ok {
			seen[path] = struct{}{}
			files = append(files, path)
		}
	}
	return files, nil
}

// BaseFile is a file as the merge base has it.
type BaseFile struct {
	Data []byte
	Mode fs.FileMode
}

// BaseFile reads a file at the merge base. A symlink's Data is its target.
func (b *Branch) BaseFile(path string) (BaseFile, error) {
	out, err := git(b.Root, "ls-tree", "-z", b.Base, "--", path)
	if err != nil {
		return BaseFile{}, err
	}
	meta, _, ok := strings.Cut(string(bytes.TrimRight(out, "\x00")), "\t")
	parts := strings.Fields(meta)
	if !ok || len(parts) != 3 || parts[1] != "blob" {
		return BaseFile{}, fmt.Errorf("%s is not a file at %s", path, b.Base)
	}
	data, err := git(b.Root, "cat-file", "blob", parts[2])
	if err != nil {
		return BaseFile{}, err
	}
	mode := fs.FileMode(0o644)
	switch parts[0] {
	case "100755":
		mode = 0o755
	case "120000":
		mode = fs.ModeSymlink | 0o777
	}
	return BaseFile{Data: data, Mode: mode}, nil
}

// BaseNames lists the names of the files directly in a directory at the
// merge base, with dir relative to the toplevel.
func (b *Branch) BaseNames(dir string) ([]string, error) {
	prefix := dir + "/"
	if dir == "." {
		prefix = ""
	}
	args := []string{"ls-tree", "-z", "--name-only", b.Base}
	if prefix != "" {
		args = append(args, "--", prefix)
	}
	out, err := git(b.Root, args...)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, path := range splitNUL(out) {
		names = append(names, strings.TrimPrefix(path, prefix))
	}
	return names, nil
}

func splitNUL(out []byte) []string {
	var fields []string
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" {
			fields = append(fields, f)
		}
	}
	return fields
}
