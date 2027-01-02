package gcasm

import (
	"fmt"
	"slices"
	"testing"

	"github.com/goccy/wasm2go/internal/ssa"
	"github.com/goccy/wasm2go/internal/vecasm"
)

// TestInnerFunctions: a function is inner if the assembly of others calls it, and
// neither Go code of the output nor assembly made from it does.
func TestInnerFunctions(t *testing.T) {
	t.Parallel()
	const arch = "arm64"
	env := &vecasm.Env{Func: func(idx uint32) (string, ssa.FuncSig) { return fmt.Sprintf("fn%d", idx), ssa.FuncSig{} }}
	funcs, owner := map[uint32]*vecasm.Func{}, map[string]string{"fn9": "p"}
	for idx := range uint32(6) {
		b := ssa.NewFuncBuilder(fmt.Sprintf("fn%d", idx), ssa.FuncSig{})
		entry := b.NewBlock(ssa.BlockPlain)
		b.SetEntry(entry)
		b.SetCurrent(entry)
		if idx == 0 {
			for callee := range int64(5) {
				b.NewValueAuxInt(ssa.OpCallDirect, ssa.TypeInvalid, callee+1)
			}
		}
		b.FinishRet()
		f, err := vecasm.Compile(b.Func(), env, arch)
		if err != nil {
			t.Fatal(err)
		}
		funcs[idx], owner[fmt.Sprintf("fn%d", idx)] = f, "p"
	}
	overrides := map[string]*AsmOverride{"fn5": {}}
	// fn0 and fn1 have assembly of their own, so nothing builds their Go bodies. The
	// compiler makes the assembly of fn9, with a body inlined that calls fn4.
	fns := map[string][]*Fn{"": {
		{Name: "p.fn1", Insns: []Insn{{Text: "CALL\tp.fn1(SB)"}}},
		{Name: "p.fn9", Insns: []Insn{{Text: "CALL\tp.fn4(SB)"}}},
	}}
	named := map[string][]string{"": {"fn2"}, "fn0": {"fn1"}, "fn9": {"fn3"}}
	spec := slices.IndexFunc(allArchSpecs, func(spec archSpec) bool { return spec.name == arch })
	v, err := newVectorAsm(allArchSpecs[spec], funcs, overrides, fns, owner, named)
	if err != nil {
		t.Fatal(err)
	}
	for idx, want := range []bool{1: true, 5: false} {
		if got := v.inner(uint32(idx), fmt.Sprintf("fn%d", idx)); got != want {
			t.Errorf("fn%d is inner: %t, want %t", idx, got, want)
		}
	}
}
