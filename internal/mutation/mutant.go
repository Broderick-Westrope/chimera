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

// Mutant is one token replacement at a site, and its verdict once judged.
type Mutant struct {
	// ID is unique within a run and is what CHIMERA_MUTANT selects. IDs
	// start at 1 so the zero value means no mutant.
	ID       int
	StableID string
	Site     *Site
	Operator Operator
	To       token.Token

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

// Original is the source line holding the mutant's operator.
func (m *Mutant) Original() string {
	line, _ := m.lineAndColumn()
	return line
}

// Mutated is the source line with the operator replaced.
func (m *Mutant) Mutated() string {
	line, col := m.lineAndColumn()
	from := m.Site.Tok.String()
	if col < 0 || col+len(from) > len(line) {
		return line
	}
	return line[:col] + m.To.String() + line[col+len(from):]
}

func (m *Mutant) lineAndColumn() (string, int) {
	src := m.Site.File.Src
	offset := m.Site.File.Pkg.Fset.Position(m.Site.OpPos).Offset
	start := strings.LastIndexByte(string(src[:offset]), '\n') + 1
	end := offset + strings.IndexByte(string(src[offset:]), '\n')
	if end < offset {
		end = len(src)
	}
	return string(src[start:end]), offset - start
}

// MutatedSource is the file's source with only this mutant's token
// replaced, which is what the classic engine compiles.
func (m *Mutant) MutatedSource() []byte {
	src := m.Site.File.Src
	offset := m.Site.File.Pkg.Fset.Position(m.Site.OpPos).Offset
	from := m.Site.Tok.String()
	// Spaces keep the new token from fusing with its neighbours: b+-1
	// with + replaced must read b - -1, not b--1.
	out := make([]byte, 0, len(src)+4)
	out = append(out, src[:offset]...)
	out = append(out, ' ')
	out = append(out, m.To.String()...)
	out = append(out, ' ')
	out = append(out, src[offset+len(from):]...)
	return out
}
