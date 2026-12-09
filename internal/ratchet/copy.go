package ratchet

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/Broderick-Westrope/chimera/internal/diff"
)

// copyBase syncs a copy of the toplevel and gives the restored paths their
// base state. It returns the copy's root.
func (p *plan) copyBase(cacheDir string) (string, error) {
	root, err := p.syncCopy(cacheDir)
	if err != nil {
		return "", err
	}
	return root, p.restoreBase(root)
}

// syncCopy makes the copy of the toplevel match the working tree, at a path
// that stays the same across runs so the build cache stays warm. It returns
// the copy's root.
func (p *plan) syncCopy(cacheDir string) (string, error) {
	root := filepath.Join(p.copyDir(cacheDir), "base")
	if err := writeFile(filepath.Join(p.copyDir(cacheDir), "module"), []byte(p.moduleDir), 0o644); err != nil {
		return "", err
	}
	files, err := p.branch.Files()
	if err != nil {
		return "", err
	}
	files = append(files, p.workspace...)
	if err := syncTree(p.branch.Root, root, files); err != nil {
		return "", err
	}
	return root, nil
}

// restoreBase gives the restored paths in the copy at root their merge
// base versions, deleting those the branch added.
func (p *plan) restoreBase(root string) error {
	for _, c := range p.restore {
		dst, err := copyPath(root, c.Path)
		if err != nil {
			return err
		}
		if c.Added {
			if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("remove %s from the base copy: %w", c.Path, err)
			}
			continue
		}
		f, err := p.branch.BaseFile(c.Path)
		if err != nil {
			return err
		}
		if err := writeFile(dst, f.Data, f.Mode); err != nil {
			return err
		}
	}
	return nil
}

// maxRestoreRounds bounds how often files are given their branch versions
// back, each time followed by another build.
const maxRestoreRounds = 5

var compileError = regexp.MustCompile(`(?m)^(\S[^:\n]*\.go):\d+:\d+: `)

// compileBase builds each package's tests in the copy, and gives restored
// files the build names their branch versions back until it compiles. It
// returns the package directories that compile; summary lists the rest.
func (p *plan) compileBase(ctx context.Context, root, tags string) (map[string]struct{}, error) {
	restored := map[string]struct{}{}
	for _, c := range p.restore {
		restored[c.Path] = struct{}{}
	}
	p.returned = map[string]struct{}{}
	compiled := map[string]struct{}{}
	for _, pk := range p.pkgs {
		dir := filepath.Join(root, filepath.FromSlash(pk.dir))
		for round := range maxRestoreRounds + 1 {
			// -e reports every error rather than the first ten, so one
			// round finds every file that doesn't compile.
			args := []string{"test", "-c", "-o", os.DevNull, "-vet=off", "-gcflags=-e"}
			if tags != "" {
				args = append(args, "-tags", tags)
			}
			cmd := exec.CommandContext(ctx, "go", append(args, ".")...)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), p.goEnv...)
			out, err := cmd.CombinedOutput()
			if err == nil {
				compiled[pk.dir] = struct{}{}
				break
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// The branch's non-test code compiles in the working tree, so
			// only test files can fail against it; anything else means the
			// copy itself is broken, which would compare nothing.
			matches := compileError.FindAllStringSubmatch(string(out), -1)
			if len(matches) == 0 {
				return nil, fmt.Errorf("ratchet: building the base's tests of %s failed without naming a file, so the copy is broken:\n%s", pk.importPath, out)
			}
			var named []string
			for _, m := range matches {
				rel, err := filepath.Rel(root, filepath.Join(dir, m[1]))
				rel = filepath.ToSlash(rel)
				if err != nil || rel == ".." || strings.HasPrefix(rel, "../") || !strings.HasSuffix(rel, "_test.go") {
					return nil, fmt.Errorf("ratchet: building the base's tests of %s failed in %s, which the ratchet doesn't change, so the copy is broken:\n%s", pk.importPath, m[1], out)
				}
				_, isRestored := restored[rel]
				if isRestored && !p.givenBack(rel) && !slices.Contains(named, rel) {
					named = append(named, rel)
				}
			}
			if len(named) == 0 || round == maxRestoreRounds {
				break
			}
			// A given-back file may need helpers the branch moved into
			// test files it added, so those come back with it.
			for _, c := range p.restore {
				if c.Added && !p.givenBack(c.Path) && strings.HasSuffix(c.Path, "_test.go") && slices.ContainsFunc(named, func(rel string) bool { return path.Dir(rel) == path.Dir(c.Path) }) {
					named = append(named, c.Path)
				}
			}
			for _, rel := range named {
				if err := p.giveBack(root, rel); err != nil {
					return nil, err
				}
			}
		}
	}
	return compiled, nil
}

