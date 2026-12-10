package mutation

import (
	"fmt"
	"go/token"
	"strings"
)

// Operator is a family of mutants. The token replacements' names and
// replacements match gremlins', so a verdict from one tool can be compared
// with the other's.
type Operator int

const (
	ArithmeticBase Operator = iota + 1
	ConditionalsBoundary
	ConditionalsNegation
	IncrementDecrement
	InvertAssignments
	InvertBitwise
	InvertBitwiseAssignments
	InvertLogical
	InvertLoopCtrl
	InvertNegatives
	RemoveSelfAssignments
	// NilError returns nil in place of an error.
	NilError
	// ZeroBody returns a function's zero results at once.
	ZeroBody
	// RemoveDefer skips a defer statement.
	RemoveDefer
)

var operatorNames = map[Operator]string{
	ArithmeticBase:           "ARITHMETIC_BASE",
	ConditionalsBoundary:     "CONDITIONALS_BOUNDARY",
	ConditionalsNegation:     "CONDITIONALS_NEGATION",
	IncrementDecrement:       "INCREMENT_DECREMENT",
	InvertAssignments:        "INVERT_ASSIGNMENTS",
	InvertBitwise:            "INVERT_BITWISE",
	InvertBitwiseAssignments: "INVERT_BWASSIGN",
	InvertLogical:            "INVERT_LOGICAL",
	InvertLoopCtrl:           "INVERT_LOOPCTRL",
	InvertNegatives:          "INVERT_NEGATIVES",
	RemoveSelfAssignments:    "REMOVE_SELF_ASSIGNMENTS",
	NilError:                 "NIL_ERROR",
	ZeroBody:                 "ZERO_BODY",
	RemoveDefer:              "REMOVE_DEFER",
}

func (o Operator) String() string {
	if name, ok := operatorNames[o]; ok {
		return name
	}
	return fmt.Sprintf("Operator(%d)", int(o))
}

// AllOperators lists every operator in a fixed order: the defaults, then
// the Go operators.
func AllOperators() []Operator {
	return append(DefaultOperators(), GoOperators()...)
}

// GoOperators are the operators aimed at mistakes in Go that token swaps
// can't express. They're off unless asked for.
func GoOperators() []Operator {
	return []Operator{NilError, ZeroBody, RemoveDefer}
}

// DefaultOperators are the operators a run uses unless told otherwise:
// gremlins' eleven, so verdicts compare one to one with it.
func DefaultOperators() []Operator {
	return []Operator{
		ArithmeticBase, ConditionalsBoundary, ConditionalsNegation,
		IncrementDecrement, InvertAssignments, InvertBitwise,
		InvertBitwiseAssignments, InvertLogical, InvertLoopCtrl,
		InvertNegatives, RemoveSelfAssignments,
	}
}

// ParseOperator accepts gremlins' config names (invert-bwassign) as well as
// the report names (INVERT_BWASSIGN).
func ParseOperator(name string) (Operator, error) {
	want := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(name), "-", "_"))
	for op, n := range operatorNames {
		if n == want {
			return op, nil
		}
	}
	return 0, fmt.Errorf("unknown operator %q", name)
}

// replacement is one mutant a token can become, in gremlins' order for
// that token.
type replacement struct {
	op Operator
	to token.Token
}

// binaryReplacements and the maps below follow gremlins'
// internal/engine/mappings.go, split by syntax: gremlins keys them by token
// and filters a minus by whether it's unary (NodeToken.fits).
var binaryReplacements = map[token.Token][]replacement{
	token.ADD:     {{ArithmeticBase, token.SUB}},
	token.SUB:     {{ArithmeticBase, token.ADD}},
	token.MUL:     {{ArithmeticBase, token.QUO}},
	token.QUO:     {{ArithmeticBase, token.MUL}},
	token.REM:     {{ArithmeticBase, token.MUL}},
	token.AND:     {{InvertBitwise, token.OR}},
	token.OR:      {{InvertBitwise, token.AND}},
	token.XOR:     {{InvertBitwise, token.AND}},
	token.AND_NOT: {{InvertBitwise, token.AND}},
	token.SHL:     {{InvertBitwise, token.SHR}},
	token.SHR:     {{InvertBitwise, token.SHL}},
	token.LSS:     {{ConditionalsBoundary, token.LEQ}, {ConditionalsNegation, token.GEQ}},
	token.LEQ:     {{ConditionalsBoundary, token.LSS}, {ConditionalsNegation, token.GTR}},
	token.GTR:     {{ConditionalsBoundary, token.GEQ}, {ConditionalsNegation, token.LEQ}},
	token.GEQ:     {{ConditionalsBoundary, token.GTR}, {ConditionalsNegation, token.LSS}},
	token.EQL:     {{ConditionalsNegation, token.NEQ}},
	token.NEQ:     {{ConditionalsNegation, token.EQL}},
	token.LAND:    {{InvertLogical, token.LOR}},
	token.LOR:     {{InvertLogical, token.LAND}},
}

var unaryReplacements = map[token.Token][]replacement{
	token.SUB: {{InvertNegatives, token.ADD}},
	token.ADD: {{ArithmeticBase, token.SUB}},
}

var incDecReplacements = map[token.Token][]replacement{
	token.INC: {{IncrementDecrement, token.DEC}},
	token.DEC: {{IncrementDecrement, token.INC}},
}

var assignReplacements = map[token.Token][]replacement{
	token.ADD_ASSIGN:     {{InvertAssignments, token.SUB_ASSIGN}, {RemoveSelfAssignments, token.ASSIGN}},
	token.SUB_ASSIGN:     {{InvertAssignments, token.ADD_ASSIGN}, {RemoveSelfAssignments, token.ASSIGN}},
	token.MUL_ASSIGN:     {{InvertAssignments, token.QUO_ASSIGN}, {RemoveSelfAssignments, token.ASSIGN}},
	token.QUO_ASSIGN:     {{InvertAssignments, token.MUL_ASSIGN}, {RemoveSelfAssignments, token.ASSIGN}},
	token.REM_ASSIGN:     {{InvertAssignments, token.MUL_ASSIGN}, {RemoveSelfAssignments, token.ASSIGN}},
	token.AND_ASSIGN:     {{RemoveSelfAssignments, token.ASSIGN}, {InvertBitwiseAssignments, token.OR_ASSIGN}},
	token.OR_ASSIGN:      {{RemoveSelfAssignments, token.ASSIGN}, {InvertBitwiseAssignments, token.AND_ASSIGN}},
	token.XOR_ASSIGN:     {{RemoveSelfAssignments, token.ASSIGN}, {InvertBitwiseAssignments, token.AND_ASSIGN}},
	token.AND_NOT_ASSIGN: {{RemoveSelfAssignments, token.ASSIGN}, {InvertBitwiseAssignments, token.AND_ASSIGN}},
	token.SHL_ASSIGN:     {{RemoveSelfAssignments, token.ASSIGN}, {InvertBitwiseAssignments, token.SHR_ASSIGN}},
	token.SHR_ASSIGN:     {{RemoveSelfAssignments, token.ASSIGN}, {InvertBitwiseAssignments, token.SHL_ASSIGN}},
}

var branchReplacements = map[token.Token][]replacement{
	token.BREAK:    {{InvertLoopCtrl, token.CONTINUE}},
	token.CONTINUE: {{InvertLoopCtrl, token.BREAK}},
}
