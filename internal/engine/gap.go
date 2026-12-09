package engine

import (
	"fmt"
	"go/ast"
	"go/token"
	"slices"
	"strings"

	"golang.org/x/tools/go/ast/astutil"

	"github.com/Broderick-Westrope/chimera/internal/mutation"
	"github.com/Broderick-Westrope/chimera/internal/schemata"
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
					m.Hint = "the classic engine judged it, which traces nothing to explain it"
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
	site := m.Site

	switch {
	case m.Operator == mutation.ConditionalsNegation:
		classifyNegation(m, reached, seen, with, logical)
		return

	case m.Operator == mutation.InvertLogical:
		n := site.Node.(*ast.BinaryExpr)
		a, b := "true", "false"
		if n.Op == token.LOR {
			a, b = b, a
		}
		missing := fmt.Sprintf("`%s` %s and `%s` %s", source(site.File, n.X), a, source(site.File, n.Y), b)
		if infected := with(factInfected); len(infected) > 0 {
			setAssertion(m, infected, decidingSiblings(site))
			return
		}
		if !seen(factUndecidable) {
			m.Gap = mutation.GapInput
			m.Hint = fmt.Sprintf("no test runs this with %s: add one, or the code behaves the same there", missing)
			return
		}
		if schemata.HasSideEffects(site.File.Pkg.Info, n.Y) {
			m.Hint = fmt.Sprintf("the mutant skips `%s`, whose side effects the trace can't see: assert on them, or add a case with %s", source(site.File, n.Y), missing)
			return
		}
		m.Hint = fmt.Sprintf("where `%s` short-circuited %s the trace can't tell whether %s differs, and no other run changed the value: add a case with %s, or the code behaves the same there", source(site.File, n.X), n.Op, m.To, missing)
		return

	case alwaysInfects(m):
		m.Gap = mutation.GapAssertion
		m.InfectedBy = append([]string{}, reached...)
		slices.Sort(m.InfectedBy)
		m.Hint = fmt.Sprintf("%s ran this and passed with `%s` in effect: assert on what it affects, or the code is redundant", tests(m.InfectedBy), m.To)
		return

	case m.Form == "stmt-if":
		m.Hint = "the guard can't see into this statement's operands, so the trace can't tell whether the mutant changed anything"
		return
	}

	if infected := with(factInfected); len(infected) > 0 {
		siblings := ""
		if m.Operator == mutation.ConditionalsBoundary {
			siblings = decidingSiblings(site)
		}
		setAssertion(m, infected, siblings)
		return
	}
	if seen(factUndecidable) {
		m.Hint = "the trace can't compare float zeros' signs or NaNs, and no other run changed the value: add a case " + inputCondition(m) + ", or the code behaves the same there"
		return
	}
	m.Gap = mutation.GapInput
	m.Hint = "no test runs this " + inputCondition(m) + ": add one, or the code behaves the same there"
}

// setAssertion gives m the assertion gap from the tests that changed its
// value. siblings, when set, are the operands of enclosing && and || that
// must let the change through.
func setAssertion(m *mutation.Mutant, infected []string, siblings string) {
	m.Gap = mutation.GapAssertion
	m.InfectedBy = infected
	if siblings != "" {
		m.Hint = fmt.Sprintf("%s changed this value and passed: assert on what it affects, add a case with %s, or the code is redundant", tests(infected), siblings)
		return
	}
	m.Hint = fmt.Sprintf("%s changed this value and passed: assert on what it affects, or the code is redundant", tests(infected))
}