// givenBack reports whether the restore loop gave the path its branch
// version back.
func (p *plan) givenBack(rel string) bool {
	_, ok := p.returned[rel]
	return ok
}

// added reports whether the branch added the restored path.
func (p *plan) added(rel string) bool {
	return slices.ContainsFunc(p.restore, func(c diff.Change) bool { return c.Path == rel && c.Added })
}

// giveBack puts the branch's version of a restored file in the copy, or
// deletes it when the branch has none.
func (p *plan) giveBack(root, rel string) error {
	p.returned[rel] = struct{}{}
	dst, err := copyPath(root, rel)
	if err != nil {
		return err
	}
	copied, err := copyEntry(filepath.Join(p.branch.Root, filepath.FromSlash(rel)), dst)
	if err != nil || copied {
		return err
	}
	if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove %s from the base copy: %w", rel, err)
	}
	return nil
}

// copyPath is rel's path in the copy at root. It refuses a path that leaves
// the copy or that has a symlink among the directories on the way to it,
// since writing there could follow the symlink out of the copy.
func copyPath(root, rel string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(rel))
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("ratchet: %s is outside the base copy", rel)
	}
	dir := root
	parts := strings.Split(clean, string(filepath.Separator))
	for i, part := range parts[:len(parts)-1] {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("read %s: %w", dir, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("ratchet: %s is under the symlink %s in the base copy, so writing it could leave the copy", rel, path.Join(parts[:i+1]...))
		}
	}
	return filepath.Join(root, clean), nil
}

// syncTree makes dst hold exactly the files of src listed, leaving files
// that already match alone.
func syncTree(src, dst string, files []string) error {
	keep := map[string]bool{}
	for _, rel := range files {
		to, err := copyPath(dst, rel)
		if err != nil {
			return err
		}
		rel = filepath.FromSlash(rel)
		copied, err := copyEntry(filepath.Join(src, rel), to)
		if err != nil {
			return err
		}
		keep[rel] = copied
	}
	return filepath.WalkDir(dst, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dst, path)
		if err != nil {
			return err
		}
		if !keep[rel] {
			if err := os.Remove(path); err != nil {
				return fmt.Errorf("remove %s from the base copy: %w", rel, err)
			}
		}
		return nil
	})
}

// copyEntry copies a file or symlink, and reports false without copying
// when from is missing or a directory.
func copyEntry(from, to string) (bool, error) {
	info, err := os.Lstat(from)
	if errors.Is(err, os.ErrNotExist) || (err == nil && info.IsDir()) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", from, err)
	}
	data, _, err := readEntry(from)
	if err != nil {
		return false, err
	}
	mode := info.Mode().Perm()
	if info.Mode()&os.ModeSymlink != 0 {
		mode = os.ModeSymlink
	}
	return true, writeFile(to, data, mode)
}

// writeFile writes a file or symlink unless it already holds data.
func writeFile(path string, data []byte, mode os.FileMode) error {
	info, err := os.Lstat(path)
	if err == nil {
		same := info.Mode().Type() == mode.Type()
		if same && mode&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			same = err == nil && target == string(data)
		} else if same && !info.IsDir() && info.Mode().Perm() == mode.Perm() {
			current, err := os.ReadFile(path)
			same = err == nil && bytes.Equal(current, data)
		} else {
			same = false
		}
		if same {
			return nil
		}
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("replace %s: %w", path, err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create the directory of %s: %w", path, err)
	}
	if mode&os.ModeSymlink != 0 {
		if err := os.Symlink(string(data), path); err != nil {
			return fmt.Errorf("create the symlink %s: %w", path, err)
		}
		return nil
	}
	if err := os.WriteFile(path, data, mode.Perm()); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// readEntry reads a file, or a symlink's target, and reports whether it
// exists.
func readEntry(path string) ([]byte, bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		if err != nil {
			return nil, false, fmt.Errorf("read the symlink %s: %w", path, err)
		}
		return []byte(target), true, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", path, err)
	}
	return data, true, nil
}
