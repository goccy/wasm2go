package lower

import (
	"slices"

	"github.com/goccy/wasm2go/internal/wasm"
)

// ThrowSet answers "can a call to this function leave an exception
// pending?" — the question the branch-based EH lowering asks at every call
// site to decide whether to emit a check-and-branch.
//
// A function may throw when its body contains `throw`, `rethrow` or
// `throw_ref`, when it calls a may-throw function, or when it performs a
// `call_indirect` whose type could resolve to one (conservatively: any
// indirect call through a type equal to that of some may-throw function).
// Host imports never throw, unless the module has a tag in common with others
// (wasm.Module.SharesTags): a wasm exception can only be raised by wasm code,
// and only such a module takes one of others.
//
// Being conservative only costs a predictable branch on a flag that is
// almost always false, so the analysis stays simple: no attempt is made to
// prove that an enclosing catch_all swallows everything.
type ThrowSet struct {
	may           map[uint32]bool // function index → may leave an exception pending
	indirectTypes map[uint32]bool // type index → some may-throw function has an equal type
	takesForeign  bool            // see TakesForeign
}

// Others are the functions of others that a module can call, whose exceptions
// it may have to take.
type Others struct {
	Imports []uint32 // function indexes
	Tables  bool     // whether tables can have such functions
}

// MayThrow reports whether calling funcIdx can leave an exception pending.
func (t *ThrowSet) MayThrow(funcIdx uint32) bool {
	if t == nil {
		return true // no analysis available: assume the worst
	}
	return t.may[funcIdx]
}

// IndirectMayThrow reports whether a call_indirect of the given type index
// can leave an exception pending.
func (t *ThrowSet) IndirectMayThrow(typeIdx uint32) bool {
	if t == nil {
		return true
	}
	return t.indirectTypes[typeIdx]
}

// AnyThrows reports whether the module contains any throwing code at all.
// When false the whole EH machinery (module state, call-site checks) can be
// skipped.
func (t *ThrowSet) AnyThrows() bool { return t != nil && len(t.may) > 0 }

// TakesForeign reports whether the functions of others may throw: the module
// has a tag in common with others, and a handler. Without a handler what they
// throw passes the module, as a panic, and it need not take it.
func (t *ThrowSet) TakesForeign() bool { return t != nil && t.takesForeign }

// ComputeThrowSet runs the analysis over a module. callees maps a function
// index to the indices it calls directly (the call graph codegen already
// builds); when nil the direct-call edges are rescanned here.
func ComputeThrowSet(mod *wasm.Module, callees map[uint32][]uint32, others Others) (*ThrowSet, error) {
	ts := &ThrowSet{may: map[uint32]bool{}, indirectTypes: map[uint32]bool{}}
	if ExceptionSlots(mod) == 0 {
		return ts, nil // no tag, so no exception
	}

	if !mod.SharesTags() {
		others = Others{}
	}

	// Seed: functions whose own body raises, and those that call functions of
	// others that may. Also record which of them can be reached indirectly,
	// and whether any body uses call_indirect at all (a may-throw callee
	// reached that way propagates to its caller).
	hasIndirect := map[uint32]bool{}
	var callsOthers []uint32
	for i := range mod.Functions {
		idx := mod.NumImportedFuncs + uint32(i)
		ops, err := scanThrowOps(mod.Functions[i].Body, others.Imports)
		if err != nil {
			return nil, err
		}
		if ops.raises {
			ts.may[idx] = true
		}
		hasIndirect[idx] = ops.indirect
		if ops.callsImport || ops.indirect && others.Tables {
			callsOthers = append(callsOthers, idx)
		}
		ts.takesForeign = ts.takesForeign || ops.handles && (len(others.Imports) > 0 || others.Tables)
	}
	if ts.takesForeign {
		for _, idx := range slices.Concat(others.Imports, callsOthers) {
			ts.may[idx] = true
		}
		if others.Tables {
			for i := range mod.Types {
				ts.indirectTypes[uint32(i)] = true
			}
		}
	}
	if len(ts.may) == 0 {
		return ts, nil // module has no EH at all
	}

	// Propagate along the call graph to a fixpoint. The graph is small
	// relative to the body scan, so a simple worklist is plenty.
	if callees == nil {
		callees = map[uint32][]uint32{}
		for i := range mod.Functions {
			idx := mod.NumImportedFuncs + uint32(i)
			cs, err := scanDirectCallees(mod.Functions[i].Body)
			if err != nil {
				return nil, err
			}
			callees[idx] = cs
		}
	}
	callers := map[uint32][]uint32{}
	for caller, cs := range callees {
		for _, callee := range cs {
			callers[callee] = append(callers[callee], caller)
		}
	}
	work := make([]uint32, 0, len(ts.may))
	for idx := range ts.may {
		work = append(work, idx)
	}
	for len(work) > 0 {
		idx := work[len(work)-1]
		work = work[:len(work)-1]
		for _, c := range callers[idx] {
			if !ts.may[c] {
				ts.may[c] = true
				work = append(work, c)
			}
		}
	}

	// Indirect edges: any may-throw function that appears in an element
	// segment, or that code may put into a table, makes its signature (and
	// every caller doing call_indirect of that signature) may-throw. Iterate
	// until stable, since a newly may-throw caller can itself be an indirect
	// target.
	elemTargets := map[uint32]bool{}
	for _, seg := range mod.Elements {
		for _, fi := range seg.FuncIdxs {
			elemTargets[fi] = true
		}
	}
	if a := analyzeModuleForInline(mod); a.changesTables {
		for _, fi := range a.refs {
			elemTargets[fi] = true
		}
	}
	for {
		changed := false
		for idx := range elemTargets {
			if !ts.may[idx] {
				continue
			}
			var ti uint32
			if imp, ok := mod.FuncImport(idx); ok {
				ti = imp.TypeIdx
			} else {
				ti = mod.Functions[idx-mod.NumImportedFuncs].TypeIdx
			}
			if !ts.indirectTypes[ti] {
				// A call through any type that is equal reaches it.
				ft := mod.Types[ti]
				for i, other := range mod.Types {
					if slices.Equal(ft.Params, other.Params) && slices.Equal(ft.Results, other.Results) {
						ts.indirectTypes[uint32(i)] = true
					}
				}
				changed = true
			}
		}
		if !changed {
			break
		}
		// A caller whose call_indirect can now reach a may-throw target
		// becomes may-throw itself; that may in turn open new indirect
		// signatures on the next round.
		for i := range mod.Functions {
			idx := mod.NumImportedFuncs + uint32(i)
			if ts.may[idx] || !hasIndirect[idx] {
				continue
			}
			reaches, err := indirectReachesThrow(mod.Functions[i].Body, ts)
			if err != nil {
				return nil, err
			}
			if reaches {
				ts.may[idx] = true
				work = append(work, idx)
			}
		}
		for len(work) > 0 {
			idx := work[len(work)-1]
			work = work[:len(work)-1]
			for _, c := range callers[idx] {
				if !ts.may[c] {
					ts.may[c] = true
					work = append(work, c)
				}
			}
		}
	}
	return ts, nil
}

