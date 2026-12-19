package schemata

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/Broderick-Westrope/chimera/internal/mutation"
)

// Result is a package's schemata: the overlay to build it with, and the
// sites the rewrite couldn't express, which the classic engine judges.
type Result struct {
	// Overlay maps absolute file paths to their rewritten contents,
	// including the runtime file, for judging. Empty when nothing was
	// rewritten.
	Overlay map[string][]byte
	// TraceOverlay is Overlay with the runtime that records trace facts.
	TraceOverlay map[string][]byte
	// Fallback maps each site the rewrite gave up on to the reason.
	Fallback map[*mutation.Site]string
}

// maxRounds bounds the type-check loop. Each round removes at least one
// site, so this only stops a runaway on a package with many failing sites.
const maxRounds = 40

// Rewrite builds the schemata for one package's sites, with probes for the
// sites it leaves to the classic engine. exclude lists sites to leave to
// the classic engine from the start, such as those a baseline bisection
// blamed.
func Rewrite(prog *mutation.Program, pkg *mutation.Package, sites []*mutation.Site, exclude map[*mutation.Site]string, maxID int) (*Result, error) {
	return rewrite(prog, pkg, sites, exclude, maxID, true)
}

// RewriteWithoutProbes is Rewrite with no probes, for a package whose
// build or tests a probe broke where the type checker couldn't see it.
func RewriteWithoutProbes(prog *mutation.Program, pkg *mutation.Package, sites []*mutation.Site, exclude map[*mutation.Site]string, maxID int) (*Result, error) {
	return rewrite(prog, pkg, sites, exclude, maxID, false)
}

func rewrite(prog *mutation.Program, pkg *mutation.Package, sites []*mutation.Site, exclude map[*mutation.Site]string, maxID int, probing bool) (*Result, error) {
	res := &Result{Overlay: map[string][]byte{}, TraceOverlay: map[string][]byte{}, Fallback: map[*mutation.Site]string{}}
	for s, reason := range exclude {
		res.Fallback[s] = reason
	}
	runtimePath := filepath.Join(pkg.Dir, RuntimeFileName)
	if _, err := os.Stat(runtimePath); err == nil {
		for _, s := range sites {
			if s.File.Pkg == pkg && res.Fallback[s] == "" {
				res.Fallback[s] = runtimePath + " already exists, so the runtime can't be added"
			}
		}
		return res, nil
	}

	active := map[*mutation.Site]bool{}
	for _, s := range sites {
		if s.File.Pkg != pkg || res.Fallback[s] != "" || !hasRunnable(s) {
			continue
		}
		if s.ClassicOnly != "" {
			res.Fallback[s] = s.ClassicOnly
			continue
		}
		active[s] = true
	}
	for _, f := range pkg.Files {
		if bytes.Contains(f.Src, []byte(Prefix)) {
			for s := range active {
				if s.File == f {
					res.Fallback[s] = "the file already uses the identifier prefix " + Prefix
					delete(active, s)
				}
			}
		}
	}

	for range maxRounds {
		var probes map[*mutation.File][]probe
		probed := 0
		if probing {
			probes, probed = fallbackProbes(pkg, res.Fallback)
		}
		files := map[*mutation.File]*rendered{}
		for s := range active {
			files[s.File] = nil
		}
		for f := range probes {
			files[f] = nil
		}
		if len(files) == 0 {
			return res, nil
		}
		for f := range files {
			r := render(f, sitesOf(f, active), res.Fallback, probes[f])
			for s := range r.dropped {
				delete(active, s)
			}
			files[f] = r
		}
		runtime := runtimeSource(pkg.Name, maxID, true)
		blamed, unblamed, err := typeCheck(prog, pkg, files, runtime)
		if err != nil {
			return nil, err
		}
		if unblamed && probing && probed > 0 {
			// An error no site explains can only be a probe's; judge the
			// fallbacks with the whole suite rather than lose the rewrite.
			probing = false
			continue
		}
		if len(blamed) == 0 {
			if probing {
				if _, now := fallbackProbes(pkg, res.Fallback); now != probed {
					// Rendering dropped sites after their probes were placed.
					continue
				}
			}
			for f, r := range files {
				if len(r.spans) == 0 && r.probes == 0 {
					continue
				}
				res.Overlay[f.Path] = r.src
				for s := range r.spans {
					for _, m := range s.Mutants {
						if m.Status != mutation.NotViable {
							m.Form = r.forms[s]
						}
					}
				}
			}
			if len(res.Overlay) > 0 {
				maps.Copy(res.TraceOverlay, res.Overlay)
				res.TraceOverlay[runtimePath] = runtime
				res.Overlay[runtimePath] = runtimeSource(pkg.Name, maxID, false)
			}
			return res, nil
		}
		for s, reason := range blamed {
			res.Fallback[s] = reason
			delete(active, s)
		}
	}
	return nil, fmt.Errorf("rewrite %s: type errors persisted after %d rounds", pkg.Path, maxRounds)
}

