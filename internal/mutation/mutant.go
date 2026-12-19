package mutation

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"strings"
	"time"
)

// Package is a loaded Go package with the syntax and types Chimera needs.
type Package struct {
	Path  string
	Name  string
	Dir   string
	Fset  *token.FileSet
	Types *types.Package
	Info  *types.Info
	// Files are the files Chimera may mutate.
	Files []*File
	// SyntaxPaths are every compiled file of the package, which
	// re-type-checking a rewrite needs.
	SyntaxPaths []string
}

// File is one non-test source file of a package.
type File struct {
	Path string
	Rel  string
	Src  []byte
	AST  *ast.File
	Pkg  *Package
}

// Kind says which syntax a site is, which decides how it can be rewritten.
type Kind int

const (
	KindBinary Kind = iota + 1
	KindUnary
	KindIncDec
	KindAssign
	KindBranch
	// KindNilError is an error expression in a return statement.
	KindNilError
	// KindZeroBody is a function declaration, mutated at the point after
	// its body's opening brace.
	KindZeroBody
	// KindRemoveDefer is a defer statement.
	KindRemoveDefer
)

// Site is one operator in the source that has at least one mutant.
type Site struct {
	File    *File
	Kind    Kind
	Node    ast.Node
	Tok     token.Token
	OpPos   token.Pos
	Func    string
	Mutants []*Mutant
	// Simple is true for a statement in a position Go allows only a simple
	// statement (a for post, an if or switch init), where an if can't go.
	Simple bool
	// ClassicOnly, when set, says why only the classic engine can judge
	// this site.
	ClassicOnly string
	// Logical is where a comparison or && or || sits among && and ||, and
	// LogicalParent is the && or || it is an operand of. LogicalInverted
	// is true when an odd number of ! lie between them.
	Logical         LogicalPos
	LogicalParent   *ast.BinaryExpr
	LogicalInverted bool
}

// LogicalPos is where an expression sits among && and ||, which decides
// whether flipping it can change what the enclosing condition decides.
// Parentheses and ! don't count as levels.
type LogicalPos int

const (
	// LogicalNone is not an operand of && or ||.
	LogicalNone LogicalPos = iota
	// LogicalLeft is the left operand of an && or || that is not itself
	// an operand of another.
	LogicalLeft
	// LogicalRight is the right operand of such an && or ||.
	LogicalRight
	// LogicalNested is an operand of an && or || that is itself an
	// operand of another, where whether a flip matters depends on more
	// than one sibling.
	LogicalNested
)

// Position is where the site's operator is.
func (s *Site) Position() token.Position {
	return s.File.Pkg.Fset.Position(s.OpPos)
}

// Status is a mutant's verdict.
type Status int

const (
	Pending Status = iota
	Killed
	Lived
	NotCovered
	TimedOut
	NotViable
	Flaky
	// Weakened is a mutant the base branch's tests killed and the branch's
	// tests don't.
	Weakened
)

var statusNames = map[Status]string{
	Pending:    "PENDING",
	Killed:     "KILLED",
	Lived:      "LIVED",
	NotCovered: "NOT COVERED",
	TimedOut:   "TIMED OUT",
	NotViable:  "NOT VIABLE",
	Flaky:      "FLAKY",
	Weakened:   "WEAKENED",
}

func (s Status) String() string {
	if name, ok := statusNames[s]; ok {
		return name
	}
	return fmt.Sprintf("Status(%d)", int(s))
}

// Detected reports whether the tests noticed the mutant.
func (s Status) Detected() bool {
	return s == Killed || s == TimedOut
}

// Engine names which engine judged a mutant.
type Engine string

const (
	EngineSchemata Engine = "schemata"
	EngineClassic  Engine = "classic"
)

// Mutant is one change at a site, and its verdict once judged.
type Mutant struct {
	// ID is unique within a run and is what CHIMERA_MUTANT selects. IDs
	// start at 1 so the zero value means no mutant.
	ID       int
	StableID string
	Site     *Site
	Operator Operator
	// Edits are what the mutant does to its file's source, in order and
	// not overlapping. A token swap is one edit of the operator.
	Edits []Edit

	Status   Status
	Engine   Engine
	TestsRun []string
	KilledBy string
	Duration time.Duration
	// Reason explains a NOT VIABLE, FLAKY or classic-engine verdict.
	Reason string
	// Form names the schemata rewrite used, for --verify's stratified
	// sample. Empty when the classic engine judged the mutant.
	Form string
	// Gap says what let a LIVED mutant live, Hint says it in words, and
	// InfectedBy names the tests that changed the value at its site.
	Gap        Gap
	Hint       string
	InfectedBy []string
	// KilledOnBaseBy names the base test that killed a WEAKENED mutant.
	KilledOnBaseBy string
	// KillerFileUnchanged is true for a WEAKENED mutant whose killing base
	// test is in a file the branch didn't change, so what weakened it is
	// shared test code.
	KillerFileUnchanged bool
	// IncludedOnly is true for a mutant FindConfig.IncludeIDs admitted on
	// a line the line filter left out.
	IncludedOnly bool
}

