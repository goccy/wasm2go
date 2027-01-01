package codegen

import (
	"go/ast"
	"go/token"
)

// simplifyJumps removes the jumps and labels a function body does not need.
// The goto form gives every block a label and ends every edge in a goto,
//
//	if c {
//		goto L2
//	}
//	goto L3
//	L2:
//	;
//	v1 = 8
//	goto L4
//	L4:
//	;
//	goto L5
//
// and much of it says nothing: a goto to the statement that follows anyway,
// a block that only jumps on, a label nothing names. The rewrite keeps every
// other statement, in its order, and runs the same paths:
//
//   - a goto to a label that only jumps on (`L: goto M`) and that nothing
//     else reaches goes to M, and a goto to one of several labels on the
//     same statement names the last of them;
//   - a goto to the statement that follows it is dropped, also at the end of
//     an if arm, a case or a block, which is left for that statement;
//   - `if c { goto A }; S...; T; A:`, where T always leaves, becomes
//     `if !c { S...; T }; A:` (S declares no name and holds no label);
//   - after a statement that always leaves (goto, break, continue, return),
//     gotos, breaks, continues and empty statements up to the next label
//     are never run, and are dropped;
//   - a label nothing names is dropped;
//   - a label left on an empty statement is put on the statement after it,
//     so the empty statement remains only where a label ends a list.
//
// Each rule is applied until none applies. A function literal has labels of
// its own, and is rewritten on its own.
//
// A condition is inverted exactly: == and != swap, !c becomes c, and any
// other condition c becomes !(c). An ordered comparison is not turned
// around (a < b into a >= b), which would be wrong for floats (NaN); for
// integers gc compiles !(a < b) as it compiles a >= b.
//
// A rewritten goto stays legal: it jumps to a label that a goto at the old
// target's position reached, so it neither jumps into a block nor over a
// declaration the old jump did not; a statement moved into an if arm
// declares no name; and the code dropped as never run is branch and empty
// statements only, so no variable, label or import loses a use that
// matters: a label that loses its last branch is dropped with it. A body that
// ended in a terminating statement still does: the last statement of a list
// is only dropped as never run if the one before it always leaves.
func simplifyJumps(body *ast.BlockStmt) {
	// Function literals first: their labels are not this function's.
	ast.Inspect(body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok {
			simplifyJumps(lit.Body)
			return false
		}
		return true
	})
	js := &jumpSimplifier{}
	for {
		js.changed = false
		js.countRefs(body.List)
		js.collect(body.List)
		js.redirect(body.List)
		js.countRefs(body.List)
		body.List = js.rewriteList(body.List, nil)
		if !js.changed {
			break
		}
	}
	attachLabels(body)
}

// jumpSimplifier is the state of one simplifyJumps round over one function.
type jumpSimplifier struct {
	// labels maps each label to the list and index of its statement.
	labels map[string]labelPos
	// target maps a label to the label its gotos go to (see resolve).
	target map[string]string
	// refs counts the gotos, breaks and continues naming each label.
	refs    map[string]int
	changed bool
}

type labelPos struct {
	list []ast.Stmt
	i    int
}

// follow reports whether a label names the point after a statement list's
// end; nil when no label does (the end of a loop body or of the function).
type follow func(label string) bool

// stmtLists calls fn on every statement list directly inside st, with the
// follow of that list given the follow of st itself.
func stmtLists(st ast.Stmt, after follow, fn func(list *[]ast.Stmt, f follow)) {
	switch x := st.(type) {
	case *ast.BlockStmt:
		fn(&x.List, after)
	case *ast.LabeledStmt:
		stmtLists(x.Stmt, after, fn)
	case *ast.IfStmt:
		fn(&x.Body.List, after)
		if x.Else != nil {
			stmtLists(x.Else, after, fn)
		}
	case *ast.ForStmt:
		fn(&x.Body.List, nil)
	case *ast.RangeStmt:
		fn(&x.Body.List, nil)
	case *ast.SwitchStmt:
		for _, c := range x.Body.List {
			fn(&c.(*ast.CaseClause).Body, after)
		}
	case *ast.TypeSwitchStmt:
		for _, c := range x.Body.List {
			fn(&c.(*ast.CaseClause).Body, after)
		}
	case *ast.SelectStmt:
		for _, c := range x.Body.List {
			fn(&c.(*ast.CommClause).Body, after)
		}
	}
}

