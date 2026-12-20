package codegen

import (
	"go/ast"
	"go/token"

	"github.com/goccy/wasm2go/internal/ssa"
)

// Memory64 bounds checks
//
// Where linear memory is a guarded reservation (guardedLinearMemory: 64-bit
// linux and darwin), every linear memory lives at the head of a reservation
// as long as its limit plus linearMemoryGuardBytes, and only the pages of
// the memory are accessible (see helpers/linearmem_guard.go). The limit is
// a constant of the translation (linearMemoryLimit): 4 GiB for wasm32, the
// declared maximum or Options.Memory64Max for memory64. memory.grow never
// passes it, and a reserved memory never moves. An access that lands past
// memory.size faults on an inaccessible page, and the entry points turn the
// fault into the trap. The generated code only has to keep every access
// inside the reservation:
//
//   - wasm32: nothing to do. The effective address is a u32 address plus a
//     u32 offset computed without wrapping, so it and the access's width
//     stay below 2^33 + 16, inside the reservation.
//   - memory64: `if uint64(base) >= limit { trap }`, a comparison with a
//     constant and a branch. The address is then below the limit, and its
//     static offset plus width, at most the guard, keeps the access inside;
//     a larger one compares the address with the reservation's end less
//     offset and width instead. A constant address needs no comparison
//     unless its access ends past the reservation, and then always traps.
//
// With Options.Memory64InstanceLimit each instance has a limit of its own,
// its maxMem, and a reservation only that long plus the guard: the checks
// compare with m.maxMem, loaded from the instance, instead of the constant,
// and a constant address whose access ends past the guard is compared with
// it too. Every argument below holds for that limit as for the constant: it
// is fixed for the instance's life and no memory outgrows it.
//
// A comparison is left out where one that always runs before it implies it
// (memGuardCoverage): an earlier check of the same root address proved
// root+lo below the limit, and an access at root+lo' with lo' >= lo whose
// offset and width end within the guard of that is inside the reservation
// too, whether or not the sums wrapped. In a loop, an access whose address
// advances by a constant each iteration leaves its comparison to the edges
// that enter the loop, and the guard pages catch the later iterations (see
// "Loop entry checks" in emit_memloop.go).
//
// Everywhere else memory is a Go allocation with nothing past it to fault
// on, and every memory64 access compares its whole byte range with
// memory.size (memBoundsTrapStmt). The generated code carries both forms,
// `if guardedLinearMemory { ... } else { ... }`, and the compiler keeps the
// one the build selects. Inline atomics take the same checks. The assembly
// bundle of amd64 and arm64 is compiled once for linux and serves every OS
// of its arch, so it carries the reserved form: on an amd64 or arm64 host
// whose memory is no reservation (windows, the BSDs), its accesses are
// kept below the limit but not below memory.size, and only a pure-Go build
// there takes the exact form.
//
// The checks of a function branch to one trap block at the end of its body
// (withMemTrapBlock) instead of each calling the trap: the trap never
// returns, and the empty loop after its call tells gc so, which keeps the
// cold path from saving and restoring what the accesses need. A call per
// check costs several percent on memory-heavy code.

// memPlan is memGuardCoverage's verdict on one access.
type memPlan struct {
	// resCovered: a check before it keeps it inside the reservation.
	resCovered bool
	// resLoopEntry: its loop's entry edges check its first address, and
	// the reservation's guard pages the others (see "Loop entry checks"
	// in emit_memloop.go).
	resLoopEntry bool
}

// memPlans is memGuardCoverage's plan of one function's checks.
type memPlans struct {
	access map[ssa.ValueID]memPlan
	// loops holds, by loop header, the checks of the edges that enter
	// the loop.
	loops map[ssa.BlockID]*memLoopEntry
}

