package lower

import (
	"fmt"
	"slices"

	"github.com/goccy/wasm2go/internal/ssa"
	"github.com/goccy/wasm2go/internal/wasm"
)

// Branch-based exception handling.
//
// A wasm exception is not a Go panic here. `throw` writes the tag and its
// operands into the module's exception state, sets a pending flag, and
// returns; every call that MAY raise one is followed by a check of that flag
// which branches either to an enclosing try's handler dispatch or to a
// propagating return. Handlers are therefore ordinary blocks with real CFG
// predecessors, and an EH function is ordinary straight-line code — which is
// what lets the asm backend transform it (a panic/recover lowering pins every
// such function to a compiled-Go fallback body, and the whole point of that
// backend is to keep generated Go small).
//
// The cost is a predictable branch on an almost-always-zero flag after calls
// the throw analysis cannot rule out; ThrowSet keeps that set small.

// excTarget finds where an exception raised at the label depth (0: at the
// current point) lands: the dispatch of the innermost try, at the label or
// around it, still executing its PROTECTED BODY; nil means out of the
// function. A frame whose handler is already running cannot catch again, so
// it is skipped — the exception belongs to whatever encloses that try.
func (ls *lowerState) excTarget(depth uint32) *ssa.Block {
	for i := len(ls.ctrl) - 1 - int(depth); i >= 0; i-- {
		if f := ls.ctrl[i]; f.kind == ctrlTry && !f.inHandler {
			return f.excDispatch
		}
	}
	return nil
}

// propagateBlock returns the function's shared "an exception is propagating
// out of here" block: it returns zero values, leaving the flag set for the
// caller's check to observe. Created on first use.
func (ls *lowerState) propagateBlock() *ssa.Block {
	if ls.excPropagate != nil {
		return ls.excPropagate
	}
	blk := ls.b.NewBlock(ssa.BlockPlain)
	saved := ls.b.Current()
	ls.b.SetCurrent(blk)
	rets := make([]*ssa.Value, len(ls.ft.Results))
	for i, t := range ls.ft.Results {
		rets[i] = zeroValueOf(ls.b, toSSAType(t))
	}
	ls.b.FinishRet(rets...)
	ls.b.SetCurrent(saved)
	ls.excPropagate = blk
	return blk
}

// emitExcCheck splits the current block after a call that may raise: the
// pending flag selects the exception path (an enclosing handler dispatch, or
// a propagating return) over the normal continuation.
//
// The operand stack at the branch is whatever the call left; the exception
// edge carries no operands (they unwind), so only the locals are recorded
// for the dispatch block's phis.
func (ls *lowerState) emitExcCheck() error {
	excBlk := ls.excTarget(0)
	if excBlk != nil {
		ls.recordIncoming(excBlk, 0)
	} else {
		excBlk = ls.propagateBlock()
	}
	cont := ls.b.NewBlock(ssa.BlockPlain)
	ls.recordIncoming(cont, len(ls.stack))

	cur := ls.b.Current()
	pending := ls.b.NewValue(ssa.OpExcPending, ssa.TypeI32)
	cur.Kind = ssa.BlockIf
	cur.Control = pending
	ssa.AddEdge(cur, excBlk)
	ssa.AddEdge(cur, cont)

	ls.b.SetCurrent(cont)
	// The continuation inherits the pre-branch state verbatim; resolving
	// its single incoming edge keeps the phi bookkeeping uniform.
	base := 0 // the continuation consumes no operands; resolve from the full stack
	return ls.resolveIncoming(cont, len(ls.stack), base)
}

// mayThrowCall reports whether a direct call to funcIdx needs a post-call
// exception check.
func (ls *lowerState) mayThrowCall(funcIdx uint32) bool {
	return ls.throwSet.AnyThrows() && ls.throwSet.MayThrow(funcIdx)
}

// mayThrowIndirect reports whether a call_indirect of typeIdx needs one.
func (ls *lowerState) mayThrowIndirect(typeIdx uint32) bool {
	return ls.throwSet.AnyThrows() && ls.throwSet.IndirectMayThrow(typeIdx)
}

// handleTryBranch opens a `try` region under the branch-based model: the
// protected body falls through from the current block, and a dispatch block
// is pre-allocated for the check-and-branches inside it to target.
func (ls *lowerState) handleTryBranch(params, results int) {
	entryBlk := ls.b.NewBlock(ssa.BlockPlain)
	postBlk := ls.b.NewBlock(ssa.BlockPlain)
	dispatchBlk := ls.b.NewBlock(ssa.BlockPlain)

	cur := ls.b.Current()
	cur.Kind = ssa.BlockPlain
	ssa.AddEdge(cur, entryBlk)
	ls.b.SetCurrent(entryBlk)

	region := &ssa.TryRegion{Entry: entryBlk, Post: postBlk, Dispatch: dispatchBlk}
	ls.b.Func().TryRegions = append(ls.b.Func().TryRegions, region)

	ls.ctrl = append(ls.ctrl, &ctrlFrame{
		kind:               ctrlTry,
		target:             postBlk,
		fallthrough_:       postBlk,
		resultCount:        results,
		stackHeightAtEntry: len(ls.stack) - params,
		tryRegion:          region,
		excDispatch:        dispatchBlk,
	})
}