// fallbackProbes places the probes of every site of pkg the rewrite left
// to the classic engine, by file, and says how many sites they are for.
// A file that already uses the prefix gets none.
func fallbackProbes(pkg *mutation.Package, fallback map[*mutation.Site]string) (map[*mutation.File][]probe, int) {
	sites := slices.SortedFunc(maps.Keys(fallback), func(a, b *mutation.Site) int {
		return int(a.OpPos - b.OpPos)
	})
	out := map[*mutation.File][]probe{}
	n := 0
	for _, s := range sites {
		if s.File.Pkg != pkg || !hasRunnable(s) {
			continue
		}
		n++
		for _, p := range probesFor(pkg, s, runnableIDs(s)) {
			if bytes.Contains(p.file.Src, []byte(Prefix)) {
				continue
			}
			out[p.file] = append(out[p.file], p)
		}
	}
	return out, n
}

func hasRunnable(s *mutation.Site) bool {
	for _, m := range s.Mutants {
		if m.Status != mutation.NotViable {
			return true
		}
	}
	return false
}

func sitesOf(f *mutation.File, active map[*mutation.Site]bool) []*mutation.Site {
	var out []*mutation.Site
	for s := range active {
		if s.File == f {
			out = append(out, s)
		}
	}
	return out
}

// rendered is one rewritten file.
type rendered struct {
	file *mutation.File
	src  []byte
	// spans are each site's byte ranges in src; a site inside duplicated
	// statement text has several.
	spans map[*mutation.Site][][2]int
	forms map[*mutation.Site]string
	// dropped are sites render couldn't express at all.
	dropped map[*mutation.Site]bool
	// probes counts the probes inserted.
	probes int
}

type span struct {
	site       *mutation.Site
	start, end int
	// insert is the text of a zero-width span, which adds text at start
	// rather than rewriting a node.
	insert string
	// probe marks a probe's insertion, which belongs to no rewrite.
	probe bool
}

func render(f *mutation.File, sites []*mutation.Site, fallback map[*mutation.Site]string, probes []probe) *rendered {
	tf := f.Pkg.Fset.File(f.AST.Pos())
	r := &rendered{
		file:    f,
		spans:   map[*mutation.Site][][2]int{},
		forms:   map[*mutation.Site]string{},
		dropped: map[*mutation.Site]bool{},
	}
	var spans []span
	for _, s := range sites {
		if s.Kind == mutation.KindZeroBody {
			spans = append(spans, zeroBodySpans(s)...)
			continue
		}
		spans = append(spans, span{site: s, start: tf.Offset(s.Node.Pos()), end: tf.Offset(s.Node.End())})
	}
	var inits []int
	for _, p := range probes {
		r.probes++
		if p.offset < 0 {
			inits = append(inits, p.ids...)
			continue
		}
		spans = append(spans, span{start: p.offset, end: p.offset, insert: probeText(p.ids), probe: true})
	}
	// An insertion comes before a node that starts where it does, so it
	// isn't taken for one of the node's children, and of two sites on the
	// same node the one that wraps the node's value comes first, so the
	// other nests inside it.
	sort.Slice(spans, func(i, j int) bool {
		a := spans[i]
		b := spans[j]
		if a.start != b.start {
			return a.start < b.start
		}
		aInserts := a.start == a.end
		bInserts := b.start == b.end
		if aInserts != bInserts {
			return aInserts
		}
		if a.end != b.end {
			return a.end > b.end
		}
		if a.probe != b.probe {
			return a.probe
		}
		if a.probe {
			return a.insert < b.insert
		}
		aWraps := a.site.Kind == mutation.KindNilError
		bWraps := b.site.Kind == mutation.KindNilError
		if aWraps != bWraps {
			return aWraps
		}
		return a.site.OpPos < b.site.OpPos
	})
	e := &emitter{f: f, tf: tf, r: r, fallback: fallback}
	e.emitRange(0, len(f.Src), spans)
	if len(inits) > 0 {
		e.out.WriteString(initText(inits))
	}
	r.src = []byte(e.out.String())
	return r
}

