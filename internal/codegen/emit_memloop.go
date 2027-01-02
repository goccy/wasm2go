package codegen

import (
	"go/ast"
	"go/token"

	"github.com/goccy/wasm2go/internal/ssa"
)

// Loop entry checks
//
// Where linear memory is a guarded reservation (guardedLinearMemory), a
// memory64 access compares its address with the reservation's limit unless
// an earlier check covers it (see "Memory64 bounds checks" in
// emit_memguard.go). In a loop, an access whose address moves every
// iteration is covered by no earlier check and would compare on every
// iteration. The reservation's guard pages can take that comparison over
// after the first iteration.
//
// Take an access v in the innermost loop L with header h, whose address is,
// modulo 2^64,
//
//	A = s*iv + m1*t1 + ... + mn*tn + c
//
// where every ti is a value defined outside L, s, mi and c are constants,
// and iv is either absent or a phi of h that every back edge advances by
// a constant: the address then advances by a constant D each iteration,
// D = s*d modulo 2^64 for an advance d of iv. Let every such D be at most
// linearMemoryGuardBytes, let v's block dominate every latch of L, so that
// v runs in every iteration that goes around, and let v's static offset
// plus width, k, be at most linearMemoryGuardBytes.
//
//   - First iteration: each edge that enters L compares A, computed from
//     the values the loop starts with, with the limit, as v's own check
//     would. A passing comparison keeps the access inside the
//     reservation.
//   - Later iterations: an access of v that completed touched accessible
//     bytes only, all below the limit: A + k <= limit. The next
//     iteration's address is A + D, whose bytes end by limit + D, within
//     limit + linearMemoryGuardBytes, the end of the reservation. So
//     every byte the access touches is either accessible or on an
//     inaccessible page, and the fault on an inaccessible page is the trap
//     the comparison would have raised. The limit is a constant and a
//     reserved memory never shrinks or moves, so neither a call nor
//     memory.grow in the loop breaks this.
//
// The first iteration's comparison runs on the entry edge instead of at
// v. That is unobservable when, entering h, control reaches v on every
// path without leaving L, without a value that has a side effect (a
// store, a call, a helper that may trap, ...) and without going around a
// cycle: a failing comparison then traps where v would have trapped, with
// nothing in between that the guest or the host can tell apart. A load on
// the way may trap first in the original program, with the same trap. The
// step budget (Options.StepBudget), which counts at h, is the one
// exception: a step limit that would run out at h in the first iteration
// is reported as the trap instead.
//
// A completed access of v also proves A below the limit for the accesses
// it dominates, as a check does: memGuardCoverage keeps it as a covering
// check.

// memStride is how a number moves in a loop, such as the address of an
// access that the loop's entry edges check: it is scale*iv + terms + c,
// modulo 2^64.
type memStride struct {
	iv      *ssa.Value // the phi of the loop's header the number moves with, or nil
	scale   uint64     // iv's coefficient
	terms   []memTerm  // the number's other run-time terms, defined outside the loop
	c       uint64     // the number's constant term
	advance uint64     // the most the number moves in an iteration (memAdvance)
}

// memTerm is coef*v, a term of a linear address.
type memTerm struct {
	v    *ssa.Value
	coef uint64
}

// memLoopEntry is what the edges that enter one loop check.
type memLoopEntry struct {
	loop *memLoop
	// strides are the addresses that are compared in the first iteration, and
	// ranges those that are compared in all of them (see "Counted loops" in
	// emit_memcount.go).
	strides, ranges []memStride
}

// memLoop is a natural loop: its header, the blocks of its body (the
// header included), and the sources of its back edges.
type memLoop struct {
	header  *ssa.Block
	body    map[ssa.BlockID]bool
	latches []*ssa.Block
	count   *memCount // of a counted loop
}

// memLoopInfo answers the loop questions of "Loop entry checks" for one
// function.
type memLoopInfo struct {
	entry *ssa.Block
	idom  map[ssa.BlockID]*ssa.Block
	// innermost is the smallest loop each block of a loop belongs to.
	innermost map[ssa.BlockID]*memLoop
	// reached caches memReachedFirst's walk per loop header and block.
	reached map[[2]ssa.BlockID]bool
}