// sealDeadExcBlocks terminates any block the EH lowering created that the
// control flow never reached: a dispatch for a body that cannot raise, or a
// clause chain whose tests are all dead. They carry no code, so marking them
// unreachable lets PruneDeadBlocks drop them before verification.
func sealDeadExcBlocks(region *ssa.TryRegion, extra ...*ssa.Block) {
	seal := func(b *ssa.Block) {
		if b == nil || b.Kind != ssa.BlockPlain || len(b.Succs) != 0 {
			return
		}
		b.Kind = ssa.BlockUnreachable
	}
	if region != nil {
		seal(region.Dispatch)
		for _, h := range region.Handlers {
			seal(h.Block)
		}
	}
	for _, b := range extra {
		seal(b)
	}
}

// gotoExcTarget seals the current block with an unconditional branch to
// where a just-raised exception goes: an enclosing try's dispatch, or a
// propagating return. Used by throw / rethrow / a dispatch's no-match edge.
func (ls *lowerState) gotoExcTarget() { ls.gotoException(ls.excTarget(0)) }

// gotoException is gotoExcTarget for an exception that goes to dispatch, or
// out of the function when that is nil.
func (ls *lowerState) gotoException(dispatch *ssa.Block) {
	cur := ls.b.Current()
	cur.Kind = ssa.BlockPlain
	if dispatch != nil {
		ls.recordIncoming(dispatch, 0)
		ssa.AddEdge(cur, dispatch)
	} else {
		ssa.AddEdge(cur, ls.propagateBlock())
	}
	ls.unreachable = true
}

// ExceptionSlots returns how many slots of 64 bits the exception state of mod
// has for operands: as many as the operands of any one of its tags take, or 0
// when it has no tag. A v128 takes two, its low lane and then its high lane.
func ExceptionSlots(mod *wasm.Module) int {
	n := 0
	consider := func(typeIdx uint32) {
		if int(typeIdx) >= len(mod.Types) {
			return
		}
		n = max(n, OperandSlots(mod.Types[typeIdx]))
	}
	for _, imp := range mod.Imports {
		if imp.Kind == wasm.ImportTag {
			consider(imp.Tag.TypeIdx)
		}
	}
	for _, tg := range mod.Tags {
		consider(tg.TypeIdx)
	}
	// A module can declare a tag with no operands (`(tag)`), which still
	// needs the flag and tag fields — give it a single unused slot rather
	// than special-casing an empty array type.
	if n == 0 && (mod.NumImportedTags > 0 || len(mod.Tags) > 0) {
		n = 1
	}
	return n
}

// OperandSlots returns how many slots the operands of a tag of type ft take.
func OperandSlots(ft wasm.FuncType) int {
	slots := len(ft.Params)
	for _, p := range ft.Params {
		if p == wasm.ValV128 {
			slots++
		}
	}
	return slots
}

// tagNumber returns the number that the exception state has for a tag of the
// module: its index, or if the tag is the same as others of the module the
// index of the first one. That is only known when the module runs.
func (ls *lowerState) tagNumber(tagIdx uint32) *ssa.Value {
	idx := ls.b.Const32(int32(tagIdx))
	if ls.mayBeTheSameTag(tagIdx) {
		return ls.b.NewValueAux(ssa.OpTagCall, ssa.TypeI32, "tagNumber", idx)
	}
	return idx
}

// mayBeTheSameTag reports whether the host can give the module the same tag as
// the one at tagIdx and as another one: one of the two is imported, others than
// the instance have both, and they have the same operands.
func (ls *lowerState) mayBeTheSameTag(tagIdx uint32) bool {
	tags := ls.mod.TagSpace()
	for i, other := range tags {
		tag, i := tags[tagIdx], uint32(i)
		if i != tagIdx && min(i, tagIdx) < ls.mod.NumImportedTags && tag.Shared && other.Shared &&
			slices.Equal(ls.mod.Types[tag.TypeIdx].Params, ls.mod.Types[other.TypeIdx].Params) {
			return true
		}
	}
	return false
}