type emitter struct {
	f        *mutation.File
	tf       *token.File
	r        *rendered
	out      strings.Builder
	fallback map[*mutation.Site]string
	// counted and lines are how much of out syncLine has counted and the
	// newlines in it, so each byte is counted once.
	counted, lines int
}

// emitRange writes src[lo:hi], replacing each outermost site in spans with
// its rewrite. spans must be sorted and lie inside [lo, hi).
func (e *emitter) emitRange(lo, hi int, spans []span) {
	pos := lo
	for i := 0; i < len(spans); {
		s := spans[i]
		if s.probe {
			e.out.Write(e.f.Src[pos:s.start])
			e.out.WriteString(s.insert)
			pos = s.start
			i++
			continue
		}
		j := i + 1
		for j < len(spans) && spans[j].end <= s.end && spans[j].start < s.end {
			j++
		}
		children := spans[i+1 : j]
		e.out.Write(e.f.Src[pos:s.start])
		start := e.out.Len()
		form, ok := e.emitSite(s, children)
		if !ok {
			// Leave the original text, with its children still rewritten.
			e.emitRange(s.start, s.end, children)
			e.r.dropped[s.site] = true
			if e.fallback[s.site] == "" {
				e.fallback[s.site] = form
			}
		} else {
			e.r.spans[s.site] = append(e.r.spans[s.site], [2]int{start, e.out.Len()})
			e.r.forms[s.site] = form
		}
		e.syncLine(s.end)
		pos = s.end
		i = j
	}
	e.out.Write(e.f.Src[pos:hi])
}

// node writes the source of n with the sites inside it rewritten.
func (e *emitter) node(n ast.Node, children []span) {
	lo, hi := e.tf.Offset(n.Pos()), e.tf.Offset(n.End())
	var inside []span
	for _, c := range children {
		if c.start >= lo && c.end <= hi {
			inside = append(inside, c)
		}
	}
	e.emitRange(lo, hi, inside)
}

// syncLine puts a line directive in the output when the text written so
// far has more lines than the original up to offset, which happens when a
// statement form copies a multi-line operand. Everything after it then
// reports the original line again.
func (e *emitter) syncLine(offset int) {
	want := e.tf.PositionFor(e.tf.Pos(offset), false)
	out := e.out.String()
	e.lines += strings.Count(out[e.counted:], "\n")
	e.counted = len(out)
	if e.lines == want.Line-1 {
		return
	}
	fmt.Fprintf(&e.out, "/*line %s:%d:%d*/", e.f.Path, want.Line, want.Column)
}

func (e *emitter) text(n ast.Node) string {
	return string(e.f.Src[e.tf.Offset(n.Pos()):e.tf.Offset(n.End())])
}

// ids returns the site's mutant ID for each replacement token, 0 when that
// mutant is absent or not viable.
func ids(s *mutation.Site, tos ...token.Token) []int {
	out := make([]int, len(tos))
	for i, to := range tos {
		for _, m := range s.Mutants {
			if replaces(m, to) && m.Status != mutation.NotViable {
				out[i] = m.ID
			}
		}
	}
	return out
}

// zeroBodySpans are the insertions of a ZERO_BODY mutant's classic edits,
// with its guard testing the mutant instead of true: the results named _
// and the bare return after the body's opening brace.
func zeroBodySpans(s *mutation.Site) []span {
	edits := s.Mutants[0].Edits
	spans := make([]span, len(edits))
	for i, edit := range edits {
		spans[i] = span{site: s, start: edit.Start, end: edit.Start, insert: edit.Text}
	}
	spans[len(spans)-1].insert = fmt.Sprintf(" if %sHit1(%d) == 1 { return };", Prefix, onlyID(s))
	return spans
}

