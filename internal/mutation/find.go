package mutation

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strings"
)

// FindConfig narrows which mutants Find makes.
type FindConfig struct {
	// Operators enabled; nil means DefaultOperators.
	Operators map[Operator]bool
	// Lines reports whether a line of a file (by absolute path) is in
	// scope; nil means every line.
	Lines func(path string, line int) bool
	// IncludeIDs admits mutants with these stable IDs on lines Lines leaves
	// out, marked IncludedOnly.
	IncludeIDs map[string]struct{}
}

// Find returns the sites in the program's packages, in source order, with
// their mutants numbered from 1 across the whole program.
func Find(prog *Program, cfg FindConfig) []*Site {
	ops := map[Operator]struct{}{}
	if cfg.Operators == nil {
		for _, op := range DefaultOperators() {
			ops[op] = struct{}{}
		}
	}
	for op, on := range cfg.Operators {
		if on {
			ops[op] = struct{}{}
		}
	}
	var sites []*Site
	nextID := 1
	for _, pkg := range prog.Packages {
		for _, file := range pkg.Files {
			f := &finder{file: file, info: pkg.Info, cfg: cfg, ops: ops, ids: map[string]int{}, skip: map[ast.Node]bool{}}
			f.walk()
			for _, s := range f.sites {
				for _, m := range s.Mutants {
					if m.Status == NotViable {
						continue
					}
					m.ID = nextID
					nextID++
				}
			}
			sites = append(sites, f.sites...)
		}
	}
	return sites
}

type finder struct {
	file *File
	info *types.Info
	cfg  FindConfig
	// ops are the enabled operators.
	ops   map[Operator]struct{}
	sites []*Site
	stack []ast.Node
	// ids counts mutants per decl and operator for stable IDs.
	ids  map[string]int
	decl string
	// skip holds nodes gremlins never mutates, which must not count toward
	// stable IDs either.
	skip map[ast.Node]bool
	// inConst is true inside a const declaration.
	inConst bool
}

func (f *finder) walk() {
	for _, decl := range f.file.AST.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			f.decl = funcName(d)
			f.inspect(d)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				f.decl = specName(spec)
				f.inConst = d.Tok == token.CONST
				f.inspect(spec)
				f.inConst = false
			}
		}
	}
}

func (f *finder) inspect(root ast.Node) {
	ast.Inspect(root, func(n ast.Node) bool {
		if n == nil {
			f.stack = f.stack[:len(f.stack)-1]
			return true
		}
		if f.skip[n] {
			return false
		}
		f.markSkipped(n)
		f.visit(n)
		f.stack = append(f.stack, n)
		return true
	})
}

func (f *finder) nextStableID(op Operator) string {
	key := fmt.Sprintf("%s:%s:%s", f.file.Rel, f.decl, op)
	f.ids[key]++
	return fmt.Sprintf("%s#%d", key, f.ids[key])
}

// operatorOf returns the token gremlins would mutate in n, if any.
func operatorOf(n ast.Node) (token.Token, bool, bool) {
	switch n := n.(type) {
	case *ast.BinaryExpr:
		return n.Op, false, true
	case *ast.UnaryExpr:
		return n.Op, true, n.Op == token.SUB || n.Op == token.ADD
	case *ast.IncDecStmt:
		return n.Tok, false, true
	case *ast.AssignStmt:
		_, ok := assignReplacements[n.Tok]
		return n.Tok, false, ok
	case *ast.BranchStmt:
		return n.Tok, false, n.Tok == token.BREAK || n.Tok == token.CONTINUE
	}
	return token.ILLEGAL, false, false
}

func replacementsFor(tok token.Token, unary bool, n ast.Node) []replacement {
	switch n.(type) {
	case *ast.BinaryExpr:
		return binaryReplacements[tok]
	case *ast.UnaryExpr:
		if unary {
			return unaryReplacements[tok]
		}
	case *ast.IncDecStmt:
		return incDecReplacements[tok]
	case *ast.AssignStmt:
		return assignReplacements[tok]
	case *ast.BranchStmt:
		return branchReplacements[tok]
	}
	return nil
}