// newMemLoopInfo finds f's natural loops: one per header, the target of
// the back edges (an edge whose target dominates its source) into it.
func newMemLoopInfo(f *ssa.Func, idom map[ssa.BlockID]*ssa.Block) *memLoopInfo {
	li := &memLoopInfo{entry: f.Entry, idom: idom, innermost: map[ssa.BlockID]*memLoop{}, reached: map[[2]ssa.BlockID]bool{}}
	loops := map[ssa.BlockID]*memLoop{}
	var order []*memLoop
	for _, b := range f.Blocks {
		for _, e := range b.Succs {
			h := e.Block
			if !li.dominates(h, b) {
				continue
			}
			l := loops[h.ID]
			if l == nil {
				l = &memLoop{header: h, body: map[ssa.BlockID]bool{h.ID: true}}
				loops[h.ID] = l
				order = append(order, l)
			}
			l.latches = append(l.latches, b)
		}
	}
	for _, l := range order {
		// The body is every block that reaches a latch without passing
		// the header.
		work := append([]*ssa.Block(nil), l.latches...)
		for len(work) > 0 {
			b := work[len(work)-1]
			work = work[:len(work)-1]
			if l.body[b.ID] {
				continue
			}
			l.body[b.ID] = true
			for _, p := range b.Preds {
				work = append(work, p.Block)
			}
		}
		for id := range l.body {
			if in := li.innermost[id]; in == nil || len(l.body) < len(in.body) {
				li.innermost[id] = l
			}
		}
	}
	for _, l := range order {
		l.count = li.countOf(l)
	}
	return li
}

// dominates reports whether a dominates b.
func (li *memLoopInfo) dominates(a, b *ssa.Block) bool {
	for x := b; x != nil; {
		if x == a {
			return true
		}
		up := li.idom[x.ID]
		if up == x {
			return false
		}
		x = up
	}
	return false
}

// memStrideOf reports whether v, a plain memory64 access with a run-time
// address, is one whose loop's entry edges can check it, and how.
func (em *ssaEmitter) memStrideOf(li *memLoopInfo, v *ssa.Value) (*memLoop, memStride, bool) {
	size, off, atomic, ok := em.memAccessShape(v)
	if !ok || atomic || off+size < off || off+size > linearMemoryGuardBytes || em.t.accessesHaveLines() {
		return nil, memStride{}, false
	}
	b := v.Block
	if b == nil {
		return nil, memStride{}, false
	}
	l, s, ok := li.strideAt(b, v.Args[0], nil)
	if !ok || s.advance > linearMemoryGuardBytes || !li.reachedFirst(l, v) {
		return nil, memStride{}, false
	}
	return l, s, true
}

// strideAt returns how the value a, less the value sub unless it is nil, moves
// in the innermost loop around b, if b runs in every iteration.
func (li *memLoopInfo) strideAt(b *ssa.Block, a, sub *ssa.Value) (*memLoop, memStride, bool) {
	l := li.innermost[b.ID]
	if l == nil || l.header == li.entry {
		return nil, memStride{}, false
	}
	terms, c, ok := memLinear(a)
	if ok && sub != nil {
		var less []memTerm
		var k uint64
		less, k, ok = memLinear(sub)
		for _, t := range less {
			terms = append(terms, memTerm{v: t.v, coef: -t.coef})
		}
		c -= k
	}
	if !ok {
		return nil, memStride{}, false
	}
	s := memStride{c: c}
	for _, t := range terms {
		if t.v.Op == ssa.OpPhi && t.v.Block == l.header {
			if s.iv != nil {
				return nil, memStride{}, false
			}
			s.iv, s.scale = t.v, t.coef
			continue
		}
		if t.v.Block == nil || l.body[t.v.Block.ID] {
			return nil, memStride{}, false
		}
		s.terms = append(s.terms, t)
	}
	if s.iv == nil && len(s.terms) == 0 {
		return nil, memStride{}, false // a constant address: checked as such
	}
	if s.iv != nil {
		if s.advance, ok = memAdvance(l, s.iv, s.scale); !ok {
			return nil, memStride{}, false
		}
	}
	for _, latch := range l.latches {
		if !li.dominates(b, latch) {
			return nil, memStride{}, false
		}
	}
	return l, s, true
}

