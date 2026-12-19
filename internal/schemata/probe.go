package schemata

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Broderick-Westrope/chimera/internal/mutation"
)

// A probe records reach for a site the rewrite can't express, so the
// classic engine can judge its mutants with the tests that reach it
// instead of the whole suite. It is a guard call inserted before the
// statement that holds the site, or before each statement that reads a
// constant the site's mutants change. A read outside any statement, such
// as a package-level variable's initializer, gets a guard in an init
// function, which every test process runs. A probe never changes what the
// code does; it only says which tests run near the site.
type probe struct {
	file *mutation.File
	// offset is where the guard goes, before a statement; -1 for an init
	// function at the end of the file.
	offset int
	ids    []int
}

// probesFor returns the probes of a site, one per statement, for the given
// mutant IDs.
func probesFor(pkg *mutation.Package, s *mutation.Site, ids []int) []probe {
	if len(ids) == 0 {
		return nil
	}
	type target struct {
		file *mutation.File
		pos  token.Pos
	}
	var targets []target
	if changed := changedConsts(pkg, s); changed != nil {
		for _, f := range pkg.Files {
			skip := constValueRanges(f.AST)
			ast.Inspect(f.AST, func(n ast.Node) bool {
				id, ok := n.(*ast.Ident)
				if !ok {
					return true
				}
				obj, ok := pkg.Info.Uses[id].(*types.Const)
				if !ok || !changed[obj] || inRanges(skip, id.Pos()) {
					return true
				}
				targets = append(targets, target{f, id.Pos()})
				return true
			})
		}
	} else {
		targets = append(targets, target{s.File, s.OpPos})
	}

	var out []probe
	seen := map[*mutation.File]map[int]bool{}
	for _, t := range targets {
		offset := -1
		if stmt := innermostListStmt(t.file.AST, t.pos); stmt != nil {
			offset = t.file.Pkg.Fset.Position(stmt.Pos()).Offset
		}
		if seen[t.file] == nil {
			seen[t.file] = map[int]bool{}
		}
		if seen[t.file][offset] {
			continue
		}
		seen[t.file][offset] = true
		out = append(out, probe{file: t.file, offset: offset, ids: ids})
	}
	return out
}

// changedConsts returns the constants a site's mutants change, or nil when
// the site isn't in a constant declaration: the names whose value is the
// expression holding the site (including later names of the block that
// repeat it implicitly), then every constant whose value reads one of
// those, to a fixpoint.
func changedConsts(pkg *mutation.Package, s *mutation.Site) map[*types.Const]bool {
	values := map[*types.Const]ast.Expr{}
	var seed []*types.Const
	for _, f := range pkg.Files {
		ast.Inspect(f.AST, func(n ast.Node) bool {
			d, ok := n.(*ast.GenDecl)
			if !ok || d.Tok != token.CONST {
				return true
			}
			var last []ast.Expr
			for _, spec := range d.Specs {
				vs := spec.(*ast.ValueSpec)
				if len(vs.Values) > 0 {
					last = vs.Values
				}
				for i, name := range vs.Names {
					obj, ok := pkg.Info.Defs[name].(*types.Const)
					if !ok || i >= len(last) {
						continue
					}
					values[obj] = last[i]
					if f == s.File && last[i].Pos() <= s.OpPos && s.OpPos < last[i].End() {
						seed = append(seed, obj)
					}
				}
			}
			return false
		})
	}
	if len(seed) == 0 {
		return nil
	}
	changed := map[*types.Const]bool{}
	for _, obj := range seed {
		changed[obj] = true
	}
	for grew := true; grew; {
		grew = false
		for obj, expr := range values {
			if changed[obj] {
				continue
			}
			ast.Inspect(expr, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					if c, ok := pkg.Info.Uses[id].(*types.Const); ok && changed[c] {
						changed[obj] = true
						grew = true
					}
				}
				return !changed[obj]
			})
		}
	}
	return changed
}

// constValueRanges are the value expressions of every constant declaration
// in f. A read inside one is covered by the reads of the constant it
// declares.
func constValueRanges(f *ast.File) [][2]token.Pos {
	var out [][2]token.Pos
	ast.Inspect(f, func(n ast.Node) bool {
		d, ok := n.(*ast.GenDecl)
		if !ok || d.Tok != token.CONST {
			return true
		}
		for _, spec := range d.Specs {
			for _, v := range spec.(*ast.ValueSpec).Values {
				out = append(out, [2]token.Pos{v.Pos(), v.End()})
			}
		}
		return false
	})
	return out
}

