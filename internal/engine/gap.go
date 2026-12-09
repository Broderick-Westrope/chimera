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
		logical := logicalSites(pr)
		for _, s := range pr.sites {
			for _, m := range s.Mutants {
				if m.Status != mutation.Lived {
					continue
				}
				if m.Engine != mutation.EngineSchemata {
					m.Gap = mutation.GapUnknown
					continue
				}
				classify(m, pr.reach[m.ID], pr.facts[m.ID], logical)
				if m.Gap == mutation.GapAssertion && fromSetup(m, pr.setupReach[m.ID], pr.setup[m.ID], logical) {
					m.InfectedBy = nil
					m.Hint = "changed during package setup (init or TestMain), which every test runs; tests may also change it: assert on what it affects, or the code is redundant"
				}
			}
		}
	}
	e.logUncatchableKills()
}

// logicalSites are the && and || the schemata rewrote, whose helpers record
// what the comparison on their left decided.
func logicalSites(pr *pkgRun) map[ast.Node]bool {
	out := map[ast.Node]bool{}
	for _, s := range pr.rewritten() {
		if pr.fallback[s] != "" {
			continue
		}
		for _, m := range s.Mutants {
			if m.Form == "logical" && m.Status != mutation.NotViable {
				out[s.Node] = true
			}
		}
	}
	return out
}

// fromSetup reports whether package setup alone already made the
// difference the gap's hint would credit to tests.
func fromSetup(m *mutation.Mutant, reached bool, setup testFacts, logical map[ast.Node]bool) bool {
	if alwaysInfects(m) {
		return reached
	}
	if m.Operator == mutation.ConditionalsNegation {
		if m.Site.Logical == mutation.LogicalLeft {
			// The comparison helper's own outcomes mean nothing here; only
			// the && or || saw what it decided.
			return setup&(factDecidedTrue|factDecidedFalse) != 0
		}
		return setup&(factTrue|factFalse) != 0
	}
	return setup&factInfected != 0
}

// logUncatchableKills counts KILLED mutants the trace said no test could
// kill: no execution changed the value, and none was undecidable. A count
// above zero means the trace missed executions judging saw, such as tests
// sharing state when run together, so skipping such mutants would be
// unsound.
func (e *engine) logUncatchableKills() {
	var ids []string
	for _, pr := range e.runs {
		logical := logicalSites(pr)
		for _, s := range pr.sites {
			for _, m := range s.Mutants {
				if m.Status != mutation.Killed || m.Engine != mutation.EngineSchemata || !uncatchable(m, pr.reach[m.ID], pr.facts[m.ID], logical) {
					continue
				}
				ids = append(ids, m.StableID)
			}
		}
	}
	slices.Sort(ids)
	fmt.Fprintf(e.log, "chimera: %d killed mutants had no traced execution that could kill them", len(ids))
	if len(ids) > 0 {
		fmt.Fprintf(e.log, ": %s", tests(ids))
	}
	fmt.Fprintln(e.log)
}

// uncatchable reports whether the trace saw nothing that could kill m.
func uncatchable(m *mutation.Mutant, reached []string, facts map[string]testFacts, logical map[ast.Node]bool) bool {
	var all testFacts
	for _, t := range reached {
		all |= facts[t]
	}
	switch {
	case m.Operator == mutation.ConditionalsNegation:
		// A flip always changes the decision unless the right operand of
		// an && or || hid it every time.
		return m.Site.Logical == mutation.LogicalLeft && logical[m.Site.LogicalParent] && all&(factDecidedTrue|factDecidedFalse|factUndecidable) == 0
	case m.Form == "branch", m.Form == "stmt-if":
		return false
	}
	return all&(factInfected|factUndecidable) == 0
}

