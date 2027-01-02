package codegen

import (
	"go/ast"
	"go/token"
	"math/bits"
	"slices"

	"github.com/goccy/wasm2go/internal/ssa"
)

// Memory64 bounds checks
//
// Where linear memory is a guarded reservation (guardedLinearMemory: 64-bit
// linux, darwin and windows), every linear memory lives at the head of one
// as long as its limit plus linearMemoryGuardBytes, and only the pages of
// the memory are accessible (see helpers/linearmem_guard.go). The limit is
// a constant of the translation (linearMemoryLimit): for memory64 the
// declared maximum, unless it is above 2^47 bytes, and 4 GiB for such a
// memory, one without a maximum and wasm32. memory.grow never passes it,
// and a reserved memory never moves. An access that lands past memory.size
// faults on an inaccessible page, and the entry points turn the fault into
// the trap. The generated code only has to keep every access inside the
// reservation:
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
// "Loop entry checks" in emit_memloop.go), or those edges compare the
// addresses of all iterations (see "Counted loops" in emit_memcount.go).
//
// Everywhere else memory is a Go allocation with nothing past it to fault
// on, and every memory64 access compares its whole byte range with
// memory.size (memExactBound). Such a comparison is left out where the
// ones that always run before it imply it (memGuardCoverage): each earlier
// check of the same root proved its bytes root+lo .. root+hi inside
// memory.size, which never shrinks while the instance's code runs. Two
// such starts differ by less than 2^31 and both lie in 0 .. memory.size,
// so neither is the other wrapped around 2^64, and as memory is one range
// every byte between two proven spans is inside it too: the checks prove
// root+min(lo) .. root+max(hi), and an access whose span lies within it
// needs no comparison of its own. Likewise an access at a constant address
// needs none when one before it ends no earlier.
//
// An access carries both forms in the condition of one statement,
//
//	if guardedLinearMemory && <reserved> || !guardedLinearMemory && <exact> {
//
// and guardedLinearMemory is a constant, so the compiler keeps the
// comparison the build's memory needs (memAccessGuard). The checks are
// written out rather than calls of a helper for gc to inline: gc builds
// debug information for every inlined call, which in a function of tens of
// thousands of checks doubled its memory and its time. Inline atomics take
// the same checks. The assembly bundle of amd64 and arm64 is compiled once,
// for linux, so it carries the reserved form, and a memory64 module's is
// built only where memory is a reservation: an amd64 or arm64 host without
// one (the BSDs) builds the Go bodies, which take the exact form there (see
// internal/asmhost).
//
// No check branches to a block that the function's other checks share: gc
// places the phis of a large function without pruning dead ones, and such
// a block would take a phi of every variable of the function, with an
// argument per check.

// memPlan is memGuardCoverage's verdict on one access.
type memPlan struct {
	// resCovered: a check before it keeps it inside the reservation.
	resCovered bool
	// resLoopEntry: its loop's entry edges check its first address, and
	// the reservation's guard pages the others (see "Loop entry checks"
	// in emit_memloop.go), or those edges check all its addresses (see
	// "Counted loops" in emit_memcount.go).
	resLoopEntry bool
	// exactCovered: a check before it keeps it inside memory.size.
	exactCovered bool
	// resDown: how far below its address is another one that its check keeps
	// below the limit too (memLowerRoots).
	resDown uint64
}

