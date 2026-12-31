package codegen

import (
	"cmp"
	"go/ast"
	"go/token"
	"slices"
)

// shareVars gives two variables of a function body one name where the body
// copies one to the other and never needs the values of both at a time. The
// emitters give every value a variable of its own, so an edge into a merge or
// back to a loop is a list of copies,
//
//	v7 = v20
//	v8 = v21
//	goto L3
//
// and in most of them the source is not needed any more. With one name for
// both the copy goes, and often the block that held only copies.
//
// It works on the statements that are printed, not on the SSA they come from:
// whatever form an emitter gave a value, the reads and the writes of its
// variable are what counts. A variable occupies the points of the body at which
// its value may still be read, and those right after its writes. Two variables
// that occupy no common point cannot disturb each other, however often each is
// written.
//
// A variable takes part when the body declares it once, at the top level and
// without a value, and nothing reads the zero value it then has. A body with a
// statement whose flow is not modelled is left as it is.
func shareVars(body *ast.BlockStmt) {
	vars := map[string]int{}
	var names, types []string
	for _, st := range body.List {
		if name, typ, ok := plainVarDecl(st); ok {
			if _, again := vars[name]; again {
				continue
			}
			vars[name] = len(names)
			names = append(names, name)
			types = append(types, typeKey(typ))
		}
	}
	flow := &varFlow{vars: vars, uses: make([][]varUse, len(names)), labels: map[string]int{}}
	flow.start()
	if !flow.list(body.List) || !flow.connect() {
		return
	}

	occupied := make([]points, len(names))
	of := make([]int, len(names)) // the variable that stands for each one
	for v := range names {
		of[v] = v
	}
	for _, c := range flow.copies {
		for _, v := range []int{c.to, c.from} {
			if occupied[v] == nil && types[v] != "" {
				spans, ok := flow.spans(v)
				if !ok {
					types[v] = "" // left alone
				}
				occupied[v] = points{spans}
			}
		}
	}
	find := func(v int) int {
		for of[v] != v {
			of[v] = of[of[v]]
			v = of[v]
		}
		return v
	}
	shared := false
	met := map[[2]int]bool{} // sets only grow: two that met once always meet
	for _, c := range flow.copies {
		x, y := find(c.to), find(c.from)
		pair := [2]int{min(x, y), max(x, y)}
		if x == y || types[x] == "" || types[x] != types[y] || met[pair] {
			continue
		}
		if occupied[x].meet(occupied[y]) {
			met[pair] = true
			continue
		}
		// The larger set keeps its number, and with it the pairs it is in.
		if len(occupied[x][0]) < len(occupied[y][0]) {
			x, y = y, x
		}
		of[y] = x
		// The first declaration remains: what follows the other one follows it too.
		if vars[names[y]] < vars[names[x]] {
			names[x] = names[y]
		}
		occupied[x] = occupied[x].with(occupied[y])
		occupied[y] = nil
		shared = true
	}
	if !shared {
		return
	}
	renamed := func(name string) string {
		if v, ok := vars[name]; ok {
			return names[find(v)]
		}
		return name
	}
	body.List = slices.DeleteFunc(body.List, func(st ast.Stmt) bool {
		name, _, ok := plainVarDecl(st)
		if !ok {
			name, ok = blankUse(st)
		}
		return ok && renamed(name) != name
	})
	inspectVarIdents(body, func(id *ast.Ident) { id.Name = renamed(id.Name) })
	dropSelfCopies(body)
}

// dropSelfCopies removes each `x = x` in body.
func dropSelfCopies(body *ast.BlockStmt) {
	ast.Inspect(body, func(n ast.Node) bool {
		var list *[]ast.Stmt
		switch x := n.(type) {
		case *ast.BlockStmt:
			list = &x.List
		case *ast.CaseClause:
			list = &x.Body
		default:
			return true
		}
		*list = slices.DeleteFunc(*list, func(st ast.Stmt) bool {
			to, from, ok := copyOf(st)
			return ok && to == from
		})
		return true
	})
}

