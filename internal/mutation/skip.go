package mutation

import (
	"go/ast"
	"go/token"
)

// markSkipped records the nodes under n that gremlins never mutates, so
// Chimera makes the same mutants and counts stable IDs the same way. The
// rules follow gremlins' typeSetExprs (engine.go) and tailBranches
// (loopctrl.go), Apache-2.0.
func (f *finder) markSkipped(n ast.Node) {
	for _, e := range typeSetExprs(n) {
		f.skip[e] = true
	}
	for _, b := range tailBranches(n) {
		f.skip[b] = true
	}
}

// typeSetExprs are the type-set expressions in constraints, whose | and ~
// are not operators.
func typeSetExprs(n ast.Node) []ast.Node {
	switch n := n.(type) {
	case *ast.InterfaceType:
		var exprs []ast.Node
		for _, field := range n.Methods.List {
			if len(field.Names) == 0 {
				exprs = append(exprs, field.Type)
			}
		}
		return exprs
	case *ast.FuncType:
		return fieldTypes(n.TypeParams)
	case *ast.TypeSpec:
		return fieldTypes(n.TypeParams)
	}
	return nil
}

func fieldTypes(fields *ast.FieldList) []ast.Node {
	if fields == nil {
		return nil
	}
	exprs := make([]ast.Node, 0, len(fields.List))
	for _, field := range fields.List {
		exprs = append(exprs, field.Type)
	}
	return exprs
}

// tailBranches are the unlabelled break and continue statements that end a
// switch or select case with nothing after them at the end of a loop body.
// Inverting one only changes whether the case or the iteration is left, and
// both go on to the next iteration.
func tailBranches(n ast.Node) []ast.Node {
	switch n := n.(type) {
	case *ast.ForStmt:
		return tails(n.Body, false)
	case *ast.RangeStmt:
		return tails(n.Body, false)
	}
	return nil
}

func tails(stmt ast.Stmt, inCase bool) []ast.Node {
	switch s := stmt.(type) {
	case *ast.BranchStmt:
		if inCase && s.Label == nil && (s.Tok == token.BREAK || s.Tok == token.CONTINUE) {
			return []ast.Node{s}
		}
	case *ast.BlockStmt:
		return lastTails(s.List, inCase)
	case *ast.LabeledStmt:
		return tails(s.Stmt, inCase)
	case *ast.IfStmt:
		return append(tails(s.Body, inCase), tails(s.Else, inCase)...)
	case *ast.SwitchStmt:
		return caseTails(s.Body)
	case *ast.TypeSwitchStmt:
		return caseTails(s.Body)
	case *ast.SelectStmt:
		return caseTails(s.Body)
	}
	return nil
}

func caseTails(body *ast.BlockStmt) []ast.Node {
	var nodes []ast.Node
	for _, clause := range body.List {
		switch c := clause.(type) {
		case *ast.CaseClause:
			nodes = append(nodes, lastTails(c.Body, true)...)
		case *ast.CommClause:
			nodes = append(nodes, lastTails(c.Body, true)...)
		}
	}
	return nodes
}

func lastTails(list []ast.Stmt, inCase bool) []ast.Node {
	if len(list) == 0 {
		return nil
	}
	return tails(list[len(list)-1], inCase)
}
