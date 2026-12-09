package ratchet

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Broderick-Westrope/chimera/internal/engine"
)

// checkWorkspace refuses a workspace file the copy wouldn't take along:
// one outside the toplevel, or one named by GOWORK, which would make the
// copy's go commands load the working tree's packages.
func (p *plan) checkWorkspace(dir string) error {
	out, err := p.goCmd(dir, "env", "GOWORK")
	if err != nil {
		return err
	}
	work := strings.TrimSpace(string(out))
	if work == "" || work == "off" {
		return nil
	}
	if env := os.Getenv("GOWORK"); env != "" && env != "off" {
		return fmt.Errorf("ratchet: GOWORK names %s, which the base copy's go commands would read instead of its own; unset it or set GOWORK=off", work)
	}
	rel, err := filepath.Rel(p.branch.Root, resolve(work))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("ratchet: the workspace file %s is outside the git toplevel %s, so the base copy can't take it along; set GOWORK=off", work, p.branch.Root)
	}
	p.workspace = []string{filepath.ToSlash(rel), filepath.ToSlash(rel) + ".sum"}
	return nil
}

// checkReplaces refuses a replace directive pointing outside the toplevel,
// which the copy can't take along, so the copy's build would read the
// working tree's or fail.
func (p *plan) checkReplaces() error {
	out, err := p.goCmd(p.moduleDir, "mod", "edit", "-json")
	if err != nil {
		return err
	}
	var mod struct {
		Replace []struct {
			Old struct{ Path string }
			New struct{ Path, Version string }
		}
	}
	if err := json.Unmarshal(out, &mod); err != nil {
		return fmt.Errorf("read go.mod: %w", err)
	}
	for _, r := range mod.Replace {
		if r.New.Version != "" {
			continue
		}
		dir := r.New.Path
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(p.moduleDir, dir)
		}
		rel, err := filepath.Rel(p.branch.Root, resolve(dir))
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("ratchet: go.mod replaces %s with %s, outside the git toplevel %s, so the base copy can't take it along", r.Old.Path, r.New.Path, p.branch.Root)
		}
	}
	return nil
}

// checkCopy makes sure the copy is what the ratchet meant to build: every
// restored path as the merge base has it, unless the restore loop gave it
// back, and every package's non-test code as the working tree has it. A
// copy that silently differs would report nothing WEAKENED and pass.
func (p *plan) checkCopy(root string) error {
	if err := p.checkRestored(root); err != nil {
		return err
	}
	for _, pk := range p.pkgs {
		names := map[string]struct{}{}
		for _, dir := range []string{root, p.branch.Root} {
			entries, err := os.ReadDir(filepath.Join(dir, filepath.FromSlash(pk.dir)))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("list %s: %w", pk.dir, err)
			}
			for _, e := range entries {
				if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") && !strings.HasSuffix(e.Name(), "_test.go") {
					names[e.Name()] = struct{}{}
				}
			}
		}
		for name := range names {
			rel := path.Join(pk.dir, name)
			got, inCopy, err := readEntry(filepath.Join(root, filepath.FromSlash(rel)))
			if err != nil {
				return err
			}
			want, inTree, err := readEntry(filepath.Join(p.branch.Root, filepath.FromSlash(rel)))
			if err != nil {
				return err
			}
			if inCopy != inTree || !bytes.Equal(got, want) {
				return fmt.Errorf("ratchet: the base copy's %s differs from the working tree's", rel)
			}
		}
	}
	return nil
}

// checkTests makes sure the base run listed every test the compared base
// test files declare, less those it left out for failing.
func (p *plan) checkTests(root, tags string, base *engine.Report) error {
	ctxt := build.Default
	ctxt.BuildTags = strings.FieldsFunc(tags, func(r rune) bool { return r == ',' || r == ' ' })
	for _, pk := range p.pkgs {
		listed, ok := base.Tests[pk.importPath]
		if !ok {
			continue
		}
		for _, c := range p.restore {
			if c.Added || p.givenBack(c.Path) || path.Dir(c.Path) != pk.dir || !strings.HasSuffix(c.Path, "_test.go") {
				continue
			}
			dir := filepath.Join(root, filepath.FromSlash(pk.dir))
			match, err := ctxt.MatchFile(dir, path.Base(c.Path))
			if err != nil {
				return fmt.Errorf("read the build constraints of %s: %w", c.Path, err)
			}
			if !match {
				continue
			}
			declared, err := declaredTests(filepath.Join(root, filepath.FromSlash(c.Path)))
			if err != nil {
				return err
			}
			for _, test := range declared {
				if !slices.Contains(listed, test) && !slices.Contains(base.LeftOut[pk.importPath], test) {
					return fmt.Errorf("ratchet: the base's %s declares %s, but the base run's test binary doesn't list it", c.Path, test)
				}
			}
		}
	}
	return nil
}