// excRefCall calls the helper name, for a reference to an exception. It is one
// of the runtime of shared tags if others can have the exception.
func (ls *lowerState) excRefCall(typ ssa.Type, name string, args ...*ssa.Value) *ssa.Value {
	op := ssa.OpHelperCall
	if ls.mod.SharesTags() {
		op = ssa.OpTagCall
	}
	return ls.b.NewValueAux(op, typ, name, args...)
}

// raiseAndGo emits the state write for a raise and branches to its target.
// tag is the tag index as a value; vals are the operands in order, or the
// slots of a caught exception. A v128 goes to its slots as its lanes.
func (ls *lowerState) raiseAndGo(tag *ssa.Value, vals ...*ssa.Value) {
	args := []*ssa.Value{tag}
	for _, v := range vals {
		if v.Type != ssa.TypeV128 {
			args = append(args, v)
			continue
		}
		for lane := range int32(2) {
			args = append(args, ls.b.NewValueAux(ssa.OpSimdCall, ssa.TypeI64, "simd_i64x2_extract_lane", v, ls.b.Const32(lane)))
		}
	}
	ls.b.NewValue(ssa.OpExcRaise, ssa.TypeMem, args...)
	ls.gotoExcTarget()
}

// openDispatch switches lowering to a try's dispatch block, which runs when
// an exception reached this try. It clears the pending flag (the handler is
// no longer propagating) and reads the tag, which the clause chain compares
// against. Returns the tag value.
//
// Called once, when the first catch clause is seen. A try without one
// forwards instead of dispatching (forwardExceptions).
func (ls *lowerState) openDispatch(f *ctrlFrame) (*ssa.Value, error) {
	d := f.excDispatch
	ls.b.SetCurrent(d)
	ls.unreachable = false
	if err := ls.resolveIncoming(d, 0, f.stackHeightAtEntry); err != nil {
		return nil, err
	}
	// The operand stack unwinds to the try's entry height.
	if f.stackHeightAtEntry > len(ls.stack) {
		return nil, fmt.Errorf("%w: dispatch stack underflow (entry %d, have %d)",
			ErrSSAUnsupported, f.stackHeightAtEntry, len(ls.stack))
	}
	ls.stack = ls.stack[:f.stackHeightAtEntry]

	// Snapshot tag and operand slots BEFORE any handler body runs: a
	// handler can call code that raises and overwrites the state, and a
	// `rethrow` naming this try must still reproduce the original. Unused
	// snapshots are pure loads and get DCE'd.
	f.excDispatchLocals = append([]*ssa.Value(nil), ls.locals...)
	tag := ls.b.NewValue(ssa.OpExcTag, ssa.TypeI32)
	f.excSavedTag = tag
	f.excSavedVals = make([]*ssa.Value, ls.excSlots)
	for i := range f.excSavedVals {
		f.excSavedVals[i] = ls.b.NewValueAuxInt(ssa.OpExcVal, ssa.TypeI64, int64(i))
	}
	ls.b.NewValue(ssa.OpExcClear, ssa.TypeMem)
	return tag, nil
}

// beginClause opens one catch / catch_all clause. The first clause enters
// the dispatch block (clearing the flag and snapshotting the state); each
// subsequent one continues the tag-compare chain from where the previous
// clause's test left off. Returns the handler's entry block, which becomes
// the current block.
func (ls *lowerState) beginClause(f *ctrlFrame, catchAll bool, tagIdx uint32) (*ssa.Block, error) {
	if f.excChain == nil {
		tag, err := ls.openDispatch(f)
		if err != nil {
			return nil, err
		}
		f.excChain = ls.b.Current()
		f.excTagVal = tag
		f.excDead = len(f.excDispatch.Preds) == 0
	} else {
		ls.b.SetCurrent(f.excChain)
		// A later clause continues from the dispatch's state, not from
		// wherever the previous clause's body ended.
		ls.locals = append([]*ssa.Value(nil), f.excDispatchLocals...)
	}
	ls.unreachable = f.excDead
	if f.stackHeightAtEntry <= len(ls.stack) {
		ls.stack = ls.stack[:f.stackHeightAtEntry]
	} else {
		ls.stack = ls.stack[:0]
	}

	if catchAll {
		// Terminal clause: whatever reached the chain runs here.
		f.excChain = nil
		f.excHasCatchAll = true
		return ls.b.Current(), nil
	}
	handler := ls.b.NewBlock(ssa.BlockPlain)
	next := ls.b.NewBlock(ssa.BlockPlain)
	if f.excDead {
		// No exception reaches this try, so the tag test is never run.
		// Leave the clause blocks without edges, so that PruneDeadBlocks
		// drops them with the dispatch. Wiring the test here would make
		// them look live and unreachable at once.
		f.excChain = next
		ls.b.SetCurrent(handler)
		return handler, nil
	}
	cur := ls.b.Current()
	cmp := ls.b.NewValue(ssa.OpEq32, ssa.TypeBool, f.excTagVal, ls.tagNumber(tagIdx))
	cur.Kind = ssa.BlockIf
	cur.Control = cmp
	ssa.AddEdge(cur, handler)
	ssa.AddEdge(cur, next)
	f.excChain = next
	ls.b.SetCurrent(handler)
	return handler, nil
}