func inRanges(ranges [][2]token.Pos, pos token.Pos) bool {
	for _, r := range ranges {
		if r[0] <= pos && pos < r[1] {
			return true
		}
	}
	return false
}

// innermostListStmt is the smallest statement holding pos that sits in a
// statement list, where a call statement can go before it. It is nil when
// pos is in no function body.
func innermostListStmt(f *ast.File, pos token.Pos) ast.Stmt {
	var best ast.Stmt
	consider := func(list []ast.Stmt) {
		for _, st := range list {
			switch st.(type) {
			case *ast.CaseClause, *ast.CommClause:
				// A clause header takes no statement before it; the
				// switch or select around it is the statement.
				continue
			}
			if st.Pos() <= pos && pos < st.End() && (best == nil || st.End()-st.Pos() < best.End()-best.Pos()) {
				best = st
			}
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil || n.Pos() > pos || pos >= n.End() {
			return n == nil
		}
		switch n := n.(type) {
		case *ast.BlockStmt:
			consider(n.List)
		case *ast.CaseClause:
			consider(n.Body)
		case *ast.CommClause:
			consider(n.Body)
		}
		return true
	})
	return best
}

func probeText(ids []int) string {
	var b strings.Builder
	for _, id := range ids {
		fmt.Fprintf(&b, "%sHit1(%d); ", Prefix, id)
	}
	return b.String()
}

func initText(ids []int) string {
	return "\nfunc init() { " + probeText(ids) + "}\n"
}

// runnableIDs are a site's mutant IDs other than not-viable ones.
func runnableIDs(s *mutation.Site) []int {
	var ids []int
	for _, m := range s.Mutants {
		if m.Status != mutation.NotViable {
			ids = append(ids, m.ID)
		}
	}
	return ids
}

// ClassicOverlay is the overlay that builds a package with one mutant
// applied the classic way, plus probes so a test run reports through
// CHIMERA_REACHED whether it reached the mutant. It returns false, with
// just the mutated file, when no probe could go in.
func ClassicOverlay(pkg *mutation.Package, m *mutation.Mutant, maxID int) (map[string][]byte, bool) {
	site := m.Site.File
	plain := map[string][]byte{site.Path: m.MutatedSource()}
	runtimePath := filepath.Join(pkg.Dir, RuntimeFileName)
	if _, err := os.Stat(runtimePath); err == nil {
		return plain, false
	}
	byFile := map[*mutation.File][]probe{}
	for _, p := range probesFor(pkg, m.Site, []int{m.ID}) {
		// As in the rewrite: a file that uses the prefix gets none.
		if bytes.Contains(p.file.Src, []byte(Prefix)) {
			continue
		}
		byFile[p.file] = append(byFile[p.file], p)
	}
	if len(byFile) == 0 {
		return plain, false
	}
	out := map[string][]byte{}
	for f, probes := range byFile {
		var edits []mutation.Edit
		pad := ""
		if f == site {
			edits, pad = m.ClassicEdits()
		}
		out[f.Path] = withProbes(f.Src, edits, pad, probes)
	}
	if _, ok := out[site.Path]; !ok {
		out[site.Path] = m.MutatedSource()
	}
	out[runtimePath] = runtimeSource(pkg.Name, maxID, false)
	return out, true
}

// withProbes applies a mutant's edits, padded as MutatedSource pads them,
// and inserts the probes.
func withProbes(src []byte, edits []mutation.Edit, pad string, probes []probe) []byte {
	type change struct {
		start, end int
		text       string
	}
	var changes []change
	var inits []int
	for _, e := range edits {
		changes = append(changes, change{e.Start, e.End, pad + e.Text + pad})
	}
	for _, p := range probes {
		if p.offset < 0 {
			inits = append(inits, p.ids...)
			continue
		}
		// A regrouped mutant replaces a whole expression, which may hold
		// a function literal's statements; its probes there go with it.
		if slices.ContainsFunc(edits, func(e mutation.Edit) bool { return e.Start < p.offset && p.offset < e.End }) {
			continue
		}
		changes = append(changes, change{p.offset, p.offset, probeText(p.ids)})
	}
	slices.SortStableFunc(changes, func(a, b change) int {
		if a.start != b.start {
			return a.start - b.start
		}
		// An insertion goes before an edit that starts where it does.
		return (b.start - b.end) - (a.start - a.end)
	})
	var out []byte
	pos := 0
	for _, c := range changes {
		out = append(out, src[pos:c.start]...)
		out = append(out, c.text...)
		pos = c.end
	}
	out = append(out, src[pos:]...)
	if len(inits) > 0 {
		out = append(out, initText(inits)...)
	}
	return out
}