// onlyID is the ID of a site's one mutant, 0 when it is not viable.
func onlyID(s *mutation.Site) int {
	if m := s.Mutants[0]; m.Status != mutation.NotViable {
		return m.ID
	}
	return 0
}

// replaces reports whether the mutant swaps its site's token for to.
func replaces(m *mutation.Mutant, to token.Token) bool {
	return len(m.Edits) == 1 && m.Edits[0].Text == to.String()
}

var binaryHelpers = map[token.Token]string{
	token.ADD: "Add", token.SUB: "Sub", token.MUL: "Mul", token.QUO: "Quo", token.REM: "Rem",
	token.AND: "And", token.OR: "Or", token.XOR: "Xor", token.AND_NOT: "AndNot",
	token.SHL: "Shl", token.SHR: "Shr",
}

var compareHelpers = map[token.Token]struct {
	name               string
	boundary, negation token.Token
}{
	token.LSS: {"Lss", token.LEQ, token.GEQ},
	token.LEQ: {"Leq", token.LSS, token.GTR},
	token.GTR: {"Gtr", token.GEQ, token.LEQ},
	token.GEQ: {"Geq", token.GTR, token.LSS},
}

// assignHelpers name the simple-statement helper for each assignment
// operator and its two replacements, in the helper's argument order.
var assignHelpers = map[token.Token]struct {
	name   string
	first  token.Token
	second token.Token
}{
	token.ADD_ASSIGN:     {"AsgAdd", token.SUB_ASSIGN, token.ASSIGN},
	token.SUB_ASSIGN:     {"AsgSub", token.ADD_ASSIGN, token.ASSIGN},
	token.MUL_ASSIGN:     {"AsgMul", token.QUO_ASSIGN, token.ASSIGN},
	token.QUO_ASSIGN:     {"AsgQuo", token.MUL_ASSIGN, token.ASSIGN},
	token.REM_ASSIGN:     {"AsgRem", token.MUL_ASSIGN, token.ASSIGN},
	token.AND_ASSIGN:     {"AsgAnd", token.ASSIGN, token.OR_ASSIGN},
	token.OR_ASSIGN:      {"AsgOr", token.ASSIGN, token.AND_ASSIGN},
	token.XOR_ASSIGN:     {"AsgXor", token.ASSIGN, token.AND_ASSIGN},
	token.AND_NOT_ASSIGN: {"AsgAndNot", token.ASSIGN, token.AND_ASSIGN},
	token.SHL_ASSIGN:     {"AsgShl", token.ASSIGN, token.SHR_ASSIGN},
	token.SHR_ASSIGN:     {"AsgShr", token.ASSIGN, token.SHL_ASSIGN},
}