// branchToCatches lowers the clauses of f, the try_table whose `end` has just
// popped it: each branches to its label with the operands of the exception, if
// it is for one tag, and a reference to the exception, if it asks for one.
func (ls *lowerState) branchToCatches(f *ctrlFrame) error {
	if len(f.catches) == 0 || len(f.excDispatch.Preds) == 0 {
		return nil
	}
	defer ls.detour()()
	f.inHandler = true
	for _, c := range f.catches {
		if err := ls.openClause(f, c.All, c.Tag); err != nil {
			return err
		}
		if c.Ref {
			state := append([]*ssa.Value{f.excSavedTag}, f.excSavedVals...)
			ls.push(ls.excRefCall(ssa.TypeRef, "exc_ref", state...))
		}
		if err := ls.branch(c.Label); err != nil {
			return err
		}
		if c.All {
			break // nothing reaches a later clause
		}
	}
	return nil
}

// handleThrowRef raises the exception of a reference again, and traps for a
// null reference.
func (ls *lowerState) handleThrowRef() error {
	ref, err := ls.pop()
	if err != nil {
		return err
	}
	slot := func(i int) *ssa.Value {
		return ls.excRefCall(ssa.TypeI64, "exc_ref_slot", ref, ls.b.Const32(int32(i)))
	}
	tag := ls.b.NewValue(ssa.OpTrunc64To32, ssa.TypeI32, slot(0))
	vals := make([]*ssa.Value, ls.excSlots)
	for i := range vals {
		vals[i] = slot(1 + i)
	}
	if len(vals) == 0 { // no tag, so no exception: the reference was null
		ls.b.Trap()
		ls.unreachable = true
		return nil
	}
	ls.raiseAndGo(tag, vals...)
	return nil
}

// closeChain finishes a try's clause chain at its `end`: if no catch_all
// swallowed everything, the fall-through of the last tag test re-arms the
// flag and forwards the exception outward.
func (ls *lowerState) closeChain(f *ctrlFrame) {
	if f.excChain == nil {
		return
	}
	if f.excDead {
		// No exception reaches this try, so it has nothing to forward.
		f.excChain = nil
		return
	}
	// The chain's no-match edge is emitted OUT OF LINE: the caller is in
	// the middle of closing the last clause into post, so every piece of
	// lowering state has to be restored afterwards.
	saved := ls.b.Current()
	savedUnreachable := ls.unreachable
	savedStack := append([]*ssa.Value(nil), ls.stack...)
	savedLocals := append([]*ssa.Value(nil), ls.locals...)

	ls.b.SetCurrent(f.excChain)
	ls.unreachable = false
	ls.stack = ls.stack[:0]
	ls.locals = append([]*ssa.Value(nil), f.excDispatchLocals...)
	// The tag and operands are untouched — clearing the flag was the only
	// state change — so re-arming is enough to keep the exception intact.
	ls.b.NewValue(ssa.OpExcRearm, ssa.TypeMem)
	// The frame is popped by the caller before this runs, so
	// excTarget already resolves to the ENCLOSING context.
	ls.gotoExcTarget()
	f.excChain = nil

	ls.b.SetCurrent(saved)
	ls.unreachable = savedUnreachable
	ls.stack = savedStack
	ls.locals = savedLocals
}

// forwardExceptions makes the dispatch of a try without handlers pass what its
// body raises on to target, the dispatch of a try around it, or out of the
// function when that is nil. The exception state stays as it is.
func (ls *lowerState) forwardExceptions(f *ctrlFrame, target *ssa.Block) error {
	if len(f.excDispatch.Preds) == 0 {
		return nil
	}
	defer ls.detour()()
	ls.b.SetCurrent(f.excDispatch)
	ls.unreachable = false
	if err := ls.resolveIncoming(f.excDispatch, 0, f.stackHeightAtEntry); err != nil {
		return err
	}
	ls.gotoException(target)
	return nil
}

// detour returns the function that brings the lowering back to where it is
// now, after it lowered the dispatch of a try, whose operands and locals
// resolveIncoming makes anew.
func (ls *lowerState) detour() (back func()) {
	block, unreachable, stack, locals := ls.b.Current(), ls.unreachable, ls.stack, ls.locals
	return func() {
		ls.b.SetCurrent(block)
		ls.unreachable, ls.stack, ls.locals = unreachable, stack, locals
	}
}
