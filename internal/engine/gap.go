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

// Hints end by allowing that the mutant may be equivalent to the original.
const (
	addOne      = ": add one, or the code behaves the same there"
	behavesSame = ", or the code behaves the same there"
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
					m.Hint = "the classic engine judged it, whose probes record reach but nothing that explains a survivor"
					continue
				}
				classify(m, pr.reach[m.ID], pr.facts[m.ID], logical)
				if m.Gap == mutation.GapPropagation && fromSetup(m, pr.setupReach[m.ID], pr.setup[m.ID]) {
					m.InfectedBy = nil
					m.Hint = "changed during package setup (init or TestMain), which every test runs; tests may also change it" + unseen(2)
				}
			}
		}
	}
	e.logUncatchableKills()
}

// logicalSites are the && and || the schemata rewrote, whose helpers record
// what the comparison on their left decided.
func logicalSites(pr *pkgRun) map[ast.Node]struct{} {
	out := map[ast.Node]struct{}{}
	for _, s := range pr.rewritten() {
		if pr.fallback[s] != "" {
			continue
		}
		for _, m := range s.Mutants {
			if m.Form == "logical" && m.Status != mutation.NotViable {
				out[s.Node] = struct{}{}
			}
		}
	}
	return out
}

// fromSetup reports whether package setup alone already made the
// difference the gap's hint would credit to tests.
func fromSetup(m *mutation.Mutant, reached bool, setup testFacts) bool {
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
		fmt.Fprintf(e.log, ": %s", names(ids))
	}
	fmt.Fprintln(e.log)
}

// uncatchable reports whether the trace saw nothing that could kill m.
func uncatchable(m *mutation.Mutant, reached []string, facts map[string]testFacts, logical map[ast.Node]struct{}) bool {
	var all testFacts
	for _, t := range reached {
		all |= facts[t]
	}
	switch {
	case m.Operator == mutation.ConditionalsNegation:
		// A flip always changes the decision unless the right operand of
		// an && or || hid it every time.
		_, rewritten := logical[m.Site.LogicalParent]
		return m.Site.Logical == mutation.LogicalLeft && rewritten && all&(factDecidedTrue|factDecidedFalse|factUndecidable) == 0
	case m.Form == "branch", m.Form == "stmt-if", m.Operator == mutation.ZeroBody, m.Operator == mutation.RemoveDefer:
		return false
	}
	return all&(factInfected|factUndecidable) == 0
}

// classify sets m's gap, hint and infecting tests from the tests that
// reached it and what each one's trace saw.
func classify(m *mutation.Mutant, reached []string, facts map[string]testFacts, logical map[ast.Node]struct{}) {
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
		left := "true"
		right := "false"
		if n.Op == token.LOR {
			left, right = right, left
		}
		missing := fmt.Sprintf("`%s` %s and `%s` %s", source(site.File, n.X), left, source(site.File, n.Y), right)
		if infected := with(factInfected); len(infected) > 0 {
			setPropagation(m, infected, decidingSiblings(site))
			return
		}
		if !seen(factUndecidable) {
			m.Gap = mutation.GapInput
			m.Hint = "no test runs this with " + missing + addOne
			return
		}
		if schemata.HasSideEffects(site.File.Pkg.Info, n.Y) {
			m.Hint = fmt.Sprintf("the mutant skips `%s`, whose side effects the trace can't see: assert on them, or add a case with %s", source(site.File, n.Y), missing)
			return
		}
		// Short-circuited runs can't be told apart, but in the replay of
		// Anvil's survivors the fix was always the missing combination.
		m.Gap = mutation.GapInput
		m.Hint = "no test runs this with " + missing + addOne
		return

	case m.Operator == mutation.NilError:
		if infected := with(factInfected); len(infected) > 0 {
			m.Gap = mutation.GapPropagation
			m.InfectedBy = infected
			m.Hint = names(infected) + " got nil in place of a non-nil error here" + unseen(len(infected))
			return
		}
		failing := "is non-nil"
		if _, ok := site.Node.(*ast.CallExpr); ok {
			failing = "fails"
		}
		m.Gap = mutation.GapInput
		m.Hint = fmt.Sprintf("no test returns a non-nil error here: add a case where `%s` %s", source(site.File, site.Node), failing) + behavesSame
		return

	case m.Operator == mutation.ZeroBody:
		// Returning at once always changes what the function does, so
		// reaching it infects it.
		m.Gap = mutation.GapPropagation
		m.InfectedBy = slices.Sorted(slices.Values(reached))
		did := "with its body replaced by zero results"
		if site.Node.(*ast.FuncDecl).Type.Results.NumFields() == 0 {
			did = "with its body skipped"
		}
		m.Hint = fmt.Sprintf("%s called this %s", names(m.InfectedBy), did) + unseen(len(m.InfectedBy))
		return

	case m.Operator == mutation.RemoveDefer:
		m.Gap = mutation.GapPropagation
		m.InfectedBy = slices.Sorted(slices.Values(reached))
		m.Hint = names(m.InfectedBy) + " ran this without the defer" + unseen(len(m.InfectedBy))
		return

	case alwaysInfects(m):
		m.Gap = mutation.GapPropagation
		m.InfectedBy = slices.Sorted(slices.Values(reached))
		m.Hint = fmt.Sprintf("%s ran this with `%s` in effect", names(m.InfectedBy), m.Edits[0].Text) + unseen(len(m.InfectedBy))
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
		setPropagation(m, infected, siblings)
		return
	}
	if seen(factUndecidable) {
		m.Hint = "the trace can't compare float zeros' signs or NaNs, and no other run changed the value: add a case " + inputCondition(m) + behavesSame
		return
	}
	m.Gap = mutation.GapInput
	m.Hint = "no test runs this " + inputCondition(m) + addOne
}