// memAccessShape classifies v as a memory64 access the emitter renders
// inline — a plain load or store, or an atomic emitted inline — with its
// width and static offset.
func (em *ssaEmitter) memAccessShape(v *ssa.Value) (size, off uint64, atomic, ok bool) {
	if len(v.Args) == 0 {
		return 0, 0, false, false
	}
	if spec, sok := loadSpec(v); sok {
		return memElemSize(spec.elemType), uint64(v.AuxInt), false, true
	}
	if spec, sok := storeSpec(v); sok {
		return memElemSize(spec.elemType), uint64(v.AuxInt), false, true
	}
	if v.Op == ssa.OpAtomicCall {
		if spec, o, aok := em.atomicInlineAccess(v); aok {
			return memElemSize(spec.elemType), o, true, true
		}
	}
	return 0, 0, false, false
}

// memConstAddr returns the address v is when it is an i64 constant.
func memConstAddr(v *ssa.Value) (uint64, bool) {
	if c := ssaConstBase64(v); c != nil {
		return uint64(c.AuxInt), true
	}
	return 0, false
}

// memResExpr is the reservation's limit at a check: the constant every
// reservation of the module has, as a literal, or the instance's own limit,
// m.maxMem (Options.Memory64InstanceLimit).
func (em *ssaEmitter) memResExpr() ast.Expr {
	if em.t.memInstanceLimit() {
		return em.fieldRef("maxMem")
	}
	return uintLit(em.t.linearMemoryLimit())
}

// memConstExpr is a u64 constant operand of a check: small ones inline,
// large ones through the _consts table for the addressing-immediate
// reasons memOffsetExpr routes them there.
func (em *ssaEmitter) memConstExpr(c uint64) ast.Expr {
	if c >= largeConstThreshold && em.t != nil {
		return &ast.CallExpr{Fun: newID("uint64"), Args: []ast.Expr{em.constsIndexExpr(c)}}
	}
	return uintLit(c)
}

// memTrapLabel labels the block of a function that raises the
// out-of-bounds trap of its memory64 checks (see withMemTrapBlock). The
// emitters' own labels (L<N>, loop labels) never take this name.
const memTrapLabel = "trapMem"

// memTrapGoto is the branch of a check to the function's trap block.
func memTrapGoto() ast.Stmt {
	return &ast.BranchStmt{Tok: token.GOTO, Label: newID(memTrapLabel)}
}

// trapStmt is `if cond { goto trapMem }`.
func (em *ssaEmitter) trapStmt(cond ast.Expr) ast.Stmt {
	return &ast.IfStmt{Cond: cond, Body: &ast.BlockStmt{List: []ast.Stmt{memTrapGoto()}}}
}

// withMemTrapBlock closes the body of f with the block its checks branch
// to, when any does:
//
//	{
//		<body>
//	}
//	return // only in a function without results, which may end there
//	trapMem:
//		wasm_trap_memory_oob()
//		for {
//		}
//
// The body is nested in a block of its own so that no goto jumps over a
// declaration into the label's scope, wherever the emitters and the passes
// after them declare their variables.
func (em *ssaEmitter) withMemTrapBlock(f *ssa.Func, body *ast.BlockStmt) *ast.BlockStmt {
	used := false
	ast.Inspect(body, func(n ast.Node) bool {
		if used {
			return false
		}
		if b, ok := n.(*ast.BranchStmt); ok && b.Tok == token.GOTO && b.Label != nil && b.Label.Name == memTrapLabel {
			used = true
		}
		return true
	})
	if !used {
		return body
	}
	em.useHelper("wasm_trap_memory_oob")
	out := []ast.Stmt{body}
	if len(f.Sig.Results) == 0 {
		out = append(out, &ast.ReturnStmt{})
	}
	out = append(out,
		&ast.LabeledStmt{Label: newID(memTrapLabel), Stmt: &ast.ExprStmt{X: &ast.CallExpr{Fun: em.helperRef("wasm_trap_memory_oob")}}},
		&ast.ForStmt{Body: &ast.BlockStmt{}})
	return &ast.BlockStmt{List: out}
}