// emitSite writes the rewrite of one site and returns the form's name. When
// the site can't be expressed it writes nothing and returns false with the
// reason in place of the form.
func (e *emitter) emitSite(s span, children []span) (string, bool) {
	site := s.site
	if s.start == s.end {
		e.out.WriteString(s.insert)
		return "zero-body", true
	}
	switch site.Kind {
	case mutation.KindNilError:
		fmt.Fprintf(&e.out, "%sNilErr(%d, ", Prefix, onlyID(site))
		e.node(site.Node, children)
		e.out.WriteString(")")
		return "nil-error", true
	case mutation.KindRemoveDefer:
		// A defer belongs to the function, not the block, so one inside
		// the if still runs at return.
		fmt.Fprintf(&e.out, "if %sHit1(%d) != 1 { ", Prefix, onlyID(site))
		e.node(site.Node, children)
		e.out.WriteString(" }")
		return "remove-defer", true
	}
	switch n := site.Node.(type) {
	case *ast.BinaryExpr:
		return e.binary(site, n, children)
	case *ast.UnaryExpr:
		name := "Neg"
		id := ids(site, token.ADD)[0]
		if n.Op == token.ADD {
			name = "Pos"
			id = ids(site, token.SUB)[0]
		}
		targ, ok := e.typeArg(n, n.X)
		if !ok {
			return "the operand's type can't be named in this file", false
		}
		fmt.Fprintf(&e.out, "%s%s%s(%d, ", Prefix, name, targ, id)
		e.node(n.X, children)
		e.out.WriteString(")")
		return "unary", true
	case *ast.IncDecStmt:
		to := token.DEC
		if n.Tok == token.DEC {
			to = token.INC
		}
		id := ids(site, to)[0]
		if site.Simple {
			if !plainOperand(n.X) {
				// x op= y evaluates x once, as x++ does, and the step's
				// sign is a run-time value, so an unsigned type wraps.
				t, ok := e.typeName(e.f.Pkg.Info.TypeOf(n.X))
				if !ok {
					return "an inc/dec of a complex operand whose type can't be named in this file", false
				}
				sign := 1
				if n.Tok == token.DEC {
					sign = -1
				}
				e.node(n.X, children)
				fmt.Fprintf(&e.out, " += %sStep[%s](%d, %d)", Prefix, t, id, sign)
				return "stmt-step", true
			}
			name := "Inc"
			if n.Tok == token.DEC {
				name = "Dec"
			}
			x := e.text(n.X)
			fmt.Fprintf(&e.out, "%s = %s%s(%d, %s)", x, Prefix, name, id, x)
			return "stmt-helper", true
		}
		fmt.Fprintf(&e.out, "if %sHit1(%d) == 1 { ", Prefix, id)
		e.node(n.X, children)
		e.out.WriteString(to.String() + " } else { ")
		e.syncLine(e.tf.Offset(n.Pos()))
		e.node(n.X, children)
		e.out.WriteString(n.Tok.String() + " }")
		return "stmt-if", true
	case *ast.AssignStmt:
		return e.assign(site, n, children)
	case *ast.BranchStmt:
		to := token.CONTINUE
		if n.Tok == token.CONTINUE {
			to = token.BREAK
		}
		label := ""
		if n.Label != nil {
			label = " " + n.Label.Name
		}
		fmt.Fprintf(&e.out, "if %sHit1(%d) == 1 { %s%s } else { %s%s }", Prefix, ids(site, to)[0], to, label, n.Tok, label)
		return "branch", true
	}
	return "unsupported syntax", false
}

func (e *emitter) binary(site *mutation.Site, n *ast.BinaryExpr, children []span) (string, bool) {
	switch n.Op {
	case token.LAND, token.LOR:
		to := token.LOR
		if n.Op == token.LOR {
			to = token.LAND
		}
		id := ids(site, to)[0]
		side := "And"
		if n.Op == token.LOR {
			side = "Or"
		}
		neg := 0
		if site.Logical == mutation.LogicalNone {
			neg = leftNegation(n, children)
		}
		right := side + "R"
		if HasSideEffects(e.f.Pkg.Info, n.Y) {
			right += "Impure"
		}
		fmt.Fprintf(&e.out, "%sLogic(%d, %s%sL(%d, %d, ", Prefix, id, Prefix, side, id, neg)
		e.node(n.X, children)
		fmt.Fprintf(&e.out, ") %s %s%s(%d, %d, ", n.Op, Prefix, right, id, neg)
		e.node(n.Y, children)
		e.out.WriteString("))")
		return "logical", true
	case token.EQL, token.NEQ:
		to := token.NEQ
		if n.Op == token.NEQ {
			to = token.EQL
		}
		open, ok := e.boolConversion(n)
		if !ok {
			return "the comparison's named boolean type can't be named in this file", false
		}
		fmt.Fprintf(&e.out, "%s%sNot(%d, (", open, Prefix, ids(site, to)[0])
		e.node(n.X, children)
		fmt.Fprintf(&e.out, " %s ", n.Op)
		e.node(n.Y, children)
		e.out.WriteString("))")
		if open != "" {
			e.out.WriteString(")")
		}
		return "equality", true
	}
	if h, ok := compareHelpers[n.Op]; ok {
		targ, ok := e.typeArg(n.X, n.X, n.Y)
		if !ok {
			return "the operands' type can't be named in this file", false
		}
		open, ok := e.boolConversion(n)
		if !ok {
			return "the comparison's named boolean type can't be named in this file", false
		}
		got := ids(site, h.boundary, h.negation)
		fmt.Fprintf(&e.out, "%s%s%s%s(%d, %d, ", open, Prefix, h.name, targ, got[0], got[1])
		e.node(n.X, children)
		e.out.WriteString(", ")
		e.node(n.Y, children)
		e.out.WriteString(")")
		if open != "" {
			e.out.WriteString(")")
		}
		return "ordered", true
	}
	name, ok := binaryHelpers[n.Op]
	if !ok {
		return "unsupported operator", false
	}
	form := "arith"
	operands := []ast.Expr{n.X, n.Y}
	if n.Op == token.SHL || n.Op == token.SHR {
		form = "shift"
		operands = operands[:1]
	}
	targ, ok := e.typeArg(n, operands...)
	if !ok {
		return "the operands' type can't be named in this file", false
	}
	id := 0
	if m := site.Mutants[len(site.Mutants)-1]; m.Status != mutation.NotViable {
		id = m.ID
	}
	fmt.Fprintf(&e.out, "%s%s%s(%d, ", Prefix, name, targ, id)
	e.node(n.X, children)
	e.out.WriteString(", ")
	e.node(n.Y, children)
	e.out.WriteString(")")
	return form, true
}