// memLinearDepth bounds how deep memLinear looks into an address's
// arithmetic; what lies deeper is a term of its own.
const memLinearDepth = 6

// memLinear writes the integer a as a linear combination of run-time
// terms plus a constant, modulo 2^64 (or 2^32, of an i32), through copies,
// additions, subtractions of a constant, and multiplications and left shifts
// by a constant. Terms of one value are merged; terms whose coefficient is 0
// are dropped. ok is false for a malformed value (a missing operand).
func memLinear(a *ssa.Value) (terms []memTerm, c uint64, ok bool) {
	ok = true
	var walk func(a *ssa.Value, coef uint64, depth int)
	walk = func(a *ssa.Value, coef uint64, depth int) {
		a = memPeelCopies(a)
		if a == nil {
			ok = false
			return
		}
		if k, isConst := memConst64(a); isConst {
			c += coef * k
			return
		}
		if depth < memLinearDepth && len(a.Args) == 2 {
			x, y := a.Args[0], a.Args[1]
			switch a.Op {
			case ssa.OpAdd64, ssa.OpAdd32:
				walk(x, coef, depth+1)
				walk(y, coef, depth+1)
				return
			case ssa.OpSub64, ssa.OpSub32:
				if k, isConst := memConst64(y); isConst {
					walk(x, coef, depth+1)
					c -= coef * k
					return
				}
			case ssa.OpShl64:
				if k, isConst := memConst64(y); isConst {
					walk(x, coef<<(k&63), depth+1)
					return
				}
			case ssa.OpMul64:
				if k, isConst := memConst64(y); isConst {
					walk(x, coef*k, depth+1)
					return
				}
				if k, isConst := memConst64(x); isConst {
					walk(y, coef*k, depth+1)
					return
				}
			}
		}
		for i := range terms {
			if terms[i].v == a {
				terms[i].coef += coef
				return
			}
		}
		terms = append(terms, memTerm{v: a, coef: coef})
	}
	walk(a, 1, 0)
	if !ok {
		return nil, 0, false
	}
	out := terms[:0]
	for _, t := range terms {
		if t.coef != 0 {
			out = append(out, t)
		}
	}
	return out, c, true
}

// memPeelCopies is v past its copies.
func memPeelCopies(v *ssa.Value) *ssa.Value {
	for v != nil && v.Op == ssa.OpCopy && len(v.Args) == 1 {
		v = v.Args[0]
	}
	return v
}

// memConst64 is the value of an integer constant (past copies).
func memConst64(v *ssa.Value) (uint64, bool) {
	v = memPeelCopies(v)
	if v != nil && (v.Op == ssa.OpConst64 || v.Op == ssa.OpConst32) {
		return uint64(v.AuxInt), true
	}
	return 0, false
}

// memAdvance returns the largest scale*d, modulo 2^64, if every back edge of l
// gives the phi iv of l's header iv + d for a constant d: an address
// scale*iv + ... then advances by at most that much each iteration.
func memAdvance(l *memLoop, iv *ssa.Value, scale uint64) (most uint64, ok bool) {
	h := l.header
	if len(iv.Args) != len(h.Preds) {
		return 0, false
	}
	for i, p := range h.Preds {
		if !l.body[p.Block.ID] {
			continue // an entry edge
		}
		terms, d, ok := memLinear(iv.Args[i])
		if !ok || len(terms) != 1 || terms[0].v != iv || terms[0].coef != 1 {
			return 0, false
		}
		most = max(most, scale*d)
	}
	return most, true
}

// reachedFirst reports whether, entering l's header, control reaches v on
// every path without leaving l, without a value with a side effect and
// without going around a cycle (see "Loop entry checks").
func (li *memLoopInfo) reachedFirst(l *memLoop, v *ssa.Value) bool {
	b := v.Block
	for _, w := range b.Values {
		if w == v {
			break
		}
		if w.HasSideEffect() {
			return false
		}
	}
	return li.startReachedFirst(l, b)
}