// copyOf returns the variables of a statement `to = from`.
func copyOf(st ast.Stmt) (to, from string, ok bool) {
	a, isAssign := st.(*ast.AssignStmt)
	if !isAssign || a.Tok != token.ASSIGN || len(a.Lhs) != 1 || len(a.Rhs) != 1 {
		return "", "", false
	}
	l, okL := a.Lhs[0].(*ast.Ident)
	r, okR := a.Rhs[0].(*ast.Ident)
	if !okL || !okR {
		return "", "", false
	}
	return l.Name, r.Name, true
}

// varFlow is the control flow of a body: blocks of steps that run one after the
// other, numbered in the order of the text. Step i reads at the point 2i and
// writes at 2i+1.
type varFlow struct {
	vars   map[string]int // the variables by name
	uses   [][]varUse     // of each variable, in the order of the steps
	copies []varCopy
	steps  int // so far
	blocks []flowBlock
	labels map[string]int // the block of each label
	gotos  []flowGoto
	loops  []*flowTarget // the statements around the current one that break or continue leave
	label  string        // of the statement that comes next
}

type (
	varUse struct {
		block, step int
		read, write bool
		declaration bool
	}
	varCopy   struct{ to, from int }
	flowBlock struct {
		first, last int // steps
		preds       []int
	}
	flowGoto struct {
		from  int
		label string
	}
	flowTarget struct {
		label             string
		loop              bool
		breaks, continues []int
	}
)

// start begins a block that runs after the blocks preds.
func (f *varFlow) start(preds ...int) int {
	f.blocks = append(f.blocks, flowBlock{first: f.steps, last: f.steps, preds: preds})
	f.steps++
	return len(f.blocks) - 1
}

func (f *varFlow) current() int { return len(f.blocks) - 1 }

// step adds a step to the current block.
func (f *varFlow) step() int {
	f.blocks[f.current()].last = f.steps
	f.steps++
	return f.steps - 1
}

func (f *varFlow) use(name string, step int, read, write, declaration bool) {
	v, ok := f.vars[name]
	if !ok {
		return
	}
	if n := len(f.uses[v]); n > 0 && f.uses[v][n-1].step == step {
		u := &f.uses[v][n-1]
		u.read, u.write = u.read || read, u.write || write
		return
	}
	f.uses[v] = append(f.uses[v], varUse{f.current(), step, read, write, declaration})
}

// reads records what the expressions read in step. It reports whether they do
// no more than that with the variables.
func (f *varFlow) reads(step int, exprs ...ast.Expr) bool {
	ok := true
	for _, e := range exprs {
		if e == nil {
			continue
		}
		ast.Inspect(e, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncLit, *ast.KeyValueExpr:
				ok = false
			case *ast.UnaryExpr:
				ok = ok && x.Op != token.AND
			}
			return ok
		})
		inspectVarIdents(e, func(id *ast.Ident) { f.use(id.Name, step, true, false, false) })
	}
	return ok
}

func (f *varFlow) list(list []ast.Stmt) bool {
	for _, st := range list {
		if !f.stmt(st) {
			return false
		}
	}
	return true
}