// collect records the position of every label and resolves each one's
// target.
func (js *jumpSimplifier) collect(list []ast.Stmt) {
	js.labels = map[string]labelPos{}
	js.target = map[string]string{}
	var walk func(list []ast.Stmt)
	walk = func(list []ast.Stmt) {
		for i, st := range list {
			if lab, ok := st.(*ast.LabeledStmt); ok {
				js.labels[lab.Label.Name] = labelPos{list: list, i: i}
			}
			stmtLists(st, nil, func(l *[]ast.Stmt, _ follow) { walk(*l) })
		}
	}
	walk(list)
}

// resolve returns the label a goto to name should name: following a label
// that only jumps on to the label it jumps to, and among the labels of one
// statement, the last. A cycle of labels that only jump on (an empty
// endless loop) keeps a label of its own.
func (js *jumpSimplifier) resolve(name string) string {
	if t, ok := js.target[name]; ok {
		if t == "" { // being resolved: a cycle
			return name
		}
		return t
	}
	pos, ok := js.labels[name]
	if !ok {
		return name
	}
	js.target[name] = ""
	t := js.resolveFrom(pos)
	js.target[name] = t
	return t
}

// resolveFrom resolves the label at pos (see resolve).
func (js *jumpSimplifier) resolveFrom(pos labelPos) string {
	list := pos.list
	last := list[pos.i].(*ast.LabeledStmt)
	st := last.Stmt
	// The point the label names is reached by the branches naming any
	// label of its run, and by falling into the run.
	entries := 0
	first := pos.i
	for first > 0 && isEmptyLabel(list[first-1]) {
		first--
	}
	if first == 0 || !leaves(list[first-1]) {
		entries++
	}
	for k := first; k < pos.i; k++ {
		entries += js.refs[list[k].(*ast.LabeledStmt).Label.Name]
	}
	entries += js.refs[last.Label.Name]
	for j := pos.i + 1; ; j++ {
		if _, empty := st.(*ast.EmptyStmt); !empty {
			break
		}
		if j == len(list) {
			return last.Label.Name
		}
		st = list[j]
		if lab, ok := st.(*ast.LabeledStmt); ok {
			last = lab
			st = lab.Stmt
			entries += js.refs[lab.Label.Name]
		}
	}
	// Only a point one jump reaches is bypassed. A join of several stays,
	// though it only jumps on: bypassing such joins made gc's code for the
	// translated functions 0.6 % larger, with more register moves.
	if br, ok := st.(*ast.BranchStmt); ok && br.Tok == token.GOTO && entries == 1 {
		return js.resolve(br.Label.Name)
	}
	return last.Label.Name
}

// isEmptyLabel reports whether st is a label on an empty statement.
func isEmptyLabel(st ast.Stmt) bool {
	lab, ok := st.(*ast.LabeledStmt)
	if !ok {
		return false
	}
	_, empty := lab.Stmt.(*ast.EmptyStmt)
	return empty
}

// redirect points every goto at its resolved label.
func (js *jumpSimplifier) redirect(list []ast.Stmt) {
	for _, st := range list {
		js.redirectStmt(st)
	}
}

func (js *jumpSimplifier) redirectStmt(st ast.Stmt) {
	if br, ok := st.(*ast.BranchStmt); ok && br.Tok == token.GOTO {
		if t := js.resolve(br.Label.Name); t != br.Label.Name {
			br.Label = newID(t)
			js.changed = true
		}
		return
	}
	if lab, ok := st.(*ast.LabeledStmt); ok {
		js.redirectStmt(lab.Stmt)
		return
	}
	stmtLists(st, nil, func(l *[]ast.Stmt, _ follow) { js.redirect(*l) })
}