// throwOps is what a body has that matters for exceptions.
type throwOps struct {
	raises      bool // it raises one itself
	handles     bool // it has a handler
	indirect    bool // it has a call_indirect
	callsImport bool // it calls one of the imports
}

// scanThrowOps returns the throwOps of a body, for these imports.
func scanThrowOps(body []byte, imports []uint32) (ops throwOps, err error) {
	r := wasm.NewInstrReader(body)
	if err := skipLocalDecls(r); err != nil {
		return ops, err
	}
	for !r.EOF() {
		op, err := r.ReadByte()
		if err != nil {
			return ops, err
		}
		switch op {
		case wasm.OpThrow, wasm.OpRethrow, wasm.OpThrowRef:
			ops.raises = true
		case wasm.OpCatch, wasm.OpCatchAll, wasm.OpTryTable:
			ops.handles = true
		case wasm.OpCallIndirect, wasm.OpReturnCallIndirect:
			ops.indirect = true
		case wasm.OpCall, wasm.OpReturnCall:
			idx, err := r.ReadU32()
			if err != nil {
				return ops, err
			}
			ops.callsImport = ops.callsImport || slices.Contains(imports, idx)
			continue
		}
		if err := r.SkipImmediates(op); err != nil {
			return ops, err
		}
	}
	return ops, nil
}

func scanDirectCallees(body []byte) ([]uint32, error) {
	r := wasm.NewInstrReader(body)
	if err := skipLocalDecls(r); err != nil {
		return nil, err
	}
	var out []uint32
	for !r.EOF() {
		op, err := r.ReadByte()
		if err != nil {
			return nil, err
		}
		if op == wasm.OpCall || op == wasm.OpReturnCall {
			idx, err := r.ReadU32()
			if err != nil {
				return nil, err
			}
			out = append(out, idx)
			continue
		}
		if err := r.SkipImmediates(op); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// indirectReachesThrow reports whether the body performs a call_indirect
// whose type is equal to that of a may-throw function.
func indirectReachesThrow(body []byte, ts *ThrowSet) (bool, error) {
	r := wasm.NewInstrReader(body)
	if err := skipLocalDecls(r); err != nil {
		return false, err
	}
	for !r.EOF() {
		op, err := r.ReadByte()
		if err != nil {
			return false, err
		}
		if op == wasm.OpCallIndirect || op == wasm.OpReturnCallIndirect {
			ti, err := r.ReadU32()
			if err != nil {
				return false, err
			}
			if _, err := r.ReadU32(); err != nil { // table index
				return false, err
			}
			if ts.indirectTypes[ti] {
				return true, nil
			}
			continue
		}
		if err := r.SkipImmediates(op); err != nil {
			return false, err
		}
	}
	return false, nil
}