// classifyNegation gives a negation mutant its gap from which ways its
// condition went where flipping it could change the decision.
func classifyNegation(m *mutation.Mutant, reached []string, seen func(testFacts) bool, with func(testFacts) []string, logical map[ast.Node]bool) {
	site := m.Site
	cond := source(site.File, site.Node)
	trueFact := factTrue
	falseFact := factFalse
	undecidable := false
	sibling := ""
	switch site.Logical {
	case mutation.LogicalNested:
		m.Hint = "it is nested inside another && or ||, so the trace can't tell when flipping it decides the result"
		return
	case mutation.LogicalLeft:
		if !logical[site.LogicalParent] {
			m.Hint = fmt.Sprintf("the %s it is an operand of isn't rewritten, so the trace can't tell when flipping it decides the result", site.LogicalParent.Op)
			return
		}
		trueFact = factDecidedTrue
		falseFact = factDecidedFalse
		if site.LogicalInverted {
			trueFact, falseFact = falseFact, trueFact
		}
		undecidable = seen(factUndecidable)
		sibling = decidingSiblings(site)
	}
	sawTrue, sawFalse := seen(trueFact), seen(falseFact)
	if sawTrue && sawFalse {
		m.Gap = mutation.GapAssertion
		m.InfectedBy = append([]string{}, reached...)
		slices.Sort(m.InfectedBy)
		m.Hint = fmt.Sprintf("%s ran this with `%s` both true and false and passed with it flipped: assert on what each way does, or the code is redundant", tests(m.InfectedBy), cond)
		return
	}
	want := sibling
	switch {
	case sawTrue:
		want = fmt.Sprintf("`%s` false", cond)
	case sawFalse:
		want = fmt.Sprintf("`%s` true", cond)
	case sibling == "":
		want = fmt.Sprintf("`%s` true or false", cond)
	}
	if (sawTrue || sawFalse) && sibling != "" {
		want += " and " + sibling
	}
	if undecidable {
		m.Hint = fmt.Sprintf("where `%s` let %s skip `%s`, or an operand was NaN, the trace can't tell whether flipping it decides the result: add a case with %s", cond, site.LogicalParent.Op, source(site.File, site.LogicalParent.Y), want)
		return
	}
	m.Gap = mutation.GapInput
	if sawTrue {
		m.InfectedBy = with(trueFact)
	} else if sawFalse {
		m.InfectedBy = with(falseFact)
	}
	m.Hint = fmt.Sprintf("no test runs this with %s: add one, or the code behaves the same there", want)
}

// decidingSiblings are the operands of the && and || enclosing a site that
// must let a change to it through to the result, with the value each needs:
// the right operand of each one the site is on the left of. It is "" when
// there are none.
func decidingSiblings(s *mutation.Site) string {
	path, _ := astutil.PathEnclosingInterval(s.File.AST, s.Node.Pos(), s.Node.End())
	i := slices.Index(path, s.Node)
	if i < 0 {
		return ""
	}
	var siblings []string
	child := path[i]
walk:
	for _, n := range path[i+1:] {
		switch p := n.(type) {
		case *ast.ParenExpr:
		case *ast.UnaryExpr:
			if p.Op != token.NOT {
				break walk
			}
		case *ast.BinaryExpr:
			if p.Op != token.LAND && p.Op != token.LOR {
				break walk
			}
			if p.X == child {
				want := "true"
				if p.Op == token.LOR {
					want = "false"
				}
				siblings = append(siblings, fmt.Sprintf("`%s` %s", source(s.File, p.Y), want))
			}
		default:
			break walk
		}
		child = n
	}
	return strings.Join(siblings, " and ")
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

// inputCondition says, in source terms, what input would make the mutant
// change the value at its site.
func inputCondition(m *mutation.Mutant) string {
	f := m.Site.File
	// Adding and subtracting differ for most nonzero operands, but floats
	// round and integers overflow, so nonzero is only an example.
	var nonzero ast.Expr
	switch n := m.Site.Node.(type) {
	case *ast.BinaryExpr:
		if m.Operator == mutation.ConditionalsBoundary {
			return fmt.Sprintf("with `%s` equal to `%s`", source(f, n.X), source(f, n.Y))
		}
		if n.Op == token.ADD || n.Op == token.SUB {
			nonzero = n.Y
		}
	case *ast.UnaryExpr:
		nonzero = n.X
	case *ast.AssignStmt:
		if m.Operator == mutation.InvertAssignments && (n.Tok == token.ADD_ASSIGN || n.Tok == token.SUB_ASSIGN) {
			nonzero = n.Rhs[0]
		}
	}
	differ := fmt.Sprintf("where `%s` and `%s` give different values", source(f, m.Site.Node), mutatedSource(m))
	if nonzero != nil {
		differ += fmt.Sprintf(", such as `%s` nonzero", source(f, nonzero))
	}
	return differ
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