// unseen ends a propagation hint: the change happened, nothing checked it.
func unseen(tests int) string {
	return ", but nothing " + checks(tests) + " saw the difference: add a case where the change reaches a result, or assert on what it affects (or the code is redundant)"
}

func checks(tests int) string {
	if tests == 1 {
		return "it checks"
	}
	return "they check"
}

// setPropagation gives m the assertion gap from the tests that changed its
// value. siblings, when set, are the operands of enclosing && and || that
// must let the change through.
func setPropagation(m *mutation.Mutant, infected []string, siblings string) {
	m.Gap = mutation.GapPropagation
	m.InfectedBy = infected
	if siblings != "" {
		m.Hint = fmt.Sprintf("%s changed this value, but nothing %s saw the difference: add a case with %s so the change reaches a result, or assert on what it affects (or the code is redundant)", names(infected), checks(len(infected)), siblings)
		return
	}
	m.Hint = names(infected) + " changed this value" + unseen(len(infected))
}

// classifyNegation gives a negation mutant its gap from which ways its
// condition went where flipping it could change the decision.
func classifyNegation(m *mutation.Mutant, reached []string, seen func(testFacts) bool, with func(testFacts) []string, logical map[ast.Node]struct{}) {
	site := m.Site
	cond := source(site.File, site.Node)
	trueFact := factTrue
	falseFact := factFalse
	sibling := ""
	switch site.Logical {
	case mutation.LogicalNested:
		// Which runs it decided can't be seen, but its raw outcomes and
		// the siblings that must let it through still name the case.
		sibling = decidingSiblings(site)
		if seen(factTrue) && seen(factFalse) {
			m.Hint = "it is nested inside another && or ||, and went both ways, so the trace can't tell whether any run let a flip decide the result"
			return
		}
	case mutation.LogicalLeft:
		if _, ok := logical[site.LogicalParent]; !ok {
			m.Hint = fmt.Sprintf("the %s it is an operand of isn't rewritten, so the trace can't tell when flipping it decides the result", site.LogicalParent.Op)
			return
		}
		trueFact = factDecidedTrue
		falseFact = factDecidedFalse
		if site.LogicalInverted {
			trueFact, falseFact = falseFact, trueFact
		}
		sibling = decidingSiblings(site)
	}
	sawTrue := seen(trueFact)
	sawFalse := seen(falseFact)
	if sawTrue && sawFalse {
		m.Gap = mutation.GapPropagation
		m.InfectedBy = slices.Sorted(slices.Values(reached))
		m.Hint = fmt.Sprintf("%s ran this with `%s` both true and false and passed with it flipped, so nothing they check depends on which way it goes: add a case where it does, or assert on what each way does (or the code is redundant)", names(m.InfectedBy), cond)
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
	// Undecidable runs (a short-circuit, or a NaN operand) are left out:
	// in the replay of Anvil's survivors the fix was the missing case.
	m.Gap = mutation.GapInput
	if sawTrue {
		m.InfectedBy = with(trueFact)
	} else if sawFalse {
		m.InfectedBy = with(falseFact)
	}
	m.Hint = "no test runs this with " + want + addOne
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
// next: swapping break and continue, ++ and -- on an integer, returning
// zero results at once, or skipping a defer.
func alwaysInfects(m *mutation.Mutant) bool {
	switch {
	case m.Form == "branch", m.Operator == mutation.ZeroBody, m.Operator == mutation.RemoveDefer:
		return true
	case (m.Form == "stmt-if" || m.Form == "stmt-step") && m.Site.Kind == mutation.KindIncDec:
		x := m.Site.Node.(*ast.IncDecStmt).X
		return mutation.Classify(m.Site.File.Pkg.Info.TypeOf(x)).Integer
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
	orig := source(f, m.Site.Node)
	mutated := orig
	fset := f.Pkg.Fset
	start := fset.Position(m.Site.Node.Pos()).Offset
	end := fset.Position(m.Site.Node.End()).Offset
	if start >= 0 && end <= len(f.Src) {
		if text, ok := m.MutatedRange(start, end); ok {
			mutated = strings.Join(strings.Fields(text), " ")
		}
	}
	differ := fmt.Sprintf("where `%s` and `%s` give different values", orig, mutated)
	if nonzero != nil {
		differ += fmt.Sprintf(", such as `%s` nonzero", source(f, nonzero))
	}
	return differ
}

// source is n's text in its file, on one line.
func source(f *mutation.File, n ast.Node) string {
	fset := f.Pkg.Fset
	start := fset.Position(n.Pos()).Offset
	end := fset.Position(n.End()).Offset
	if start < 0 || end > len(f.Src) || start > end {
		return ""
	}
	return strings.Join(strings.Fields(string(f.Src[start:end])), " ")
}

// names lists up to five names, and how many more there are.
func names(all []string) string {
	const shown = 5
	if len(all) <= shown {
		if len(all) == 1 {
			return all[0]
		}
		return strings.Join(all[:len(all)-1], ", ") + " and " + all[len(all)-1]
	}
	return fmt.Sprintf("%s and %d more", strings.Join(all[:shown], ", "), len(all)-shown)
}