func (f *finder) visit(n ast.Node) {
	switch n := n.(type) {
	case *ast.ReturnStmt:
		f.visitReturn(n)
		return
	case *ast.FuncDecl:
		f.visitFunc(n)
		return
	case *ast.DeferStmt:
		f.visitDefer(n)
		return
	}
	tok, unary, ok := operatorOf(n)
	if !ok {
		return
	}
	reps := replacementsFor(tok, unary, n)
	if len(reps) == 0 {
		return
	}
	site := &Site{File: f.file, Node: n, Tok: tok, Func: f.decl}
	switch n := n.(type) {
	case *ast.BinaryExpr:
		site.Kind = KindBinary
		site.OpPos = n.OpPos
		site.Logical, site.LogicalParent, site.LogicalInverted = f.logicalPosition(n)
	case *ast.UnaryExpr:
		site.Kind = KindUnary
		site.OpPos = n.OpPos
	case *ast.IncDecStmt:
		site.Kind = KindIncDec
		site.OpPos = n.TokPos
		site.Simple = f.inSimplePosition(n)
	case *ast.AssignStmt:
		site.Kind = KindAssign
		site.OpPos = n.TokPos
		site.Simple = f.inSimplePosition(n)
	case *ast.BranchStmt:
		site.Kind = KindBranch
		site.OpPos = n.TokPos
	}

	// Stable IDs count every enabled mutant gremlins would make, including
	// constant and out-of-diff ones, so the numbering matches its own.
	stableIDs := make([]string, len(reps))
	for i, r := range reps {
		if f.enabled(r.op) {
			stableIDs[i] = f.nextStableID(r.op)
		}
	}

	site.ClassicOnly = f.classicOnly(n)
	inLines := f.inLines(site.Position().Line)
	for i, r := range reps {
		_, included := f.cfg.IncludeIDs[stableIDs[i]]
		if !f.enabled(r.op) || (!inLines && !included) {
			continue
		}
		start := f.file.Pkg.Fset.Position(site.OpPos).Offset
		edit := Edit{Start: start, End: start + len(tok.String()), Text: r.to.String()}
		m := &Mutant{StableID: stableIDs[i], Site: site, Operator: r.op, Edits: []Edit{edit}, IncludedOnly: !inLines}
		if reason := f.unviable(n, r); reason != "" {
			m.Status = NotViable
			m.Reason = reason
		}
		site.Mutants = append(site.Mutants, m)
	}
	if len(site.Mutants) > 0 {
		f.sites = append(f.sites, site)
	}
}

// nilErrorPrefix and nilErrorSuffix wrap an error expression in the
// classic form of NIL_ERROR, which still evaluates the expression, so
// every variable and import it uses stays used.
const (
	nilErrorPrefix = "func(error) error { return nil }("
	nilErrorSuffix = ")"
)

// visitReturn makes a NIL_ERROR mutant of each expression the return gives
// as an error result of its innermost function, other than nil.
func (f *finder) visitReturn(n *ast.ReturnStmt) {
	if !f.enabled(NilError) {
		return
	}
	results := f.enclosingResults()
	// A bare return names no expression, and return f() of a tuple can't
	// be split.
	if results == nil || len(n.Results) != results.Len() {
		return
	}
	universeError := types.Universe.Lookup("error")
	for i, x := range n.Results {
		if !types.Identical(results.At(i).Type(), universeError.Type()) || f.info.Types[x].IsNil() {
			continue
		}
		site := &Site{File: f.file, Kind: KindNilError, Node: x, OpPos: x.Pos(), Func: f.decl}
		stableID := f.nextStableID(NilError)
		inLines := f.inLines(site.Position().Line)
		_, included := f.cfg.IncludeIDs[stableID]
		if !inLines && !included {
			continue
		}
		fset := f.file.Pkg.Fset
		start := fset.Position(x.Pos()).Offset
		end := fset.Position(x.End()).Offset
		m := &Mutant{StableID: stableID, Site: site, Operator: NilError, IncludedOnly: !inLines, Edits: []Edit{
			{Start: start, End: start, Text: nilErrorPrefix},
			{Start: end, End: end, Text: nilErrorSuffix},
		}}
		if scope := f.file.Pkg.Types.Scope().Innermost(x.Pos()); scope != nil {
			if _, obj := scope.LookupParent("error", x.Pos()); obj != universeError {
				m.Status = NotViable
				m.Reason = "error is redeclared here, so the classic form can't name the type"
			}
		}
		site.Mutants = []*Mutant{m}
		f.sites = append(f.sites, site)
	}
}