// memSpan is the bytes root+lo .. root+hi of an access (memGuardSpan).
type memSpan struct{ lo, hi uint64 }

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
		return spec.elemType.size, uint64(v.AuxInt), false, true
	}
	if spec, sok := storeSpec(v); sok {
		return spec.elemType.size, uint64(v.AuxInt), false, true
	}
	if v.Op == ssa.OpAtomicCall {
		if spec, o, aok := em.atomicInlineAccess(v); aok {
			return spec.elemType.size, o, true, true
		}
	}
	if v.Op == ssa.OpSimdMemCall && em.vectorTests {
		// The widest one: a test never depends on a few bytes more.
		off, ok := memConst64(v.Args[1])
		return 16, off, false, ok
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

// trapStmt is a check that raises the trap of value typ, one of
// trapTypeNames, where it fails:
//
//	if cond {
//		panic(oob{})
//	}
//
// It panics with the value the trap's helper panics with. A package of
// function bodies in the multi-package layout has a name of its own for
// base's type (memGuardDecls), as it has for guardedLinearMemory
// (guardedRef). gc knows that panic does not return: nothing after the check
// runs on this path, so the cold path keeps none of the values the accesses
// need alive, and it ends in no epilogue, which in the middle of the
// function would add two entries to the function's table of stack pointer
// deltas. A panic also costs the inliner next to nothing, where the call of
// a helper costs most of what it allows a function to have. In the assembly
// bundle the trap blocks of a function are one stub for each type (see
// memtrap.go in internal/gcasm).
func (em *ssaEmitter) trapStmt(cond ast.Expr, typ string) ast.Stmt {
	value := em.helperRef(typ)
	if em.t != nil && em.t.multiPackage && em.t.currentChunk >= 0 {
		value = newID(trapTypeNames[typ])
	}
	return &ast.IfStmt{Cond: cond, Body: &ast.BlockStmt{List: []ast.Stmt{
		&ast.ExprStmt{X: &ast.CallExpr{Fun: newID("panic"), Args: []ast.Expr{&ast.CompositeLit{Type: value}}}},
	}}}
}

// trapTypeNames are the names a body package has for the types of the trap
// values.
var trapTypeNames = map[string]string{
	"memoryOutOfBounds": "oob",
	"unalignedAtomic":   "una",
}

// memAccessGuard returns the statements that bound the memory64 access v
// before it runs, or nil for any other value (see "Memory64 bounds
// checks"). Both forms' conditions make one statement,
//
//	if guardedLinearMemory && <reserved> || !guardedLinearMemory && <exact> {
//		<trap> // trapStmt
//	}
//
// of which the compiler keeps the side the build's constant selects.
func (em *ssaEmitter) memAccessGuard(v *ssa.Value, emit func(*ssa.Value) (ast.Expr, error)) ([]ast.Stmt, error) {
	if !em.mem64 || em.t == nil {
		return nil, nil
	}
	size, off, _, ok := em.memAccessShape(v)
	if !ok {
		return nil, nil
	}
	plan := em.memGuardPlan.access[v.ID]
	// Each form's condition: the access is out of bounds, or nil where
	// the form needs no comparison.
	var exact ast.Expr
	if !plan.exactCovered {
		var err error
		if exact, err = em.memExactBound(v, emit); err != nil {
			return nil, err
		}
	}
	res, err := em.memReservedBound(v, size, off, plan, emit)
	if err != nil {
		return nil, err
	}
	var cond ast.Expr
	if res != nil {
		cond = &ast.BinaryExpr{X: em.guardedRef(), Op: token.LAND, Y: res}
	}
	if exact != nil {
		e := &ast.BinaryExpr{X: &ast.UnaryExpr{Op: token.NOT, X: em.guardedRef()}, Op: token.LAND, Y: exact}
		if cond != nil {
			cond = &ast.BinaryExpr{X: cond, Op: token.LOR, Y: e}
		} else {
			cond = e
		}
	}
	if cond == nil {
		return nil, nil
	}
	return []ast.Stmt{em.trapStmt(cond, "memoryOutOfBounds")}, nil
}

// guardedRef names the constant guardedLinearMemory as a check tests it.
// A package of function bodies in the multi-package layout has a constant
// of its own equal to base's, guarded (memGuardDecls): the name is in
// nearly every check, and base.GuardedLinearMemory spelled out each time
// was a twentieth of a large module's source.
func (em *ssaEmitter) guardedRef() ast.Expr {
	if em.t.multiPackage && em.t.currentChunk >= 0 {
		return newID("guarded")
	}
	return em.helperRef("guardedLinearMemory")
}

// memGuardDecls declares the names a body package's checks use for
// base's: guarded (guardedRef) and those of the trap values' types
// (trapTypeNames). No other name of a body package is one of them: its
// functions, variables and constants are FnN, vN, lN, mBase, __steps,
// _consts and the like, and its imports base and the standard library's.
// Only the checks of a memory64 module use the first two, and only the
// atomics of a function body the third.
func (t *translator) memGuardDecls() []ast.Decl {
	trapType := func(typ string) ast.Decl {
		return &ast.GenDecl{Tok: token.TYPE, Specs: []ast.Spec{&ast.TypeSpec{
			Name:   newID(trapTypeNames[typ]),
			Assign: 1,
			Type:   &ast.SelectorExpr{X: newID("base"), Sel: newID(capitalize(typ))},
		}}}
	}
	var decls []ast.Decl
	if t.mod.Memory64() && len(t.mod.MemorySpace()) > 0 {
		decls = append(decls, &ast.GenDecl{Tok: token.CONST, Specs: []ast.Spec{&ast.ValueSpec{
			Names:  []*ast.Ident{newID("guarded")},
			Values: []ast.Expr{&ast.SelectorExpr{X: newID("base"), Sel: newID("GuardedLinearMemory")}},
		}}}, trapType("memoryOutOfBounds"))
	}
	if t.helpers["unalignedAtomic"] {
		decls = append(decls, trapType("unalignedAtomic"))
	}
	return decls
}

// memReservedEnd returns the first address at which the access v would leave a
// reservation of the module's limit, and whether v is to be compared with that
// at all. At 0 no address is good.
func (em *ssaEmitter) memReservedEnd(v *ssa.Value, size, off uint64, plan memPlan) (end uint64, tested bool) {
	k := off + size
	limit := em.t.linearMemoryLimit()
	if c, ok := memConstAddr(v.Args[0]); ok {
		ea := c + off
		end := ea + size
		// Past the reservation's end: no memory gets there. Inside it, there
		// is the memory, or a page that faults.
		return 0, ea < c || end < ea || end > limit+linearMemoryGuardBytes
	}
	switch {
	case plan.resCovered || plan.resLoopEntry:
		return 0, false
	case k < off, k-linearMemoryGuardBytes > limit && k > linearMemoryGuardBytes:
		// off+size overflowed, or no address keeps the access within
		// the reservation.
		return 0, true
	case k <= linearMemoryGuardBytes:
		return limit, true
	}
	// The access must end within the reservation: a+k <= limit+guard.
	return limit - (k - linearMemoryGuardBytes) + 1, true
}

// memReservedBound is v's bound where memory is a reservation: the
// condition under which the access leaves it, a comparison with the limit,
// or nil for none (see "Memory64 bounds checks").
func (em *ssaEmitter) memReservedBound(v *ssa.Value, size, off uint64, plan memPlan, emit func(*ssa.Value) (ast.Expr, error)) (ast.Expr, error) {
	k := off + size
	end, tested := em.memReservedEnd(v, size, off, plan)
	if !tested {
		if c, ok := memConstAddr(v.Args[0]); ok && em.t.memInstanceLimit() && c+k > linearMemoryGuardBytes {
			// Past the guard, the instance's reservation may end first:
			// end <= maxMem + guard.
			return &ast.BinaryExpr{X: em.memResExpr(), Op: token.LSS, Y: em.memConstExpr(c + k - linearMemoryGuardBytes)}, nil
		}
		return nil, nil
	}
	if end == 0 {
		return newID("true"), nil
	}
	base, err := emit(v.Args[0])
	if err != nil {
		return nil, err
	}
	a := &ast.CallExpr{Fun: newID("uint64"), Args: []ast.Expr{base}}
	if down := plan.resDown; down != 0 {
		// Both a and a-down are below the limit: a-down < limit-down, as the
		// sum with down does not wrap then.
		return &ast.BinaryExpr{X: &ast.BinaryExpr{X: a, Op: token.SUB, Y: uintLit(down)}, Op: token.GEQ, Y: uintLit(end - down)}, nil
	}
	if k <= linearMemoryGuardBytes {
		return &ast.BinaryExpr{X: a, Op: token.GEQ, Y: em.memResExpr()}, nil
	}
	if em.t.memInstanceLimit() {
		// maxMem < k-guard || a > maxMem-(k-guard), which cannot wrap.
		over := k - linearMemoryGuardBytes
		return &ast.BinaryExpr{
			X:  &ast.BinaryExpr{X: em.memResExpr(), Op: token.LSS, Y: em.memConstExpr(over)},
			Op: token.LOR,
			Y: &ast.BinaryExpr{
				X:  a,
				Op: token.GTR,
				Y:  &ast.BinaryExpr{X: em.memResExpr(), Op: token.SUB, Y: em.memConstExpr(over)},
			},
		}, nil
	}
	return &ast.BinaryExpr{X: a, Op: token.GTR, Y: uintLit(end - 1)}, nil
}

// memConstEnd returns where the bytes of v end when v is a memory64 access
// at a constant address whose end does not pass 2^64: the bound its exact
// check compares memory.size with (memExactBound).
func (em *ssaEmitter) memConstEnd(v *ssa.Value) (uint64, bool) {
	size, off, _, ok := em.memAccessShape(v)
	if !ok {
		return 0, false
	}
	c, ok := memConstAddr(v.Args[0])
	if !ok {
		return 0, false
	}
	end, carry := bits.Add64(off, size, 0)
	if carry == 0 {
		end, carry = bits.Add64(end, c, 0)
	}
	return end, carry == 0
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

// memLowerRoots returns for loads of b how far below their address the lowest one
// on the same root is among the accesses after them, up to the first value with a
// side effect. That access runs whenever the load does and traps if its address
// is not below the limit, and nothing between the two can be observed but the
// line of the trap, so the load may trap in its place: one comparison keeps both
// addresses below a limit that is known. Assembly with vectors compares the
// address of the access alone.
func (em *ssaEmitter) memLowerRoots(b *ssa.Block) map[ssa.ValueID]uint64 {
	if em.vectorTests || em.t.accessesHaveLines() || em.t.memInstanceLimit() {
		return nil
	}
	down := map[ssa.ValueID]uint64{}
	lowest := map[ssa.ValueID]uint64{} // lo of the lowest access on the root
	for _, v := range slices.Backward(b.Values) {
		if v.HasSideEffect() {
			clear(lowest)
		}
		root, lo, _, ok := em.memGuardSpan(v)
		if !ok {
			continue
		}
		low, known := lowest[root]
		if !known || lo < low {
			lowest[root] = lo
		} else if lo-low < em.t.linearMemoryLimit() {
			down[v.ID] = lo - low
		}
	}
	return down
}

// memGuardCoverage plans the reservation checks of f's memory64 accesses
// with a run-time address, and the exact checks of all of them (see
// "Memory64 bounds checks").
// The exact checks on a root cover a later access whose span lies within the
// union of theirs; the rest of this comment is about the reservation
// checks.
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
// edges (see "Loop entry checks" in emit_memloop.go and "Counted loops" in
// emit_memcount.go). Once it has run, it covers the accesses after it as a
// check would.
//
// Where it does not, the check of a load also proves the lowest address
// below the limit that the accesses after it have on its root, so that it
// covers them too: see memLowerRoots.
func (em *ssaEmitter) memGuardCoverage(f *ssa.Func) memPlans {
	if !em.mem64 || em.t == nil || f.Entry == nil {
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
	// exact holds, as a stack per root, the bytes the exact checks on the
	// root have proven inside memory.size: its top is the union of every
	// check that dominates the block being walked.
	exact := map[ssa.ValueID][]memSpan{}
	// constEnds holds, as a stack, how far the exact checks of accesses at
	// constant addresses have proven memory.size to reach: its top is the
	// farthest end among the checks that dominate the block being walked.
	var constEnds []uint64
	var walk func(b *ssa.Block)
	walk = func(b *ssa.Block) {
		down := em.memLowerRoots(b)
		for _, v := range b.Values {
			if end, ok := em.memConstEnd(v); ok {
				n := len(constEnds)
				if n > 0 && end <= constEnds[n-1] {
					plans[v.ID] = memPlan{exactCovered: true}
				} else {
					if n > 0 {
						end = max(end, constEnds[n-1])
					}
					constEnds = append(constEnds, end)
				}
				continue
			}
			root, lo, hi, ok := em.memGuardSpan(v)
			if !ok {
				continue
			}
			var plan memPlan
			proven := exact[root]
			if n := len(proven); n > 0 && lo >= proven[n-1].lo && hi <= proven[n-1].hi {
				plan.exactCovered = true
			} else {
				span := memSpan{lo: lo, hi: hi}
				if n > 0 {
					span = memSpan{lo: min(lo, proven[n-1].lo), hi: max(hi, proven[n-1].hi)}
				}
				exact[root] = append(proven, span)
			}
			for _, l := range reserved[root] {
				if lo >= l && lo-l+hi-lo <= linearMemoryGuardBytes {
					plan.resCovered = true
					break
				}
			}
			if !plan.resCovered {
				l, s, counted := em.memRangeOf(loopInfo, v)
				plan.resLoopEntry = counted
				if !counted {
					l, s, plan.resLoopEntry = em.memStrideOf(loopInfo, v)
				}
				if plan.resLoopEntry {
					e := loops[l.header.ID]
					if e == nil {
						e = &memLoopEntry{loop: l}
						loops[l.header.ID] = e
					}
					if counted {
						e.ranges = append(e.ranges, s)
					} else {
						e.strides = append(e.strides, s)
					}
				} else {
					plan.resDown = down[v.ID]
				}
				reserved[root] = append(reserved[root], lo-plan.resDown)
			}
			plans[v.ID] = plan
		}
		for _, c := range children[b.ID] {
			walk(c)
		}
		// Undo this block's additions: each of its accesses added at most
		// one entry to each list of its root, and a root's last entries
		// are this block's.
		for _, v := range b.Values {
			if _, ok := em.memConstEnd(v); ok {
				if !plans[v.ID].exactCovered {
					constEnds = constEnds[:len(constEnds)-1]
				}
				continue
			}
			root, _, _, ok := em.memGuardSpan(v)
			if !ok {
				continue
			}
			if !plans[v.ID].resCovered {
				reserved[root] = reserved[root][:len(reserved[root])-1]
			}
			if !plans[v.ID].exactCovered {
				exact[root] = exact[root][:len(exact[root])-1]
			}
		}
	}
	walk(f.Entry)
	return memPlans{access: plans, loops: loops}
}