// countRefs counts the branch statements naming each label (afresh).
func (js *jumpSimplifier) countRefs(list []ast.Stmt) {
	js.refs = map[string]int{}
	js.countRefsIn(list)
}

func (js *jumpSimplifier) countRefsIn(list []ast.Stmt) {
	for _, st := range list {
		js.countRefsStmt(st)
	}
}

func (js *jumpSimplifier) countRefsStmt(st ast.Stmt) {
	if br, ok := st.(*ast.BranchStmt); ok {
		if br.Label != nil {
			js.refs[br.Label.Name]++
		}
		return
	}
	if lab, ok := st.(*ast.LabeledStmt); ok {
		js.countRefsStmt(lab.Stmt)
		return
	}
	stmtLists(st, nil, func(l *[]ast.Stmt, _ follow) { js.countRefsIn(*l) })
}

// reaches reports whether control falling into list[i] arrives at the label
// name: whether name labels list[i] or, past empty statements and the labels
// on them, the end of the list where after says so.
func reaches(list []ast.Stmt, i int, after follow, name string) bool {
	for ; i < len(list); i++ {
		switch x := list[i].(type) {
		case *ast.EmptyStmt:
			continue
		case *ast.LabeledStmt:
			if x.Label.Name == name {
				return true
			}
			if _, empty := x.Stmt.(*ast.EmptyStmt); empty {
				continue
			}
		}
		return false
	}
	return after != nil && after(name)
}

// leaves reports whether st never lets control reach the statement after it.
// A fallthrough is not counted: it must stay the last statement of its case,
// so nothing follows it to drop, and it may not move into an if arm.
func leaves(st ast.Stmt) bool {
	switch x := st.(type) {
	case *ast.BranchStmt:
		return x.Tok != token.FALLTHROUGH
	case *ast.ReturnStmt:
		return true
	case *ast.LabeledStmt:
		return leaves(x.Stmt)
	}
	return false
}

// declaresOrLabels reports whether st, at its own level, declares a name or
// holds a label (see movableOutOfBlock).
func declaresOrLabels(st ast.Stmt) bool {
	return !movableOutOfBlock([]ast.Stmt{st})
}

// rewriteList applies the rules to list, whose end continues where after
// says, and returns the new list.
func (js *jumpSimplifier) rewriteList(list []ast.Stmt, after follow) []ast.Stmt {
	out := list[:0:0]
	dead := false
	for i := 0; i < len(list); i++ {
		st := list[i]
		here := i
		next := func(name string) bool { return reaches(list, here+1, after, name) }
		stmtLists(st, next, func(l *[]ast.Stmt, f follow) { *l = js.rewriteList(*l, f) })

		st, labeled := js.dropUnusedLabels(st)
		if labeled {
			dead = false
		} else if _, empty := st.(*ast.EmptyStmt); empty {
			continue
		}
		// The last statement of a list stays where the dead run before it
		// holds a statement that is not a branch: it can be what makes a
		// function's body end in a terminating statement.
		if dead && (i < len(list)-1 || leaves(out[len(out)-1])) {
			switch x := st.(type) {
			case *ast.EmptyStmt:
				js.changed = true
				continue
			case *ast.BranchStmt:
				if x.Label != nil {
					js.refs[x.Label.Name]--
				}
				js.changed = true
				continue
			}
		}
		if br, ok := st.(*ast.BranchStmt); ok && br.Tok == token.GOTO && next(br.Label.Name) {
			js.refs[br.Label.Name]--
			js.changed = true
			continue
		}
		if ifs, ok := st.(*ast.IfStmt); ok {
			if t := js.invertIf(ifs, list, i, after); t > i {
				out = append(out, ifs)
				i = t
				continue
			}
		}
		out = append(out, st)
		if leaves(st) {
			dead = true
		}
	}
	return out
}

// dropUnusedLabels returns st without the labels on it that nothing names,
// and whether a label is left on it.
func (js *jumpSimplifier) dropUnusedLabels(st ast.Stmt) (ast.Stmt, bool) {
	lab, ok := st.(*ast.LabeledStmt)
	if !ok {
		return st, false
	}
	inner, labeled := js.dropUnusedLabels(lab.Stmt)
	if js.refs[lab.Label.Name] == 0 {
		js.changed = true
		return inner, labeled
	}
	lab.Stmt = inner
	return lab, true
}