func (e *emitter) assign(site *mutation.Site, n *ast.AssignStmt, children []span) (string, bool) {
	h := assignHelpers[n.Tok]
	got := ids(site, h.first, h.second)
	if site.Simple {
		if !plainOperand(n.Lhs[0]) {
			return "an assignment to a complex operand where only a simple statement is allowed", false
		}
		x := e.text(n.Lhs[0])
		name := h.name
		if n.Tok == token.ADD_ASSIGN && mutation.Classify(e.f.Pkg.Info.TypeOf(n.Lhs[0])).String {
			name = "AsgCat"
		}
		fmt.Fprintf(&e.out, "%s = %s%s(%d, %d, %s, ", x, Prefix, name, got[0], got[1], x)
		e.node(n.Rhs[0], children)
		e.out.WriteString(")")
		return "stmt-helper", true
	}
	type branch struct {
		id int
		op token.Token
	}
	var branches []branch
	if got[0] != 0 {
		branches = append(branches, branch{got[0], h.first})
	}
	if got[1] != 0 {
		branches = append(branches, branch{got[1], h.second})
	}
	stmt := func(op token.Token) {
		e.node(n.Lhs[0], children)
		fmt.Fprintf(&e.out, " %s ", op)
		e.node(n.Rhs[0], children)
	}
	if len(branches) == 1 {
		fmt.Fprintf(&e.out, "if %sHit1(%d) == 1 { ", Prefix, branches[0].id)
	} else {
		fmt.Fprintf(&e.out, "if %sK := %sHit2(%d, %d); %sK == 1 { ", Prefix, Prefix, branches[0].id, branches[1].id, Prefix)
	}
	stmt(branches[0].op)
	if len(branches) == 2 {
		fmt.Fprintf(&e.out, " } else if %sK == 2 { ", Prefix)
		stmt(branches[1].op)
	}
	e.out.WriteString(" } else { ")
	e.syncLine(e.tf.Offset(n.Pos()))
	stmt(n.Tok)
	e.out.WriteString(" }")
	return "stmt-if", true
}

// leftNegation is the ID of the negation mutant of the comparison that is
// the left operand of n, through parentheses and !, or 0 when there is none
// in the rewrite.
func leftNegation(n *ast.BinaryExpr, children []span) int {
	for _, c := range children {
		if c.site.LogicalParent == n && c.site.Logical == mutation.LogicalLeft {
			for _, m := range c.site.Mutants {
				if m.Operator == mutation.ConditionalsNegation && m.Status != mutation.NotViable {
					return m.ID
				}
			}
		}
	}
	return 0
}

// HasSideEffects reports whether evaluating x might change anything but its
// value: it has a call other than a conversion, len or cap, a receive, or a
// function literal.
func HasSideEffects(info *types.Info, x ast.Expr) bool {
	effects := false
	ast.Inspect(x, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			effects = true
		case *ast.UnaryExpr:
			effects = effects || n.Op == token.ARROW
		case *ast.CallExpr:
			if tv, ok := info.Types[n.Fun]; ok && tv.IsType() {
				break
			}
			if id, ok := ast.Unparen(n.Fun).(*ast.Ident); ok {
				if b, ok := info.Uses[id].(*types.Builtin); ok && (b.Name() == "len" || b.Name() == "cap") {
					break
				}
			}
			effects = true
		}
		return !effects
	})
	return effects
}

