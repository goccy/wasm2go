package codegen

import (
	"errors"
	"slices"

	"github.com/goccy/wasm2go/internal/lower"
	"github.com/goccy/wasm2go/internal/ssa"
	"github.com/goccy/wasm2go/internal/vecasm"
	"github.com/goccy/wasm2go/internal/wasm"
)

// addVectorAsm makes the assembly of a function that computes with vectors. It
// makes none for a function with references or too many parameters, one that is a
// part of the loop of the recorded calls, and one that waits for another thread in
// a loop, which has to let go of its own thread now and then (see spinguard.go).
// Their assembly comes from their Go bodies, as that of the others. Nothing else
// can use f afterwards.
func (t *translator) addVectorAsm(f *ssa.Func, funcIdx uint32) error {
	if t.opts.PureOnly || t.opts.StepBudget || t.accessesHaveLines() || t.memInstanceLimit() ||
		t.tailReached(funcIdx) || lower.TailCallsOf(t.mod).Cycle[funcIdx-t.mod.NumImportedFuncs] != 0 ||
		!vecasm.HasVectors(f) || len(spinGuardHeaders(f)) > 0 {
		return nil
	}
	if t.mod.Memory64() {
		t.testAccesses(f)
	}
	env := &vecasm.Env{
		Name:      t.fieldName,
		Global:    t.globalField,
		Func:      func(idx uint32) (string, ssa.FuncSig) { return t.funcName(idx), t.sigOf(idx) },
		Operation: t.operation,
	}
	for _, arch := range vecasm.Architectures() {
		known := len(t.operationOrder)
		body, err := vecasm.Compile(f, env, arch)
		if unsupported := (vecasm.Unsupported)(""); errors.As(err, &unsupported) {
			t.keepOperations(known)
			continue
		}
		if err != nil {
			return err
		}
		for _, name := range body.Helpers() {
			t.useHelper(name)
		}
		if t.vectorAsm[arch] == nil {
			t.vectorAsm[arch] = map[uint32]*vecasm.Func{}
		}
		t.vectorAsm[arch][funcIdx] = body
	}
	return nil
}

func (t *translator) sigOf(funcIdx uint32) ssa.FuncSig {
	ft := t.mod.FuncTypeOf(funcIdx)
	return ssa.FuncSig{Params: ssaTypesOf(ft.Params), Results: ssaTypesOf(ft.Results)}
}

// testAccesses makes the tests that keep the accesses to a 64-bit memory inside
// its reservation values of f (see "Memory64 bounds checks"). Assembly needs none
// for other memories: it is only used where the memory is a reservation.
func (t *translator) testAccesses(f *ssa.Func) {
	em := newSSAEmitter(t)
	em.vectorTests = true
	plans := em.memGuardCoverage(f)
	// test appends a test to b that addr is before end.
	test := func(b *ssa.Block, addr *ssa.Value, end uint64) {
		n := len(b.Values)
		limit := b.NewValueBefore(f, n, ssa.OpConst64, ssa.TypeI64, int64(end), nil)
		in := b.NewValueBefore(f, n+1, ssa.OpLtU64, ssa.TypeBool, 0, nil, addr, limit)
		b.NewValueBefore(f, n+2, ssa.OpInMemory, ssa.TypeMem, 0, nil, in)
	}
	blocks := slices.Clone(f.Blocks)
	for _, b := range blocks {
		values := b.Values
		b.Values = make([]*ssa.Value, 0, len(values))
		for _, v := range values {
			// The function for an atomic access has its test.
			if size, off, atomic, ok := em.memAccessShape(v); ok && !atomic {
				if end, tested := em.memReservedEnd(v, size, off, plans.access[v.ID]); tested {
					test(b, v.Args[0], end)
				}
			}
			b.Values = append(b.Values, v)
		}
	}
	for _, header := range blocks {
		entry := plans.loops[header.ID]
		if entry == nil {
			continue
		}
		for i, e := range header.Preds {
			if !entry.entering[i] {
				continue
			}
			// The tests of the edge have a block on it.
			b := f.NewBlock(ssa.BlockPlain)
			b.Preds, b.Succs = []ssa.Edge{e}, []ssa.Edge{{Block: header, Index: i}}
			e.Block.Succs[e.Index] = ssa.Edge{Block: b}
			header.Preds[i] = ssa.Edge{Block: b}
			value := func(op ssa.Op, k uint64, args ...*ssa.Value) *ssa.Value {
				return b.NewValueBefore(f, len(b.Values), op, ssa.TypeI64, int64(k), nil, args...)
			}
			for _, s := range entry.strides {
				terms := slices.Clone(s.terms) // there is one, or iv
				if s.iv != nil {
					terms = append(terms, memTerm{v: s.iv.Args[i], coef: s.scale})
				}
				var addr *ssa.Value
				for _, term := range terms {
					x := term.v
					if term.coef != 1 {
						x = value(ssa.OpMul64, 0, x, value(ssa.OpConst64, term.coef))
					}
					if addr != nil {
						x = value(ssa.OpAdd64, 0, addr, x)
					}
					addr = x
				}
				if s.c != 0 {
					addr = value(ssa.OpAdd64, 0, addr, value(ssa.OpConst64, s.c))
				}
				test(b, addr, t.linearMemoryLimit())
			}
		}
	}
}

func ssaTypesOf(types []wasm.ValType) []ssa.Type {
	out := make([]ssa.Type, len(types))
	for i, typ := range types {
		out[i] = ssaTypeOf(typ)
	}
	return out
}
