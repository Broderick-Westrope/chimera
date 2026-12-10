package mutation

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/packages"
)

// Program is every package a run mutates, loaded with one file set.
type Program struct {
	ModuleDir string
	Fset      *token.FileSet
	Packages  []*Package
	// extra holds the standard library packages the schemata runtime
	// imports, for type-checking a package that doesn't import them itself.
	extra map[string]*types.Package
}

// RuntimeImports are the packages the schemata runtime file imports.
var RuntimeImports = []string{"os", "strconv", "sync/atomic"}

// LoadConfig says what to load.
type LoadConfig struct {
	Dir      string
	Patterns []string
	Tags     string
	// Env is added to the environment of the go commands Load starts.
	Env []string
}

const loadMode = packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles |
	packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo |
	packages.NeedImports | packages.NeedModule

// Load parses and type-checks the packages matching the patterns.
func Load(cfg LoadConfig) (*Program, error) {
	fset := token.NewFileSet()
	pcfg := &packages.Config{
		Mode: loadMode,
		Dir:  cfg.Dir,
		Fset: fset,
		Env:  append(os.Environ(), cfg.Env...),
	}
	if cfg.Tags != "" {
		pcfg.BuildFlags = []string{"-tags", cfg.Tags}
	}
	loaded, err := packages.Load(pcfg, cfg.Patterns...)
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", strings.Join(cfg.Patterns, " "), err)
	}
	var loadErrs []error
	for _, p := range loaded {
		for _, e := range p.Errors {
			loadErrs = append(loadErrs, fmt.Errorf("%s: %s", p.PkgPath, e))
		}
	}
	if len(loadErrs) > 0 {
		return nil, fmt.Errorf("load packages: %w", errors.Join(loadErrs...))
	}

	prog := &Program{Fset: fset, extra: map[string]*types.Package{}}
	for _, p := range loaded {
		if p.Module != nil && prog.ModuleDir == "" {
			prog.ModuleDir = p.Module.Dir
		}
	}
	if prog.ModuleDir == "" {
		return nil, errors.New("the packages are not in a Go module")
	}
	for _, p := range loaded {
		if p.Module == nil || p.Module.Dir != prog.ModuleDir {
			return nil, fmt.Errorf("package %s is outside the module at %s; run Chimera on one module at a time", p.PkgPath, prog.ModuleDir)
		}
		prog.Packages = append(prog.Packages, newPackage(p, prog))
	}

	pcfg.Mode = packages.NeedName | packages.NeedTypes
	std, err := packages.Load(pcfg, RuntimeImports...)
	if err != nil {
		return nil, fmt.Errorf("load the runtime's imports: %w", err)
	}
	for _, p := range std {
		prog.extra[p.PkgPath] = p.Types
	}
	return prog, nil
}

func newPackage(p *packages.Package, prog *Program) *Package {
	pkg := &Package{
		Path:  p.PkgPath,
		Name:  p.Name,
		Fset:  prog.Fset,
		Types: p.Types,
		Info:  p.TypesInfo,
	}
	// CompiledGoFiles of a cgo package live in the build cache, so the
	// package's directory comes from GoFiles.
	if len(p.GoFiles) > 0 {
		pkg.Dir = filepath.Dir(p.GoFiles[0])
	}
	for i, syntax := range p.Syntax {
		path := p.CompiledGoFiles[i]
		pkg.SyntaxPaths = append(pkg.SyntaxPaths, path)
		if !mutable(path, syntax) {
			continue
		}
		src, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(prog.ModuleDir, path)
		if err != nil {
			rel = path
		}
		pkg.Files = append(pkg.Files, &File{Path: path, Rel: filepath.ToSlash(rel), Src: src, AST: syntax, Pkg: pkg})
	}
	return pkg
}

// mutable rules out files Chimera must not rewrite: tests, generated code,
// cgo, and anything the go command produced in its cache.
func mutable(path string, f *ast.File) bool {
	if strings.HasSuffix(path, "_test.go") || ast.IsGenerated(f) {
		return false
	}
	if !strings.HasSuffix(path, ".go") {
		return false
	}
	for _, imp := range f.Imports {
		if imp.Path.Value == `"C"` {
			return false
		}
	}
	return true
}

// Importer resolves a package's imports for re-type-checking its rewritten
// files: its own imports first, then the runtime's.
func (p *Program) Importer(pkg *Package) types.Importer {
	byPath := map[string]*types.Package{}
	for path, t := range p.extra {
		byPath[path] = t
	}
	for _, t := range pkg.Types.Imports() {
		byPath[t.Path()] = t
	}
	return importerFunc(func(path string) (*types.Package, error) {
		if t, ok := byPath[path]; ok {
			return t, nil
		}
		return nil, fmt.Errorf("package %s is not loaded", path)
	})
}

type importerFunc func(path string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) {
	return f(path)
}