// classify sets m's gap, hint and infecting tests from the tests that
// reached it and what each one's trace saw.
func classify(m *mutation.Mutant, reached []string, facts map[string]testFacts, logical map[ast.Node]bool) {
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
		classifyNegation(m, reached, seen, logical)
		return

	case m.Operator == mutation.InvertLogical:
		n := m.Site.Node.(*ast.BinaryExpr)
		a, b := "true", "false"
		if n.Op == token.LOR {
			a, b = b, a
		}
		hint := fmt.Sprintf("no test runs this with `%s` %s and `%s` %s: add one, or the code behaves the same there", source(m.Site.File, n.X), a, source(m.Site.File, n.Y), b)
		if infected := with(factInfected); len(infected) > 0 {
			m.Gap = mutation.GapAssertion
			m.InfectedBy = infected
			m.Hint = fmt.Sprintf("%s changed this value and passed: assert on what it affects, or the code is redundant", tests(infected))
			return
		}
		m.Hint = hint
		if !seen(factUndecidable) {
			m.Gap = mutation.GapInput
		}
		return

	case alwaysInfects(m):
		m.Gap = mutation.GapAssertion
		m.InfectedBy = append([]string{}, reached...)
		slices.Sort(m.InfectedBy)
		m.Hint = fmt.Sprintf("%s ran this and passed with `%s` in effect: assert on what it affects, or the code is redundant", tests(m.InfectedBy), m.To)
		return

	case m.Form == "stmt-if":
		// An assignment, or a float ++ or --, written as an if: the guard
		// never sees its operands, so whether the mutant changed anything
		// is unknown.
		return
	}

	if infected := with(factInfected); len(infected) > 0 {
		m.Gap = mutation.GapAssertion
		m.InfectedBy = infected
		m.Hint = fmt.Sprintf("%s changed this value and passed: assert on what it affects, or the code is redundant", tests(infected))
		if m.Operator == mutation.ConditionalsBoundary && m.Site.Logical == mutation.LogicalLeft {
			// The comparison's change only matters when the right operand
			// lets the left decide, which the trace can't see for it.
			m.Hint = fmt.Sprintf("%s changed this value and passed: assert on what it affects, add a case with %s, or the code is redundant", tests(infected), decidingSibling(m.Site))
		}
		return
	}
	if seen(factUndecidable) {
		return
	}
	m.Gap = mutation.GapInput
	m.Hint = "no test runs this " + inputCondition(m) + ": add one, or the code behaves the same there"
}

// classifyNegation gives a negation mutant its gap from which ways its
// condition went where flipping it could change the decision.
func classifyNegation(m *mutation.Mutant, reached []string, seen func(testFacts) bool, logical map[ast.Node]bool) {
	site := m.Site
	cond := source(site.File, site.Node)
	sawTrue, sawFalse, undecidable := seen(factTrue), seen(factFalse), false
	sibling := ""
	switch site.Logical {
	case mutation.LogicalNested:
		return
	case mutation.LogicalLeft:
		if !logical[site.LogicalParent] {
			return
		}
		sawTrue, sawFalse, undecidable = seen(factDecidedTrue), seen(factDecidedFalse), seen(factUndecidable)
		if site.LogicalInverted {
			sawTrue, sawFalse = sawFalse, sawTrue
		}
		sibling = decidingSibling(site)
	}
	if sawTrue && sawFalse {
		m.Gap = mutation.GapAssertion
		m.InfectedBy = append([]string{}, reached...)
		slices.Sort(m.InfectedBy)
		m.Hint = fmt.Sprintf("%s ran this with `%s` both true and false and passed with it flipped: assert on what each way does, or the code is redundant", tests(m.InfectedBy), cond)
		return
	}
	if undecidable {
		return
	}
	m.Gap = mutation.GapInput
	missing := "true or false"
	switch {
	case sawTrue:
		missing = "false"
	case sawFalse:
		missing = "true"
	case sibling != "":
		m.Hint = fmt.Sprintf("no test runs this with %s: add one, or the code behaves the same there", sibling)
		return
	}
	if sibling != "" {
		m.Hint = fmt.Sprintf("no test runs this with `%s` %s and %s: add one, or the code behaves the same there", cond, missing, sibling)
		return
	}
	m.Hint = fmt.Sprintf("no test runs this with `%s` %s: add one, or the code behaves the same there", cond, missing)
}

// alwaysInfects reports whether reaching m's site changes what happens
// next: swapping break and continue, or ++ and -- on an integer.
func alwaysInfects(m *mutation.Mutant) bool {
	switch {
	case m.Form == "branch":
		return true
	case m.Form == "stmt-if" && m.Site.Kind == mutation.KindIncDec:
		return operandClass(m.Site).Integer
	}
	return false
}

// decidingSibling is the right operand of the && or || a site is the left
// operand of, with the value that lets the left decide the result.
func decidingSibling(s *mutation.Site) string {
	p := s.LogicalParent
	want := "true"
	if p.Op == token.LOR {
		want = "false"
	}
	return fmt.Sprintf("`%s` %s", source(s.File, p.Y), want)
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
