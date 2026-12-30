package lower

import (
	"fmt"
	"slices"

	"github.com/goccy/wasm2go/internal/scc"
	"github.com/goccy/wasm2go/internal/ssa"
	"github.com/goccy/wasm2go/internal/wasm"
)

// Tail calls.
//
// Go has no tail calls: `return g(...)` keeps the frame of the function it is
// in. So a tail call is made in one of three ways:
//
//   - A function that calls itself directly branches back to its start.
//   - A tail call that is part of a cycle of tail calls, through other
//     functions or a table, would grow the stack without bound. The function
//     records it (OpTailCall) and returns, and the function that made the
//     first call of the cycle makes the recorded ones, in a loop (see
//     internal/codegen/tailcall.go).
//   - Any other tail call is a call and a return, which keeps no more frames
//     than there are functions.

// TailCalls tells the recorded tail calls of a module from the graph of all of
// them. Its nodes are the defined functions, by their positions, and after
// them the types, each of which stands for a call through a table: such a call
// leads to the type, and the type to the functions of the table that the call
// may reach. The calls of a function to itself are left out.
type TailCalls struct {
	// Cycle is, of each node, the number of the cycle it is in, or 0. A call
	// between two nodes of one cycle is recorded.
	Cycle []uint32
	// Reached tells the functions that the loop making recorded calls may
	// call: those of the cycles, and the others that a type in a cycle
	// leads to.
	Reached []bool
}

// TailCallsOf returns the tail calls of mod.
func TailCallsOf(mod *wasm.Module) TailCalls { return analyzeModuleForInline(mod).tails }

func newTailCalls(mod *wasm.Module, fns map[uint32]*fnInlineInfo) TailCalls {
	nFuncs := uint32(len(mod.Functions))
	succs := make([][]uint32, len(mod.Functions)+len(mod.Types))
	for i := range nFuncs {
		self := mod.NumImportedFuncs + i
		// An index that names nothing is left out.
		for _, fn := range fns[self].tailCalls {
			if fn >= mod.NumImportedFuncs && fn-mod.NumImportedFuncs < nFuncs && fn != self {
				succs[i] = append(succs[i], fn-mod.NumImportedFuncs)
			}
		}
		for _, typ := range fns[self].tailTypes {
			if typ >= uint32(len(mod.Types)) {
				continue
			}
			node := nFuncs + typ
			succs[i] = append(succs[i], node)
			if succs[node] == nil {
				succs[node] = tableFuncs(mod, mod.Types[typ])
			}
		}
	}
	t := TailCalls{Cycle: make([]uint32, len(succs)), Reached: make([]bool, nFuncs)}
	for i, nodes := range scc.Components(uint32(len(succs)), succs) {
		if len(nodes) == 1 {
			continue
		}
		for _, node := range nodes {
			t.Cycle[node] = uint32(i) + 1
			if node < nFuncs {
				t.Reached[node] = true
				continue
			}
			for _, fn := range succs[node] {
				t.Reached[fn] = true
			}
		}
	}
	return t
}

// tableFuncs returns the defined functions of type ft that the element
// segments hold, by their positions; not nil when there is none.
func tableFuncs(mod *wasm.Module, ft wasm.FuncType) []uint32 {
	out := []uint32{}
	for _, seg := range mod.Elements {
		for _, fn := range seg.FuncIdxs {
			if fn < mod.NumImportedFuncs || fn-mod.NumImportedFuncs >= uint32(len(mod.Functions)) {
				continue
			}
			if t := mod.FuncTypeOf(fn); slices.Equal(t.Params, ft.Params) && slices.Equal(t.Results, ft.Results) {
				out = append(out, fn-mod.NumImportedFuncs)
			}
		}
	}
	return out
}

// openSelfLoop starts the block that a tail call of the function to itself
// branches to. Its phis are the parameters; the declared locals are zero there
// again.
func (ls *lowerState) openSelfLoop() {
	header := ls.b.NewBlock(ssa.BlockPlain)
	ssa.AddEdge(ls.b.Current(), header)
	ls.b.SetCurrent(header)
	for i := range ls.ft.Params {
		ls.locals[i] = ls.b.NewValue(ssa.OpPhi, ls.localTypes[i], ls.locals[i])
	}
	ls.selfLoop = header
}

// handleReturnCall lowers `return_call <funcidx>`.
func (ls *lowerState) handleReturnCall(r *wasm.InstrReader) error {
	funcIdx, err := r.ReadU32()
	if err != nil {
		return err
	}
	// In the body of an inlined function it is a call of the function that
	// the body was inlined into.
	if funcIdx == ls.callerIdx && len(ls.inlineFrames) == 0 {
		n := len(ls.stack) - len(ls.ft.Params)
		if n < 0 {
			return fmt.Errorf("return_call: stack underflow")
		}
		appendPhiArgs(ls.selfLoop, ls.stack[n:])
		ssa.AddEdge(ls.b.Current(), ls.selfLoop)
		ls.unreachable = true
		return nil
	}
	if node := funcIdx - ls.mod.NumImportedFuncs; funcIdx >= ls.mod.NumImportedFuncs && ls.recordsTailCall(node) {
		ft := ls.mod.FuncTypeOf(funcIdx)
		return ls.recordTailCall(node, len(ft.Params), ft.Results)
	}
	if err := ls.call(funcIdx); err != nil {
		return err
	}
	return ls.returnResults()
}

// handleReturnCallIndirect lowers `return_call_indirect <typeidx> <tableidx>`.
func (ls *lowerState) handleReturnCallIndirect(r *wasm.InstrReader) error {
	typeIdx, err := readCallIndirect(r)
	if err != nil {
		return err
	}
	if node := uint32(len(ls.mod.Functions)) + typeIdx; ls.recordsTailCall(node) {
		ft := ls.mod.Types[typeIdx]
		return ls.recordTailCall(node, len(ft.Params)+1, ft.Results)
	}
	if err := ls.callIndirect(typeIdx); err != nil {
		return err
	}
	return ls.returnResults()
}

// recordsTailCall reports whether a tail call that leads to node is recorded:
// whether it is part of a cycle. One in the body of an inlined function is a
// call of the function that the body was inlined into.
func (ls *lowerState) recordsTailCall(node uint32) bool {
	cycle := ls.inlineInfo.tails.Cycle
	return len(ls.inlineFrames) == 0 && node < uint32(len(cycle)) &&
		cycle[node] != 0 && cycle[node] == cycle[ls.callerIdx-ls.mod.NumImportedFuncs]
}

// recordTailCall records a tail call that leads to node, with the last n
// values of the stack, and returns. What it returns does not matter: the
// results of the recorded call take its place.
func (ls *lowerState) recordTailCall(node uint32, n int, results []wasm.ValType) error {
	at := len(ls.stack) - n
	if at < 0 {
		return fmt.Errorf("tail call: stack underflow")
	}
	if !slices.Equal(results, ls.ft.Results) {
		return fmt.Errorf("tail call: the results of the callee are not those of the function")
	}
	ls.b.NewValueAuxInt(ssa.OpTailCall, ssa.TypeMem, int64(node), slices.Clone(ls.stack[at:])...)
	for _, t := range results {
		ls.push(zeroValueOf(ls.b, toSSAType(t)))
	}
	return ls.handleReturn()
}

// returnResults returns what the call before it gave. An exception that the
// callee left pending needs no test: it leaves this function too, whatever try
// the call is in.
func (ls *lowerState) returnResults() error {
	if ls.unreachable { // an inlined callee that does not return
		return nil
	}
	return ls.handleReturn()
}