// zeroBodyGuard is the classic form of ZERO_BODY, inserted after the body's
// opening brace. The semicolon ends it before a statement on the same line.
const zeroBodyGuard = " if true { return };"

// zeroBodyMethods are methods whose results tests rarely check, since only
// formatting calls them.
var zeroBodyMethods = map[string]struct{}{"String": {}, "Error": {}, "GoString": {}, "Format": {}}

// visitFunc makes the ZERO_BODY mutant of a function declaration: a bare
// return at the top of the body, with unnamed results named _ so the
// return is legal. Named results are still zero there.
func (f *finder) visitFunc(d *ast.FuncDecl) {
	if !f.enabled(ZeroBody) || d.Body == nil || len(d.Body.List) == 0 {
		return
	}
	if d.Recv == nil && (d.Name.Name == "init" || d.Name.Name == "main") {
		return
	}
	if _, ok := zeroBodyMethods[d.Name.Name]; ok && d.Recv != nil {
		return
	}
	if f.trivialBody(d.Body.List) {
		return
	}
	fset := f.file.Pkg.Fset
	site := &Site{File: f.file, Kind: KindZeroBody, Node: d, OpPos: d.Body.Lbrace + 1, Func: f.decl}
	stableID := f.nextStableID(ZeroBody)
	inLines := false
	for line := fset.Position(d.Body.Lbrace).Line; line <= fset.Position(d.Body.Rbrace).Line; line++ {
		inLines = inLines || f.inLines(line)
	}
	_, included := f.cfg.IncludeIDs[stableID]
	if !inLines && !included {
		return
	}
	var edits []Edit
	if results := d.Type.Results; results != nil && len(results.List) > 0 && len(results.List[0].Names) == 0 {
		if !results.Opening.IsValid() {
			typ := results.List[0].Type
			edits = append(edits,
				Edit{Start: fset.Position(typ.Pos()).Offset, End: fset.Position(typ.Pos()).Offset, Text: "(_ "},
				Edit{Start: fset.Position(typ.End()).Offset, End: fset.Position(typ.End()).Offset, Text: ")"})
		} else {
			for _, field := range results.List {
				start := fset.Position(field.Type.Pos()).Offset
				edits = append(edits, Edit{Start: start, End: start, Text: "_ "})
			}
		}
	}
	guard := fset.Position(d.Body.Lbrace).Offset + 1
	edits = append(edits, Edit{Start: guard, End: guard, Text: zeroBodyGuard})
	site.Mutants = []*Mutant{{StableID: stableID, Site: site, Operator: ZeroBody, Edits: edits, IncludedOnly: !inLines}}
	f.sites = append(f.sites, site)
}

// trivialBody reports whether replacing a body with zero results would
// teach little: a single return of identifiers, selectors and constants,
// or only calls that end the program or goroutine.
func (f *finder) trivialBody(stmts []ast.Stmt) bool {
	if ret, ok := stmts[0].(*ast.ReturnStmt); ok && len(stmts) == 1 {
		for _, x := range ret.Results {
			switch x.(type) {
			case *ast.Ident, *ast.SelectorExpr:
				continue
			}
			if f.info.Types[x].Value == nil {
				return false
			}
		}
		return true
	}
	for _, s := range stmts {
		expr, ok := s.(*ast.ExprStmt)
		if !ok {
			return false
		}
		call, ok := expr.X.(*ast.CallExpr)
		if !ok || !f.endsProgram(call) {
			return false
		}
	}
	return true
}

// endsProgram reports whether a call is panic, os.Exit or one of log's
// Fatal functions or methods.
func (f *finder) endsProgram(call *ast.CallExpr) bool {
	var id *ast.Ident
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		id = fun
	case *ast.SelectorExpr:
		id = fun.Sel
	default:
		return false
	}
	switch obj := f.info.Uses[id].(type) {
	case *types.Builtin:
		return obj.Name() == "panic"
	case *types.Func:
		if obj.Pkg() == nil {
			return false
		}
		switch obj.Pkg().Path() {
		case "os":
			return obj.Name() == "Exit"
		case "log":
			return strings.HasPrefix(obj.Name(), "Fatal")
		}
	}
	return false
}