// Gap is what a surviving mutant's tests are missing: an input that tells
// the mutant apart from the original, or an assertion on a difference a
// test already makes.
type Gap string

const (
	GapInput       Gap = "input"
	GapPropagation Gap = "propagation"
	GapUnknown     Gap = "unknown"
)

// Edit replaces the bytes [Start, End) of a file's source with Text. An
// edit with Start equal to End inserts.
type Edit struct {
	Start, End int
	Text       string
}

// Original is the source lines holding the mutant's edits.
func (m *Mutant) Original() string {
	lo, hi := m.lines()
	return string(m.Site.File.Src[lo:hi])
}

// Mutated is the source lines with the mutant's edits made.
func (m *Mutant) Mutated() string {
	lo, hi := m.lines()
	text, ok := m.MutatedRange(lo, hi)
	if !ok {
		return string(m.Site.File.Src[lo:hi])
	}
	return text
}

// MutatedRange is the source bytes [lo, hi) with the mutant's edits made,
// or false when an edit lies outside them.
func (m *Mutant) MutatedRange(lo, hi int) (string, bool) {
	if len(m.Edits) == 0 || m.Edits[0].Start < lo || m.Edits[len(m.Edits)-1].End > hi {
		return "", false
	}
	return string(applyEdits(m.Site.File.Src, m.Edits, lo, hi, "")), true
}

// lines is the byte range of the whole lines the edits touch, without the
// final newline.
func (m *Mutant) lines() (int, int) {
	src := m.Site.File.Src
	first := m.Site.File.Pkg.Fset.Position(m.Site.OpPos).Offset
	last := -1
	if len(m.Edits) > 0 {
		first = m.Edits[0].Start
		last = m.Edits[len(m.Edits)-1].End
	}
	last = max(first, last)
	if first < 0 || last > len(src) {
		return 0, 0
	}
	start := strings.LastIndexByte(string(src[:first]), '\n') + 1
	end := last + strings.IndexByte(string(src[last:]), '\n')
	if end < last {
		end = len(src)
	}
	return start, end
}

// MutatedSource is the file's source with only this mutant's edits made,
// which is what the classic engine compiles.
func (m *Mutant) MutatedSource() []byte {
	edits, pad := m.ClassicEdits()
	return applyEdits(m.Site.File.Src, edits, 0, len(m.Site.File.Src), pad)
}

// ClassicEdits are the edits MutatedSource makes, and the padding to put
// around each one's text.
func (m *Mutant) ClassicEdits() ([]Edit, string) {
	if edits, ok := m.regrouped(); ok {
		return edits, ""
	}
	// Spaces keep an edit from fusing with its neighbours: b+-1 with +
	// replaced must read b - -1, not b--1.
	return m.Edits, " "
}

// regrouped rewrites a binary mutant whose new operator binds differently
// from the old one as the whole expression with its operands in
// parentheses. Swapping only the token would let Go regroup the operands:
// a|b|c with the second | made & reads a|(b&c), where the mutant, as the
// schemata judges it and as gremlins defines it on the syntax tree, is
// (a|b)&c.
func (m *Mutant) regrouped() ([]Edit, bool) {
	n, ok := m.Site.Node.(*ast.BinaryExpr)
	if !ok || len(m.Edits) != 1 {
		return nil, false
	}
	to, known := binaryTokens[m.Edits[0].Text]
	if !known || to.Precedence() == n.Op.Precedence() {
		return nil, false
	}
	f := m.Site.File
	off := func(p token.Pos) int { return f.Pkg.Fset.Position(p).Offset }
	text := "((" + string(f.Src[off(n.X.Pos()):off(n.X.End())]) + ") " + to.String() +
		" (" + string(f.Src[off(n.Y.Pos()):off(n.Y.End())]) + "))"
	return []Edit{{Start: off(n.Pos()), End: off(n.End()), Text: text}}, true
}

// binaryTokens maps a binary operator's text to its token.
var binaryTokens = func() map[string]token.Token {
	out := map[string]token.Token{}
	for t := token.ADD; t <= token.GEQ; t++ {
		if t.IsOperator() && t.Precedence() > 0 {
			out[t.String()] = t
		}
	}
	return out
}()

func applyEdits(src []byte, edits []Edit, lo, hi int, pad string) []byte {
	out := make([]byte, 0, hi-lo+4*len(edits))
	pos := lo
	for _, e := range edits {
		out = append(out, src[pos:e.Start]...)
		out = append(out, pad...)
		out = append(out, e.Text...)
		out = append(out, pad...)
		pos = e.End
	}
	return append(out, src[pos:hi]...)
}