// memAccessGuard returns the statements that bound the memory64 access v
// before it runs, or nil for any other value (see "Memory64 bounds
// checks").
func (em *ssaEmitter) memAccessGuard(v *ssa.Value, emit func(*ssa.Value) (ast.Expr, error)) ([]ast.Stmt, error) {
	if !em.mem64 || em.t == nil {
		return nil, nil
	}
	size, off, _, ok := em.memAccessShape(v)
	if !ok {
		return nil, nil
	}
	exact, err := em.memBoundsTrapStmt(v, emit)
	if err != nil || exact == nil {
		return nil, err
	}
	res, err := em.memReservedGuard(v, size, off, em.memGuardPlan.access[v.ID], emit)
	if err != nil {
		return nil, err
	}
	guarded := em.helperRef("guardedLinearMemory")
	if res == nil {
		return []ast.Stmt{&ast.IfStmt{
			Cond: &ast.UnaryExpr{Op: token.NOT, X: guarded},
			Body: &ast.BlockStmt{List: []ast.Stmt{exact}},
		}}, nil
	}
	return []ast.Stmt{&ast.IfStmt{
		Cond: guarded,
		Body: &ast.BlockStmt{List: []ast.Stmt{res}},
		Else: &ast.BlockStmt{List: []ast.Stmt{exact}},
	}}, nil
}

// memReservedGuard is v's check where memory is a reservation: a
// comparison with the limit, or nothing (see "Memory64 bounds checks").
func (em *ssaEmitter) memReservedGuard(v *ssa.Value, size, off uint64, plan memPlan, emit func(*ssa.Value) (ast.Expr, error)) (ast.Stmt, error) {
	k := off + size
	limit := em.t.linearMemoryLimit()
	if c, ok := memConstAddr(v.Args[0]); ok {
		ea := c + off
		end := ea + size
		if ea < c || end < ea || end > limit+linearMemoryGuardBytes {
			// Past the reservation's end: no memory gets there.
			return em.trapStmt(newID("true")), nil
		}
		if em.t.memInstanceLimit() && end > linearMemoryGuardBytes {
			// Past the guard, the instance's reservation may end first:
			// end <= maxMem + guard.
			return em.trapStmt(&ast.BinaryExpr{X: em.memResExpr(), Op: token.LSS, Y: em.memConstExpr(end - linearMemoryGuardBytes)}), nil
		}
		// Inside the reservation: the memory, or a page that faults.
		return nil, nil
	}
	if plan.resCovered || plan.resLoopEntry {
		return nil, nil
	}
	base, err := emit(v.Args[0])
	if err != nil {
		return nil, err
	}
	a := &ast.CallExpr{Fun: newID("uint64"), Args: []ast.Expr{base}}
	switch {
	case k < off, k-linearMemoryGuardBytes > limit && k > linearMemoryGuardBytes:
		// off+size overflowed, or no address keeps the access within
		// the reservation.
		return em.trapStmt(newID("true")), nil
	case k <= linearMemoryGuardBytes:
		return em.trapStmt(&ast.BinaryExpr{X: a, Op: token.GEQ, Y: em.memResExpr()}), nil
	}
	// The access must end within the reservation: a+k <= limit+guard.
	if em.t.memInstanceLimit() {
		// maxMem < k-guard || a > maxMem-(k-guard), which cannot wrap.
		over := k - linearMemoryGuardBytes
		return em.trapStmt(&ast.BinaryExpr{
			X:  &ast.BinaryExpr{X: em.memResExpr(), Op: token.LSS, Y: em.memConstExpr(over)},
			Op: token.LOR,
			Y: &ast.BinaryExpr{
				X:  a,
				Op: token.GTR,
				Y:  &ast.BinaryExpr{X: em.memResExpr(), Op: token.SUB, Y: em.memConstExpr(over)},
			},
		}), nil
	}
	return em.trapStmt(&ast.BinaryExpr{X: a, Op: token.GTR, Y: uintLit(limit - (k - linearMemoryGuardBytes))}), nil
}