// Removing a defer is written as a constant guard around it, which keeps
// every variable and import the deferred call uses in use.
const (
	removeDeferPrefix = "if false { "
	removeDeferSuffix = " }"
)

// cleanupMethods are methods whose deferred calls tests rarely observe.
var cleanupMethods = map[string]struct{}{"Close": {}, "End": {}, "Stop": {}}

// logMethods are the method names taken for logging calls, wherever the
// logger comes from.
var logMethods = map[string]struct{}{
	"Print": {}, "Printf": {}, "Println": {},
	"Debug": {}, "Debugf": {}, "Info": {}, "Infof": {},
	"Warn": {}, "Warnf": {}, "Error": {}, "Errorf": {},
	"Log": {}, "Logf": {},
}

// visitDefer makes the REMOVE_DEFER mutant of a defer statement, unless
// it defers a call tests rarely observe.
func (f *finder) visitDefer(n *ast.DeferStmt) {
	if !f.enabled(RemoveDefer) || f.unobservedCleanup(n.Call) {
		return
	}
	site := &Site{File: f.file, Kind: KindRemoveDefer, Node: n, OpPos: n.Defer, Func: f.decl}
	stableID := f.nextStableID(RemoveDefer)
	inLines := f.inLines(site.Position().Line)
	_, included := f.cfg.IncludeIDs[stableID]
	if !inLines && !included {
		return
	}
	fset := f.file.Pkg.Fset
	start := fset.Position(n.Pos()).Offset
	end := fset.Position(n.End()).Offset
	site.Mutants = []*Mutant{{StableID: stableID, Site: site, Operator: RemoveDefer, IncludedOnly: !inLines, Edits: []Edit{
		{Start: start, End: start, Text: removeDeferPrefix},
		{Start: end, End: end, Text: removeDeferSuffix},
	}}}
	f.sites = append(f.sites, site)
}