// changedTests are, by import path, the tests the base run judges each
// package with: those its modified, deleted or renamed base test files
// declare, less files given back. A package is left out, so every test of it
// counts as changed, when its testdata changed or a changed test file, in
// its base or branch version, declares TestMain, init or anything but tests,
// since those can change what an unchanged test does.
func (p *plan) changedTests() (map[string][]string, error) {
	out := map[string][]string{}
	for _, pk := range p.pkgs {
		tests := []string{}
		every := false
		for _, c := range p.restore {
			dir, testdata, ok := owner(c.Path)
			if !ok || dir != pk.dir {
				continue
			}
			if testdata {
				every = true
				break
			}
			if !c.Added {
				base, err := p.branch.BaseFile(c.Path)
				if err != nil {
					return nil, err
				}
				names, onlyTests := testDecls(c.Path, base.Data)
				if !onlyTests {
					every = true
					break
				}
				if !p.givenBack(c.Path) {
					tests = append(tests, names...)
				}
			}
			branch, exists, err := readEntry(filepath.Join(p.branch.Root, filepath.FromSlash(c.Path)))
			if err != nil {
				return nil, err
			}
			if exists {
				if _, onlyTests := testDecls(c.Path, branch); !onlyTests {
					every = true
					break
				}
			}
		}
		if !every {
			out[pk.importPath] = tests
		}
	}
	return out, nil
}

// changedFileTests are, by import path, the tests and examples the
// modified, deleted or renamed base test files of each compared package
// declare.
func (p *plan) changedFileTests() (map[string]map[string]struct{}, error) {
	out := map[string]map[string]struct{}{}
	for _, pk := range p.pkgs {
		names := map[string]struct{}{}
		for _, c := range p.restore {
			if c.Added || path.Dir(c.Path) != pk.dir || !strings.HasSuffix(c.Path, "_test.go") {
				continue
			}
			base, err := p.branch.BaseFile(c.Path)
			if err != nil {
				return nil, err
			}
			declared, _ := testDecls(c.Path, base.Data)
			for _, name := range declared {
				names[name] = struct{}{}
			}
		}
		out[pk.importPath] = names
	}
	return out, nil
}

// testDecls are the Test, Fuzz and Example functions a test file declares,
// and whether it declares nothing else but imports and benchmarks. A file
// that doesn't parse, such as a symlink's target, declares something else.
func testDecls(name string, src []byte) ([]string, bool) {
	f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, false
	}
	var names []string
	onlyTests := true
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			if d.Tok != token.IMPORT {
				onlyTests = false
			}
		case *ast.FuncDecl:
			kind := testKind(d.Name.Name)
			switch {
			case d.Recv != nil || kind == "" || d.Name.Name == "TestMain":
				onlyTests = false
			case kind != "Benchmark":
				names = append(names, d.Name.Name)
			}
		}
	}
	return names, onlyTests
}

// testKind is the go test prefix a function name has (Test, Fuzz, Example
// or Benchmark, followed by something other than a lower-case letter), or ""
// for a function go test doesn't run.
func testKind(name string) string {
	for _, prefix := range []string{"Test", "Fuzz", "Example", "Benchmark"} {
		rest, ok := strings.CutPrefix(name, prefix)
		if !ok {
			continue
		}
		r, _ := utf8.DecodeRuneInString(rest)
		if rest == "" || !unicode.IsLower(r) {
			return prefix
		}
	}
	return ""
}

// declaredTests are the tests and fuzz targets a test file declares.
// Examples are left out, since only those with output comments run.
func declaredTests(file string) ([]string, error) {
	return testNames(file, nil, false)
}

// testNames are the tests and fuzz targets a test file declares, and with
// examples its examples too. src is the file's content, or nil to read it.
func testNames(file string, src []byte, examples bool) ([]string, error) {
	var content any
	if src != nil {
		content = src
	}
	f, err := parser.ParseFile(token.NewFileSet(), file, content, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", file, err)
	}
	var names []string
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name == "TestMain" {
			continue
		}
		kind := testKind(fn.Name.Name)
		if kind == "Test" || kind == "Fuzz" || (examples && kind == "Example") {
			names = append(names, fn.Name.Name)
		}
	}
	return names, nil
}

// checkRestored makes sure every restored path in the copy at root is as
// the merge base has it, unless the restore loop gave it back.
func (p *plan) checkRestored(root string) error {
	for _, c := range p.restore {
		if p.givenBack(c.Path) {
			continue
		}
		inBase, err := copyPath(root, c.Path)
		if err != nil {
			return err
		}
		got, exists, err := readEntry(inBase)
		if err != nil {
			return err
		}
		if c.Added {
			if exists {
				return fmt.Errorf("ratchet: the base copy has %s, which the merge base doesn't", c.Path)
			}
			continue
		}
		want, err := p.branch.BaseFile(c.Path)
		if err != nil {
			return err
		}
		if !exists || !bytes.Equal(got, want.Data) {
			return fmt.Errorf("ratchet: the base copy's %s differs from the merge base's", c.Path)
		}
	}
	return nil
}