// stmt adds a statement, and reports whether its flow is modelled.
func (f *varFlow) stmt(st ast.Stmt) bool {
	label := f.label
	f.label = ""
	switch x := st.(type) {
	case nil, *ast.EmptyStmt:
		return true
	case *ast.BlockStmt:
		return f.list(x.List)
	case *ast.ExprStmt:
		return f.reads(f.step(), x.X)
	case *ast.IncDecStmt:
		s := f.step()
		if id, ok := x.X.(*ast.Ident); ok {
			f.use(id.Name, s, true, true, false)
			return true
		}
		return f.reads(s, x.X)
	case *ast.DeclStmt:
		if name, _, ok := plainVarDecl(st); ok {
			f.use(name, f.step(), false, true, true)
			return true
		}
		return false
	case *ast.AssignStmt:
		return f.assign(x)
	case *ast.ReturnStmt:
		ok := f.reads(f.step(), x.Results...)
		f.start()
		return ok
	case *ast.LabeledStmt:
		f.labels[x.Label.Name] = f.start(f.current())
		f.label = x.Label.Name
		return f.stmt(x.Stmt)
	case *ast.BranchStmt:
		return f.branch(x)
	case *ast.IfStmt:
		if !f.stmt(x.Init) || !f.reads(f.step(), x.Cond) {
			return false
		}
		cond := f.current()
		f.start(cond)
		if !f.list(x.Body.List) {
			return false
		}
		then := f.current()
		f.start(cond)
		if x.Else != nil && !f.stmt(x.Else) {
			return false
		}
		f.start(then, f.current())
		return true
	case *ast.ForStmt:
		if !f.stmt(x.Init) {
			return false
		}
		head := f.start(f.current())
		if !f.reads(f.step(), x.Cond) {
			return false
		}
		target := &flowTarget{label: label, loop: true}
		f.loops = append(f.loops, target)
		f.start(head)
		if !f.list(x.Body.List) {
			return false
		}
		f.loops = f.loops[:len(f.loops)-1]
		f.start(append(target.continues, f.current())...)
		if !f.stmt(x.Post) {
			return false
		}
		f.blocks[head].preds = append(f.blocks[head].preds, f.current())
		if x.Cond != nil {
			target.breaks = append(target.breaks, head)
		}
		f.start(target.breaks...)
		return true
	case *ast.SwitchStmt:
		return f.switchStmt(x, label)
	}
	return false
}

func (f *varFlow) assign(x *ast.AssignStmt) bool {
	if _, ok := blankUse(x); ok {
		return true // reads nothing: it keeps the variable legal
	}
	s := f.step()
	if !f.reads(s, x.Rhs...) {
		return false
	}
	for _, l := range x.Lhs {
		if id, ok := l.(*ast.Ident); ok {
			if _, isVar := f.vars[id.Name]; isVar && x.Tok == token.DEFINE {
				return false
			}
			f.use(id.Name, s, x.Tok != token.ASSIGN && x.Tok != token.DEFINE, true, false)
		} else if !f.reads(s, l) {
			return false
		}
	}
	if to, from, ok := copyOf(x); ok {
		t, okT := f.vars[to]
		fr, okF := f.vars[from]
		if okT && okF {
			f.copies = append(f.copies, varCopy{t, fr})
		}
	}
	return true
}

func (f *varFlow) branch(x *ast.BranchStmt) bool {
	from := f.current()
	switch x.Tok {
	case token.GOTO:
		f.gotos = append(f.gotos, flowGoto{from, x.Label.Name})
	case token.BREAK, token.CONTINUE:
		i := len(f.loops) - 1
		for i >= 0 && (x.Label != nil && f.loops[i].label != x.Label.Name || x.Tok == token.CONTINUE && !f.loops[i].loop) {
			i--
		}
		if i < 0 {
			return false
		}
		if x.Tok == token.BREAK {
			f.loops[i].breaks = append(f.loops[i].breaks, from)
		} else {
			f.loops[i].continues = append(f.loops[i].continues, from)
		}
	default:
		return false
	}
	f.start()
	return true
}

func (f *varFlow) switchStmt(x *ast.SwitchStmt, label string) bool {
	if !f.stmt(x.Init) || !f.reads(f.step(), x.Tag) {
		return false
	}
	hasDefault := false
	for _, c := range x.Body.List {
		c := c.(*ast.CaseClause)
		hasDefault = hasDefault || c.List == nil
		if !f.reads(f.step(), c.List...) {
			return false
		}
	}
	head := f.current()
	target := &flowTarget{label: label}
	f.loops = append(f.loops, target)
	for _, c := range x.Body.List {
		f.start(head)
		if !f.list(c.(*ast.CaseClause).Body) {
			return false
		}
		target.breaks = append(target.breaks, f.current())
	}
	f.loops = f.loops[:len(f.loops)-1]
	if !hasDefault {
		target.breaks = append(target.breaks, head)
	}
	f.start(target.breaks...)
	return true
}

