package mutation_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"testing"

	"github.com/Broderick-Westrope/chimera/internal/mutation"
)

// TestGoOperatorsClassicFormsCompile type-checks every Go operator mutant
// of the fixture as the classic engine builds it. Go rejects unused
// variables and imports, so a form that dropped a reference fails here.
func TestGoOperatorsClassicFormsCompile(t *testing.T) {
	dir, err := filepath.Abs("../../testdata/fixture")
	if err != nil {
		t.Fatal(err)
	}
	prog, err := mutation.Load(mutation.LoadConfig{Dir: dir, Patterns: []string{"./..."}})
	if err != nil {
		t.Fatal(err)
	}
	enabled := map[mutation.Operator]bool{}
	for _, op := range mutation.GoOperators() {
		enabled[op] = true
	}
	checked := map[mutation.Operator]int{}
	for _, s := range mutation.Find(prog, mutation.FindConfig{Operators: enabled}) {
		for _, m := range s.Mutants {
			if m.Status == mutation.NotViable {
				t.Errorf("%s is not viable: %s", m.StableID, m.Reason)
				continue
			}
			if err := typeCheck(prog, s.File, m.MutatedSource()); err != nil {
				t.Errorf("%s:\n%s\n%v", m.StableID, m.Mutated(), err)
			}
			checked[m.Operator]++
		}
	}
	for _, op := range mutation.GoOperators() {
		if checked[op] == 0 {
			t.Errorf("the fixture has no %s mutants", op)
		}
	}
}

func typeCheck(prog *mutation.Program, file *mutation.File, src []byte) error {
	fset := token.NewFileSet()
	var files []*ast.File
	for _, path := range file.Pkg.SyntaxPaths {
		text := src
		if path != file.Path {
			var err error
			text, err = os.ReadFile(path)
			if err != nil {
				return err
			}
		}
		f, err := parser.ParseFile(fset, path, text, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		files = append(files, f)
	}
	var first error
	conf := types.Config{
		Importer: prog.Importer(file.Pkg),
		Error: func(err error) {
			if first == nil {
				first = err
			}
		},
	}
	_, _ = conf.Check(file.Pkg.Path, fset, files, nil)
	return first
}