// boolConversion returns the opening of a conversion to the comparison's
// type when Go gave it a named boolean type from context (var b MyBool =
// x < y), since the helpers return plain bool. It returns "" for bool.
func (e *emitter) boolConversion(n ast.Expr) (string, bool) {
	t := e.f.Pkg.Info.TypeOf(n)
	if t == nil {
		return "", true
	}
	if b, ok := t.(*types.Basic); ok && (b.Kind() == types.Bool || b.Kind() == types.UntypedBool) {
		return "", true
	}
	name, ok := e.typeName(t)
	if !ok {
		return "", false
	}
	return name + "(", true
}

// plainOperand reports whether evaluating x twice is the same as once: an
// identifier or a selector chain of identifiers.
func plainOperand(x ast.Expr) bool {
	switch x := x.(type) {
	case *ast.Ident:
		return x.Name != "_"
	case *ast.SelectorExpr:
		return plainOperand(x.X)
	case *ast.ParenExpr:
		return plainOperand(x.X)
	}
	return false
}

// typeArg returns an explicit type argument for a helper when every operand
// takes its type from context (an untyped constant, or a shift of one), so
// inference would otherwise pick the constant's default type. It returns
// "" when inference is enough, and false when the type can't be named.
func (e *emitter) typeArg(result ast.Expr, operands ...ast.Expr) (string, bool) {
	info := e.f.Pkg.Info
	for _, op := range operands {
		if !untypedInSource(info, op) {
			return "", true
		}
	}
	t := info.TypeOf(result)
	if t == nil {
		return "", false
	}
	if b, ok := t.(*types.Basic); ok && b.Info()&types.IsUntyped != 0 {
		return "", false
	}
	name, ok := e.typeName(t)
	if !ok {
		return "", false
	}
	return "[" + name + "]", true
}

func untypedInSource(info *types.Info, x ast.Expr) bool {
	tv, ok := info.Types[x]
	if ok && tv.Value != nil {
		return true
	}
	switch x := x.(type) {
	case *ast.ParenExpr:
		return untypedInSource(info, x.X)
	case *ast.BinaryExpr:
		if x.Op == token.SHL || x.Op == token.SHR {
			return untypedInSource(info, x.X)
		}
		return untypedInSource(info, x.X) && untypedInSource(info, x.Y)
	case *ast.UnaryExpr:
		return untypedInSource(info, x.X)
	}
	return false
}

// typeName writes t as this file would: unqualified for the package's own
// types, through the file's import names for others.
func (e *emitter) typeName(t types.Type) (string, bool) {
	names := map[string]string{}
	for _, imp := range e.f.AST.Imports {
		path := strings.Trim(imp.Path.Value, `"`)
		if imp.Name != nil {
			names[path] = imp.Name.Name
			continue
		}
		for _, p := range e.f.Pkg.Types.Imports() {
			if p.Path() == path {
				names[path] = p.Name()
			}
		}
	}
	ok := true
	name := types.TypeString(t, func(p *types.Package) string {
		if p == e.f.Pkg.Types {
			return ""
		}
		n, found := names[p.Path()]
		if !found || n == "_" {
			ok = false
			return p.Name()
		}
		if n == "." {
			return ""
		}
		return n
	})
	return name, ok
}