// memGuardSpan describes the bytes a memory64 access with a run-time
// address touches as root+lo .. root+hi: root is the address value with a
// small constant addend peeled off (lo, which the guest's add put there),
// hi is lo plus the static offset and the access width. ok is false for
// anything that is no such access, or whose span does not fit.
func (em *ssaEmitter) memGuardSpan(v *ssa.Value) (root ssa.ValueID, lo, hi uint64, ok bool) {
	size, off, _, ok := em.memAccessShape(v)
	if !ok || off >= 1<<32 {
		return 0, 0, 0, false
	}
	base := memPeelCopies(v.Args[0])
	if base == nil {
		return 0, 0, 0, false
	}
	if _, isConst := memConstAddr(base); isConst {
		return 0, 0, 0, false
	}
	if base.Op == ssa.OpAdd64 && len(base.Args) == 2 {
		for i, a := range base.Args {
			a = memPeelCopies(a)
			if a != nil && a.Op == ssa.OpConst64 && a.AuxInt >= 0 && a.AuxInt < 1<<31 {
				if x := base.Args[1-i]; x != nil {
					if _, xConst := memConstAddr(x); !xConst {
						return x.ID, uint64(a.AuxInt), uint64(a.AuxInt) + off + size, true
					}
				}
			}
		}
	}
	return base.ID, 0, off + size, true
}

// memGuardCoverage plans the reservation checks of f's memory64 accesses
// with a run-time address (see "Memory64 bounds checks").
//
// Every check of an access proves its address root+lo_u below the limit,
// which every reservation of the module has and no memory outgrows. An
// access on the same root with lo_v >= lo_u that a check dominates (an
// earlier value of its block, or any value of a dominating block) is then
// root+lo_u moved up by lo_v-lo_u, whether or not the sums wrapped, and
// stays inside the reservation when lo_v-lo_u plus its offset and width is
// at most the guard: it needs no check of its own.
//
// An access that no check covers may leave its check to its loop's entry
// edges (see "Loop entry checks" in emit_memloop.go). Once it has run, it
// covers the accesses after it as a check would.
//
// Functions with try regions keep every check.
func (em *ssaEmitter) memGuardCoverage(f *ssa.Func) memPlans {
	if !em.mem64 || em.t == nil || f.Entry == nil || len(f.TryRegions) > 0 {
		return memPlans{}
	}
	idom := ssa.Dominators(f)
	loopInfo := newMemLoopInfo(f, idom)
	loops := map[ssa.BlockID]*memLoopEntry{}
	children := map[ssa.BlockID][]*ssa.Block{}
	for _, b := range f.Blocks {
		if d := idom[b.ID]; d != nil && b != f.Entry {
			children[d.ID] = append(children[d.ID], b)
		}
	}
	plans := map[ssa.ValueID]memPlan{}
	reserved := map[ssa.ValueID][]uint64{} // lo of each check on the root
	var walk func(b *ssa.Block)
	walk = func(b *ssa.Block) {
		for _, v := range b.Values {
			root, lo, hi, ok := em.memGuardSpan(v)
			if !ok {
				continue
			}
			var plan memPlan
			for _, l := range reserved[root] {
				if lo >= l && lo-l+hi-lo <= linearMemoryGuardBytes {
					plan.resCovered = true
					break
				}
			}
			if !plan.resCovered {
				if l, s, ok := em.memStrideOf(loopInfo, v); ok {
					plan.resLoopEntry = true
					e := loops[l.header.ID]
					if e == nil {
						e = &memLoopEntry{entering: make([]bool, len(l.header.Preds))}
						for i, p := range l.header.Preds {
							e.entering[i] = !l.body[p.Block.ID]
						}
						loops[l.header.ID] = e
					}
					e.strides = append(e.strides, s)
				}
				reserved[root] = append(reserved[root], lo)
			}
			plans[v.ID] = plan
		}
		for _, c := range children[b.ID] {
			walk(c)
		}
		// Undo this block's additions: each of its accesses added at most
		// one entry to its root, and a root's last entries are this
		// block's.
		for _, v := range b.Values {
			root, _, _, ok := em.memGuardSpan(v)
			if ok && !plans[v.ID].resCovered {
				reserved[root] = reserved[root][:len(reserved[root])-1]
			}
		}
	}
	walk(f.Entry)
	return memPlans{access: plans, loops: loops}
}