// branches reports whether st holds a branch or return statement (outside
// function literals).
func branches(st ast.Stmt) bool {
	found := false
	ast.Inspect(st, func(n ast.Node) bool {
		switch n.(type) {
		case *ast.BranchStmt, *ast.ReturnStmt:
			found = true
		case *ast.FuncLit:
			return false
		}
		return !found
	})
	return found
}

// invertIf rewrites `if c { goto A }; S...; T; A:` (list[i] is the if, T
// always leaves, S declares no name, holds no label and no branch) into
// `if !c { S...; T }` and returns the index of T; it returns i, and changes
// nothing, when list[i] has another form. S holds no branch so that a run
// of exits to one label, `if c1 { goto A }; S1; if c2 { goto A }; ...`,
// is not nested one if into the next, a level per round: only its last if
// is inverted.
func (js *jumpSimplifier) invertIf(ifs *ast.IfStmt, list []ast.Stmt, i int, after follow) int {
	if ifs.Init != nil || ifs.Else != nil || len(ifs.Body.List) != 1 {
		return i
	}
	br, ok := ifs.Body.List[0].(*ast.BranchStmt)
	if !ok || br.Tok != token.GOTO {
		return i
	}
	t := i + 1
	for ; t < len(list); t++ {
		if declaresOrLabels(list[t]) {
			return i
		}
		if leaves(list[t]) {
			break
		}
		if branches(list[t]) {
			return i
		}
	}
	if t == len(list) || !reaches(list, t+1, after, br.Label.Name) {
		return i
	}
	js.refs[br.Label.Name]--
	js.changed = true
	ifs.Cond = invertCond(ifs.Cond)
	ifs.Body.List = append([]ast.Stmt{}, list[i+1:t+1]...)
	return t
}

// invertCond returns the negation of the condition c (see simplifyJumps).
func invertCond(c ast.Expr) ast.Expr {
	switch x := c.(type) {
	case *ast.ParenExpr:
		return invertCond(x.X)
	case *ast.UnaryExpr:
		if x.Op == token.NOT {
			return stripParens(x.X)
		}
	case *ast.BinaryExpr:
		switch x.Op {
		case token.EQL:
			return &ast.BinaryExpr{X: x.X, Op: token.NEQ, Y: x.Y}
		case token.NEQ:
			return &ast.BinaryExpr{X: x.X, Op: token.EQL, Y: x.Y}
		}
		return &ast.UnaryExpr{Op: token.NOT, X: &ast.ParenExpr{X: x}}
	}
	return &ast.UnaryExpr{Op: token.NOT, X: c}
}

func stripParens(e ast.Expr) ast.Expr {
	for {
		p, ok := e.(*ast.ParenExpr)
		if !ok {
			return e
		}
		e = p.X
	}
}

// attachLabels puts every label on an empty statement onto the statement
// after it in the same list, throughout body (function literals included).
func attachLabels(body *ast.BlockStmt) {
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BlockStmt:
			x.List = attachLabelsList(x.List)
		case *ast.CaseClause:
			x.Body = attachLabelsList(x.Body)
		case *ast.CommClause:
			x.Body = attachLabelsList(x.Body)
		}
		return true
	})
}

// attachLabelsList works from the end of list, so that a run of labels
// nests onto the statement after it (L1: L2: S).
func attachLabelsList(list []ast.Stmt) []ast.Stmt {
	n := len(list)
	for i := len(list) - 1; i >= 0; i-- {
		lab, ok := list[i].(*ast.LabeledStmt)
		if !ok || n == len(list) {
			n--
			list[n] = list[i]
			continue
		}
		if _, empty := lab.Stmt.(*ast.EmptyStmt); !empty {
			n--
			list[n] = list[i]
			continue
		}
		lab.Stmt = list[n]
		list[n] = lab
	}
	return list[n:]
}