// typeCheck checks the package with the rewritten files and returns the
// sites the errors blame, and whether some error blamed no site.
func typeCheck(prog *mutation.Program, pkg *mutation.Package, files map[*mutation.File]*rendered, runtime []byte) (map[*mutation.Site]string, bool, error) {
	byPath := map[string]*rendered{}
	for f, r := range files {
		byPath[f.Path] = r
	}
	fset := token.NewFileSet()
	var syntax []*ast.File
	astByPath := map[string]*ast.File{}
	for _, path := range pkg.SyntaxPaths {
		src, err := sourceFor(path, byPath)
		if err != nil {
			return nil, false, err
		}
		f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
		if err != nil {
			if r := byPath[path]; r != nil {
				if r.probes > 0 {
					// Drop the probes before blaming any site.
					return nil, true, nil
				}
				blamed := blameAll(r, "the rewrite does not parse: "+err.Error())
				return blamed, len(blamed) == 0, nil
			}
			return nil, false, fmt.Errorf("parse %s: %w", path, err)
		}
		syntax = append(syntax, f)
		astByPath[path] = f
	}
	runtimePath := filepath.Join(pkg.Dir, RuntimeFileName)
	rf, err := parser.ParseFile(fset, runtimePath, runtime, parser.SkipObjectResolution)
	if err != nil {
		return nil, false, fmt.Errorf("parse the runtime: %w", err)
	}
	syntax = append(syntax, rf)

	var errs []types.Error
	conf := types.Config{
		Importer:  prog.Importer(pkg),
		GoVersion: pkg.Types.GoVersion(),
		Error: func(err error) {
			if te, ok := err.(types.Error); ok {
				errs = append(errs, te)
			}
		},
	}
	_, _ = conf.Check(pkg.Path, fset, syntax, nil)

	blamed := map[*mutation.Site]string{}
	unblamed := false
	for _, te := range errs {
		// Unadjusted, so the rewrite's own line directives don't move it.
		pos := fset.PositionFor(te.Pos, false)
		r := byPath[pos.Filename]
		if r == nil {
			if pos.Filename == runtimePath {
				return nil, false, fmt.Errorf("the runtime does not type-check in %s: %s", pkg.Path, te.Msg)
			}
			// An error in an untouched file means the package's code reacts
			// to something the rewrite changed; give up on the package.
			n := 0
			for _, r := range files {
				for s, reason := range blameAll(r, "the rewrite broke "+pos.String()+": "+te.Msg) {
					blamed[s] = reason
					n++
				}
			}
			unblamed = unblamed || n == 0
			continue
		}
		site := innermost(r, pos.Offset)
		if site != nil {
			blamed[site] = "the rewrite does not type-check: " + te.Msg
			continue
		}
		inside := enclosingFuncSites(r, astByPath[pos.Filename], fset, te)
		for _, s := range inside {
			blamed[s] = "the rewrite does not type-check in this function: " + te.Msg
		}
		unblamed = unblamed || len(inside) == 0
	}
	return blamed, unblamed, nil
}

func sourceFor(path string, byPath map[string]*rendered) ([]byte, error) {
	if r := byPath[path]; r != nil {
		return r.src, nil
	}
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return src, nil
}

func blameAll(r *rendered, reason string) map[*mutation.Site]string {
	out := map[*mutation.Site]string{}
	for s := range r.spans {
		out[s] = reason
	}
	return out
}

// innermost is the smallest site span holding the offset.
func innermost(r *rendered, offset int) *mutation.Site {
	var best *mutation.Site
	bestLen := -1
	for s, spans := range r.spans {
		for _, sp := range spans {
			if offset >= sp[0] && offset < sp[1] && (bestLen < 0 || sp[1]-sp[0] < bestLen) {
				best = s
				bestLen = sp[1] - sp[0]
			}
		}
	}
	return best
}

// enclosingFuncSites blames sites for an error outside every site's span,
// such as "missing return" on a function's closing brace. It finds the
// innermost function holding the error in the rewritten file and blames
// the sites inside it. A missing return can only come from a continue
// turned into break, which ends a for loop that used to never end, so for
// that error only those sites are blamed.
func enclosingFuncSites(r *rendered, f *ast.File, fset *token.FileSet, te types.Error) []*mutation.Site {
	tf := fset.File(te.Pos)
	var lo, hi int
	found := false
	if f != nil && tf != nil {
		ast.Inspect(f, func(n ast.Node) bool {
			if n == nil {
				return true
			}
			switch n.(type) {
			case *ast.FuncDecl, *ast.FuncLit:
				if n.Pos() <= te.Pos && te.Pos <= n.End() {
					lo, hi = tf.Offset(n.Pos()), tf.Offset(n.End())
					found = true
				}
			}
			return n.Pos() <= te.Pos && te.Pos <= n.End()
		})
	}
	var inside []*mutation.Site
	for s, spans := range r.spans {
		for _, sp := range spans {
			if !found || (sp[0] >= lo && sp[1] <= hi) {
				inside = append(inside, s)
				break
			}
		}
	}
	if strings.Contains(te.Msg, "missing return") {
		var continues []*mutation.Site
		for _, s := range inside {
			if s.Kind == mutation.KindBranch && s.Tok == token.CONTINUE {
				continues = append(continues, s)
			}
		}
		if len(continues) > 0 {
			inside = continues
		}
	}
	slices.SortFunc(inside, func(a, b *mutation.Site) int { return int(a.OpPos - b.OpPos) })
	return inside
}