// startReachedFirst is reachedFirst for the start of the block b.
func (li *memLoopInfo) startReachedFirst(l *memLoop, b *ssa.Block) bool {
	key := [2]ssa.BlockID{l.header.ID, b.ID}
	if r, ok := li.reached[key]; ok {
		return r
	}
	const (
		visiting = 1
		visited  = 2
	)
	state := map[ssa.BlockID]int{}
	var walk func(x *ssa.Block) bool
	walk = func(x *ssa.Block) bool {
		if x == b {
			return true
		}
		switch state[x.ID] {
		case visiting:
			return false // a cycle
		case visited:
			return true
		}
		if !l.body[x.ID] || len(x.Succs) == 0 {
			return false
		}
		switch x.Kind {
		case ssa.BlockPlain, ssa.BlockIf, ssa.BlockBrTable:
		default:
			return false
		}
		for _, w := range x.Values {
			if w.HasSideEffect() {
				return false
			}
		}
		state[x.ID] = visiting
		for _, e := range x.Succs {
			if e.Block == l.header || !walk(e.Block) {
				return false
			}
		}
		state[x.ID] = visited
		return true
	}
	r := b == l.header || walk(l.header)
	li.reached[key] = r
	return r
}

// memLoopEntryGuards returns the checks the pred→succ edge carries when it
// enters a loop (see "Loop entry checks"). They go before the edge's phi
// copies, whose right-hand sides they read: the values the loop starts
// with.
func (em *ssaEmitter) memLoopEntryGuards(pred, succ *ssa.Block, predIdx int, emitExpr func(*ssa.Value) (ast.Expr, error)) ([]ast.Stmt, error) {
	entry := em.memGuardPlan.loops[succ.ID]
	if entry == nil || entry.loop.body[pred.ID] {
		return nil, nil
	}
	guards, err := em.memRangeGuards(entry, predIdx, emitExpr)
	if err != nil {
		return nil, err
	}
	for _, s := range entry.strides {
		first, _, _, err := em.memEntryValue(s, predIdx, emitExpr)
		if err != nil {
			return nil, err
		}
		guards = append(guards, em.trapStmt(&ast.BinaryExpr{X: first, Op: token.GEQ, Y: em.memResExpr()}, "memoryOutOfBounds"))
	}
	if len(guards) == 0 {
		return nil, nil
	}
	return []ast.Stmt{&ast.IfStmt{Cond: em.guardedRef(), Body: &ast.BlockStmt{List: guards}}}, nil
}

// memEntryValue returns s in the loop's first iteration after the header's
// predecessor edge predIdx: its value too, where that is known.
func (em *ssaEmitter) memEntryValue(s memStride, predIdx int, emitExpr func(*ssa.Value) (ast.Expr, error)) (first ast.Expr, c uint64, known bool, err error) {
	c = s.c
	terms := s.terms
	if s.iv != nil {
		terms = append([]memTerm{{v: s.iv.Args[predIdx], coef: s.scale}}, terms...)
	}
	for _, t := range terms {
		if k, ok := memConst64(t.v); ok {
			c += t.coef * k
			continue
		}
		e, err := emitExpr(t.v)
		if err != nil {
			return nil, 0, false, err
		}
		var x ast.Expr = &ast.CallExpr{Fun: newID("uint64"), Args: []ast.Expr{e}}
		if t.coef != 1 {
			x = &ast.BinaryExpr{X: x, Op: token.MUL, Y: uintLit(t.coef)}
		}
		if first != nil {
			x = &ast.BinaryExpr{X: first, Op: token.ADD, Y: x}
		}
		first = x
	}
	switch {
	case first == nil:
		return em.memConstExpr(c), c, true, nil
	case c != 0:
		first = &ast.BinaryExpr{X: first, Op: token.ADD, Y: em.memConstExpr(c)}
	}
	return first, c, false, nil
}
