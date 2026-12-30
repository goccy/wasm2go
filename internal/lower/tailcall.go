package lower

import (
	"fmt"
	"slices"

	"github.com/goccy/wasm2go/internal/ssa"
	"github.com/goccy/wasm2go/internal/wasm"
)

// Tail calls.
//
// Go has no tail calls: `return g(...)` keeps the frame of the function it is
// in. A function that calls itself branches back to its start instead. Any
// other tail call is a call and a return, which keeps no more frames than
// there are functions: Translate refuses a module in which a function reaches
// itself by tail calls through others.

// TailCallGraph returns, for each defined function, the ones it tail-calls,
// without itself: by their positions among the defined functions, or, for a
// call through a table, by its type, whose position is that among the types
// after all functions. The entry of such a type holds the functions that the
// call may reach. A cycle in the graph is one of tail calls. The graph leaves
// out an index that names nothing.
func TailCallGraph(mod *wasm.Module) [][]uint32 {
	nFuncs := uint32(len(mod.Functions))
	graph := make([][]uint32, len(mod.Functions)+len(mod.Types))
	info := analyzeModuleForInline(mod)
	for i := range nFuncs {
		self := mod.NumImportedFuncs + i
		for _, fn := range info.fns[self].tailCalls {
			if fn >= mod.NumImportedFuncs && fn-mod.NumImportedFuncs < nFuncs && fn != self {
				graph[i] = append(graph[i], fn-mod.NumImportedFuncs)
			}
		}
		for _, typ := range info.fns[self].tailTypes {
			if typ >= uint32(len(mod.Types)) {
				continue
			}
			node := nFuncs + typ
			graph[i] = append(graph[i], node)
			if graph[node] == nil {
				graph[node] = tableFuncs(mod, mod.Types[typ])
			}
		}
	}
	return graph
}

// tableFuncs returns the defined functions of type ft that the element
// segments hold, by their positions.
func tableFuncs(mod *wasm.Module, ft wasm.FuncType) []uint32 {
	var out []uint32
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
	if err := ls.call(funcIdx); err != nil {
		return err
	}
	return ls.returnResults()
}

// handleReturnCallIndirect lowers `return_call_indirect <typeidx> <tableidx>`.
func (ls *lowerState) handleReturnCallIndirect(r *wasm.InstrReader) error {
	if _, err := ls.callIndirect(r); err != nil {
		return err
	}
	return ls.returnResults()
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