// connect adds the edges of the gotos.
func (f *varFlow) connect() bool {
	for _, g := range f.gotos {
		to, ok := f.labels[g.label]
		if !ok {
			return false
		}
		f.blocks[to].preds = append(f.blocks[to].preds, g.from)
	}
	return true
}

// span is a run of points, both ends included.
type span struct{ from, to int }

// spans returns the points v occupies, in order, and false when the value of
// its declaration is read.
func (f *varFlow) spans(v int) ([]span, bool) {
	uses := f.uses[v]
	if slices.ContainsFunc(uses[1:], func(u varUse) bool { return u.declaration }) {
		return nil, false // a nested scope has another variable of this name
	}
	// The uses in each block, and the blocks at whose end the value is needed.
	inBlock := map[int][]varUse{}
	for len(uses) > 0 {
		n := 1
		for n < len(uses) && uses[n].block == uses[0].block {
			n++
		}
		inBlock[uses[0].block] = uses[:n]
		uses = uses[n:]
	}
	needed := map[int]bool{}
	var pending []int
	for b, u := range inBlock {
		if u[0].read {
			pending = append(pending, f.blocks[b].preds...)
		}
	}
	for len(pending) > 0 {
		b := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if needed[b] {
			continue
		}
		needed[b] = true
		if len(inBlock[b]) == 0 {
			pending = append(pending, f.blocks[b].preds...)
		}
	}

	var out []span
	for b := range needed {
		if len(inBlock[b]) == 0 {
			out = append(out, span{2 * f.blocks[b].first, 2*f.blocks[b].last + 1})
		}
	}
	for b, u := range inBlock {
		live, to := needed[b], 2*f.blocks[b].last+1
		for i := len(u) - 1; i >= 0; i-- {
			if u[i].write {
				at := 2*u[i].step + 1
				if !live {
					to = at
				} else if u[i].declaration {
					return nil, false
				}
				out = append(out, span{at, to})
				live = false
			}
			if u[i].read && !live {
				live, to = true, 2*u[i].step
			}
		}
		if live {
			out = append(out, span{2 * f.blocks[b].first, to})
		}
	}
	slices.SortFunc(out, func(a, b span) int { return cmp.Compare(a.from, b.from) })
	return joined(out), true
}

// joined joins the spans of a sorted list that touch.
func joined(list []span) []span {
	out := list[:0]
	for _, s := range list {
		if n := len(out); n > 0 && s.from <= out[n-1].to+1 {
			out[n-1].to = max(out[n-1].to, s.to)
			continue
		}
		out = append(out, s)
	}
	return out
}

// points is a set of points, in lists of spans of which each is more than twice
// as long as the next: a large merge joins its variables one by one, and must
// not go through the whole set for each.
type points [][]span

func (p points) meet(q points) bool {
	for _, a := range p {
		for _, b := range q {
			if overlap(a, b) {
				return true
			}
		}
	}
	return false
}

// with returns the union of p and q, which have no point in common.
func (p points) with(q points) points {
	all := slices.Concat(p, q)
	slices.SortFunc(all, func(a, b []span) int { return cmp.Compare(len(b), len(a)) })
	for i := len(all) - 1; i > 0; i-- {
		if len(all[i-1]) <= 2*len(all[i]) {
			all[i-1] = merged(all[i-1], all[i])
			all = slices.Delete(all, i, i+1)
		}
	}
	return all
}

func overlap(a, b []span) bool {
	if len(a) < len(b) {
		a, b = b, a
	}
	for _, s := range b {
		// The first span of a that does not end before s.
		i, _ := slices.BinarySearchFunc(a, s.from, func(t span, from int) int { return cmp.Compare(t.to, from) })
		if i < len(a) && a[i].from <= s.to {
			return true
		}
		a = a[i:]
	}
	return false
}

func merged(a, b []span) []span {
	out := make([]span, 0, len(a)+len(b))
	for len(a) > 0 && len(b) > 0 {
		if a[0].from < b[0].from {
			out, a = append(out, a[0]), a[1:]
		} else {
			out, b = append(out, b[0]), b[1:]
		}
	}
	return joined(append(append(out, a...), b...))
}