// unobservedCleanup reports whether a deferred call is a Close, End or
// Stop method, a context.CancelFunc, or a logging call.
func (f *finder) unobservedCleanup(call *ast.CallExpr) bool {
	if named, ok := types.Unalias(f.info.TypeOf(call.Fun)).(*types.Named); ok {
		obj := named.Obj()
		if obj.Pkg() != nil && obj.Pkg().Path() == "context" && obj.Name() == "CancelFunc" {
			return true
		}
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	fn, ok := f.info.Uses[sel.Sel].(*types.Func)
	if !ok {
		return false
	}
	if fn.Pkg() != nil && (fn.Pkg().Path() == "log" || fn.Pkg().Path() == "log/slog") {
		return true
	}
	if fn.Signature().Recv() == nil {
		return false
	}
	_, cleanup := cleanupMethods[fn.Name()]
	_, logs := logMethods[fn.Name()]
	return cleanup || logs
}

// enclosingResults are the results of the innermost function holding the
// node being visited, a function literal included.
func (f *finder) enclosingResults() *types.Tuple {
	for i := len(f.stack) - 1; i >= 0; i-- {
		var t types.Type
		switch fn := f.stack[i].(type) {
		case *ast.FuncLit:
			t = f.info.TypeOf(fn)
		case *ast.FuncDecl:
			if obj := f.info.Defs[fn.Name]; obj != nil {
				t = obj.Type()
			}
		default:
			continue
		}
		if sig, ok := t.(*types.Signature); ok {
			return sig.Results()
		}
		return nil
	}
	return nil
}

func (f *finder) inLines(line int) bool {
	return f.cfg.Lines == nil || f.cfg.Lines(f.file.Path, line)
}

// logicalPosition says where n, the node being visited, sits among && and
// ||, from the stack of its ancestors.
func (f *finder) logicalPosition(n ast.Expr) (LogicalPos, *ast.BinaryExpr, bool) {
	parent, child, inverted, i := f.logicalAbove(n, len(f.stack)-1)
	if parent == nil {
		return LogicalNone, nil, false
	}
	if outer, _, _, _ := f.logicalAbove(parent, i-1); outer != nil {
		return LogicalNested, parent, inverted
	}
	if child == parent.X {
		return LogicalLeft, parent, inverted
	}
	return LogicalRight, parent, inverted
}

// logicalAbove walks up from the ancestor at stack index i through
// parentheses and ! and returns the && or || it reaches, the operand of it
// the walk came from, whether an odd number of ! were passed, and the
// stack index of the && or ||. The && or || is nil when the walk reaches
// anything else.
func (f *finder) logicalAbove(n ast.Expr, i int) (*ast.BinaryExpr, ast.Expr, bool, int) {
	child := n
	inverted := false
	for ; i >= 0; i-- {
		switch p := f.stack[i].(type) {
		case *ast.ParenExpr:
			child = p
			continue
		case *ast.UnaryExpr:
			if p.Op == token.NOT {
				inverted = !inverted
				child = p
				continue
			}
		case *ast.BinaryExpr:
			if p.Op == token.LAND || p.Op == token.LOR {
				return p, child, inverted, i
			}
		}
		break
	}
	return nil, nil, false, -1
}

// constantOverflow says why a mutated integer constant expression wouldn't
// compile: the compiler evaluates it exactly and rejects a result its type
// can't hold (uint8(255 - 1) with + becomes 256), where the schemata would
// wrap at run time.
func (f *finder) constantOverflow(n ast.Expr, to token.Token) string {
	tv, ok := f.info.Types[n]
	if !ok || tv.Value == nil || !Classify(tv.Type).Integer {
		return ""
	}
	if b, ok := tv.Type.(*types.Basic); ok && b.Info()&types.IsUntyped != 0 {
		return ""
	}
	var result constant.Value
	switch n := n.(type) {
	case *ast.BinaryExpr:
		x, y := f.info.Types[n.X].Value, f.info.Types[n.Y].Value
		if x == nil || y == nil {
			return ""
		}
		x, y = constant.ToInt(x), constant.ToInt(y)
		switch to {
		case token.SHL, token.SHR:
			count, exact := constant.Uint64Val(y)
			if !exact || count > 1<<16 {
				return "the mutated constant shift is out of range"
			}
			result = constant.Shift(x, to, uint(count))
		case token.QUO, token.REM:
			if constant.Sign(y) == 0 {
				return "division by a constant zero"
			}
			op := token.QUO_ASSIGN // integer division
			if to == token.REM {
				op = token.REM
			}
			result = constant.BinaryOp(x, op, y)
		case token.ADD, token.SUB, token.MUL, token.AND, token.OR, token.XOR, token.AND_NOT:
			result = constant.BinaryOp(x, to, y)
		default:
			return ""
		}
	case *ast.UnaryExpr:
		x := f.info.Types[n.X].Value
		if x == nil {
			return ""
		}
		result = constant.UnaryOp(to, constant.ToInt(x), 0)
	default:
		return ""
	}
	if !representable(result, tv.Type) {
		return fmt.Sprintf("the mutated constant %s overflows %s", result, tv.Type)
	}
	return ""
}

func (f *finder) isConstantZero(e ast.Expr) bool {
	tv, ok := f.info.Types[e]
	if !ok || tv.Value == nil {
		return false
	}
	// Only integer division by a constant zero is a compile error; a float
	// divided by zero is +Inf or NaN at run time.
	if !Classify(tv.Type).Integer {
		return false
	}
	return tv.Value.Kind() == constant.Int && constant.Sign(tv.Value) == 0
}

// classicOnly says why a site must be judged by rebuilding rather than by
// the schemata, or "" when the schemata can express it. A constant
// expression can't call a helper where Go needs a constant, and evaluating
// one at run time only matches the compiler's exact arithmetic for the
// outermost operator of an integer expression.
func (f *finder) classicOnly(n ast.Node) string {
	if f.inConst {
		return "it is in a constant declaration"
	}
	if !f.isConstant(n) {
		return ""
	}
	if !Classify(f.info.TypeOf(n.(ast.Expr))).Integer {
		return "it is a non-integer constant expression"
	}
	for i := len(f.stack) - 1; i >= 0; i-- {
		parent, ok := f.stack[i].(ast.Expr)
		if !ok {
			break
		}
		if _, paren := parent.(*ast.ParenExpr); paren {
			continue
		}
		if f.isConstant(parent) {
			return "it is inside a larger constant expression"
		}
		break
	}
	return ""
}

func (f *finder) enabled(op Operator) bool {
	_, ok := f.ops[op]
	return ok
}

func (f *finder) isConstant(n ast.Node) bool {
	expr, ok := n.(ast.Expr)
	if !ok {
		return false
	}
	tv, ok := f.info.Types[expr]
	return ok && tv.Value != nil
}

// inSimplePosition reports whether a statement sits where Go allows only a
// simple statement, so an if statement can't replace it.
func (f *finder) inSimplePosition(n ast.Stmt) bool {
	if len(f.stack) == 0 {
		return false
	}
	switch p := f.stack[len(f.stack)-1].(type) {
	case *ast.ForStmt:
		return p.Init == n || p.Post == n
	case *ast.IfStmt:
		return p.Init == n
	case *ast.SwitchStmt:
		return p.Init == n
	case *ast.TypeSwitchStmt:
		return p.Init == n
	case *ast.CommClause:
		return p.Comm == n
	}
	return false
}

// unviable says why a replacement wouldn't compile, or "" when it would.
func (f *finder) unviable(n ast.Node, r replacement) string {
	switch n := n.(type) {
	case *ast.BinaryExpr:
		if r.op == ArithmeticBase && !isNumeric(f.info.TypeOf(n.X)) && !isNumeric(f.info.TypeOf(n.Y)) {
			return fmt.Sprintf("%s is not defined on %s", r.to, f.info.TypeOf(n))
		}
		if (r.to == token.QUO || r.to == token.REM) && f.isConstantZero(n.Y) {
			return "division by a constant zero"
		}
		if reason := f.constantOverflow(n, r.to); reason != "" {
			return reason
		}
	case *ast.UnaryExpr:
		if reason := f.constantOverflow(n, r.to); reason != "" {
			return reason
		}
	case *ast.AssignStmt:
		lhs := f.info.TypeOf(n.Lhs[0])
		rhs := f.info.TypeOf(n.Rhs[0])
		switch r.op {
		case InvertAssignments:
			if !isNumeric(lhs) {
				return fmt.Sprintf("%s is not defined on %s", r.to, lhs)
			}
			if r.to == token.QUO_ASSIGN && f.isConstantZero(n.Rhs[0]) {
				return "division by a constant zero"
			}
		case RemoveSelfAssignments:
			if n.Tok == token.SHL_ASSIGN || n.Tok == token.SHR_ASSIGN {
				tv := f.info.Types[n.Rhs[0]]
				if tv.Value != nil {
					if !representable(tv.Value, lhs) {
						return "the shift count can't be assigned to the operand"
					}
				} else if rhs == nil || lhs == nil || !types.Identical(lhs, rhs) {
					return "the shift count's type differs from the operand's"
				}
			}
		}
	case *ast.BranchStmt:
		if n.Tok == token.BREAK && !f.breakCanContinue(n) {
			return "continue is only valid inside a for loop"
		}
	}
	return ""
}

// breakCanContinue reports whether turning a break into continue compiles:
// the continue needs a for loop, the labelled one if there's a label.
func (f *finder) breakCanContinue(n *ast.BranchStmt) bool {
	for i := len(f.stack) - 1; i >= 0; i-- {
		switch s := f.stack[i].(type) {
		case *ast.FuncLit:
			return false
		case *ast.ForStmt, *ast.RangeStmt:
			if n.Label == nil {
				return true
			}
		case *ast.LabeledStmt:
			if n.Label != nil && s.Label.Name == n.Label.Name {
				switch s.Stmt.(type) {
				case *ast.ForStmt, *ast.RangeStmt:
					return true
				}
				return false
			}
		}
	}
	return false
}

func funcName(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return d.Name.Name
	}
	return recvTypeName(d.Recv.List[0].Type) + "." + d.Name.Name
}

func recvTypeName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.StarExpr:
		return recvTypeName(e.X)
	case *ast.IndexExpr:
		return recvTypeName(e.X)
	case *ast.IndexListExpr:
		return recvTypeName(e.X)
	case *ast.ParenExpr:
		return recvTypeName(e.X)
	case *ast.Ident:
		return e.Name
	}
	return ""
}

func specName(spec ast.Spec) string {
	switch s := spec.(type) {
	case *ast.ValueSpec:
		return s.Names[0].Name
	case *ast.TypeSpec:
		return s.Name.Name
	}
	return ""
}
