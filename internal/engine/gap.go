package engine

import (
	"fmt"
	"go/ast"
	"go/token"
	"slices"
	"strings"

	"github.com/Broderick-Westrope/chimera/internal/mutation"
)

// classifyGaps gives every LIVED mutant the gap that let it live, from what
// the trace saw of it.
func (e *engine) classifyGaps() {
	for _, pr := range e.runs {
		for _, s := range pr.sites {
			for _, m := range s.Mutants {
				if m.Status != mutation.Lived {
					continue
				}
				if m.Engine != mutation.EngineSchemata {
					m.Gap = mutation.GapUnknown
					continue
				}
				classify(m, pr.reach[m.ID], pr.facts[m.ID])
			}
		}
	}
}

// classify sets m's gap, hint and infecting tests from the tests that
// reached it and what each one's trace saw.
func classify(m *mutation.Mutant, reached []string, facts map[string]testFacts) {
	seen := func(f testFacts) bool {
		for _, t := range reached {
			if facts[t]&f != 0 {
				return true
			}
		}
		return false
	}
	with := func(f testFacts) []string {
		var out []string
		for _, t := range reached {
			if facts[t]&f != 0 {
				out = append(out, t)
			}
		}
		slices.Sort(out)
		return out
	}
	m.Gap = mutation.GapUnknown

	switch {
	case m.Operator == mutation.ConditionalsNegation:
		sawTrue, sawFalse := seen(factTrue), seen(factFalse)
		cond := source(m.Site.File, m.Site.Node)
		if sawTrue && sawFalse {
			m.Gap = mutation.GapAssertion
			m.InfectedBy = append([]string{}, reached...)
			slices.Sort(m.InfectedBy)
			m.Hint = fmt.Sprintf("%s ran this with `%s` both true and false and passed with it flipped: assert on what each way does, or the code is redundant", tests(m.InfectedBy), cond)
			return
		}
		if seen(factUndecidable) {
			return
		}
		missing := "true or false"
		if sawTrue {
			missing = "false"
		} else if sawFalse {
			missing = "true"
		}
		m.Gap = mutation.GapInput
		m.Hint = fmt.Sprintf("no test runs this with `%s` %s: add one, or the code behaves the same there", cond, missing)
		return

	case m.Operator == mutation.InvertLogical:
		return

	case m.Form == "branch", m.Form == "stmt-if" && m.Site.Kind == mutation.KindIncDec:
		// Swapping break and continue, or ++ and -- on an integer, always
		// changes what happens next, so reaching the site infects it.
		if m.Form == "stmt-if" && !operandClass(m.Site).Integer {
			return
		}
		m.Gap = mutation.GapAssertion
		m.InfectedBy = append([]string{}, reached...)
		slices.Sort(m.InfectedBy)
		m.Hint = fmt.Sprintf("%s ran this and passed with `%s` in effect: assert on what it affects, or the code is redundant", tests(m.InfectedBy), m.To)
		return

	case m.Form == "stmt-if":
		// An assignment written as an if: the guard never sees its
		// operands, so whether the mutant changed anything is unknown.
		return
	}

	if infected := with(factInfected); len(infected) > 0 {
		m.Gap = mutation.GapAssertion
		m.InfectedBy = infected
		m.Hint = fmt.Sprintf("%s changed this value and passed: assert on what it affects, or the code is redundant", tests(infected))
		return
	}
	if seen(factUndecidable) {
		return
	}
	m.Gap = mutation.GapInput
	m.Hint = "no test runs this " + inputCondition(m) + ": add one, or the code behaves the same there"
}

// inputCondition says, in source terms, what input would make the mutant
// change the value at its site.
func inputCondition(m *mutation.Mutant) string {
	f := m.Site.File
	switch n := m.Site.Node.(type) {
	case *ast.BinaryExpr:
		if m.Operator == mutation.ConditionalsBoundary {
			return fmt.Sprintf("with `%s` equal to `%s`", source(f, n.X), source(f, n.Y))
		}
		if n.Op == token.ADD || n.Op == token.SUB {
			return fmt.Sprintf("with `%s` nonzero", source(f, n.Y))
		}
	case *ast.UnaryExpr:
		return fmt.Sprintf("with `%s` nonzero", source(f, n.X))
	case *ast.AssignStmt:
		if m.Operator == mutation.InvertAssignments && (n.Tok == token.ADD_ASSIGN || n.Tok == token.SUB_ASSIGN) {
			return fmt.Sprintf("with `%s` nonzero", source(f, n.Rhs[0]))
		}
	}
	return fmt.Sprintf("where `%s` and `%s` give different values", source(f, m.Site.Node), mutatedSource(m))
}

// operandClass is the type class of what an inc/dec or assignment changes.
func operandClass(s *mutation.Site) mutation.TypeClass {
	info := s.File.Pkg.Info
	switch n := s.Node.(type) {
	case *ast.IncDecStmt:
		return mutation.Classify(info.TypeOf(n.X))
	case *ast.AssignStmt:
		return mutation.Classify(info.TypeOf(n.Lhs[0]))
	}
	return mutation.TypeClass{}
}

// source is n's text in its file, on one line.
func source(f *mutation.File, n ast.Node) string {
	fset := f.Pkg.Fset
	start, end := fset.Position(n.Pos()).Offset, fset.Position(n.End()).Offset
	if start < 0 || end > len(f.Src) || start > end {
		return ""
	}
	return strings.Join(strings.Fields(string(f.Src[start:end])), " ")
}

// mutatedSource is the site's text with the mutant's operator in place.
func mutatedSource(m *mutation.Mutant) string {
	f := m.Site.File
	fset := f.Pkg.Fset
	start, end := fset.Position(m.Site.Node.Pos()).Offset, fset.Position(m.Site.Node.End()).Offset
	op := fset.Position(m.Site.OpPos).Offset
	from := m.Site.Tok.String()
	if start < 0 || end > len(f.Src) || op < start || op+len(from) > end {
		return source(f, m.Site.Node)
	}
	text := string(f.Src[start:op]) + m.To.String() + string(f.Src[op+len(from):end])
	return strings.Join(strings.Fields(text), " ")
}

// tests names up to five tests, and how many more there are.
func tests(names []string) string {
	const shown = 5
	if len(names) <= shown {
		if len(names) == 1 {
			return names[0]
		}
		return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:shown], ", "), len(names)-shown)
}
