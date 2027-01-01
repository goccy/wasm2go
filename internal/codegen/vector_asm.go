package codegen

import (
	"errors"

	"github.com/goccy/wasm2go/internal/ssa"
	"github.com/goccy/wasm2go/internal/vecasm"
	"github.com/goccy/wasm2go/internal/wasm"
)

// addVectorAsm makes the assembly of a function that computes with vectors. It
// makes none where there is none yet for something in the function, whose
// assembly then comes from its Go body, as that of the others.
func (t *translator) addVectorAsm(f *ssa.Func, funcIdx uint32) error {
	if t.opts.PureOnly || t.opts.FuseLoops || t.opts.StepBudget || t.accessesHaveLines() || t.mod.Memory64() ||
		t.goBodies[funcIdx] || t.tailReached(funcIdx) || !vecasm.HasVectors(f) {
		return nil
	}
	env := &vecasm.Env{
		Name:   t.fieldName,
		Global: t.globalField,
		Func: func(idx uint32) (string, ssa.FuncSig) {
			ft := t.mod.FuncTypeOf(idx)
			return t.funcName(idx), ssa.FuncSig{Params: ssaTypesOf(ft.Params), Results: ssaTypesOf(ft.Results)}
		},
	}
	for _, arch := range vecasm.Architectures() {
		body, err := vecasm.Compile(f, env, arch)
		if unsupported := (vecasm.Unsupported)(""); errors.As(err, &unsupported) {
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

func ssaTypesOf(types []wasm.ValType) []ssa.Type {
	out := make([]ssa.Type, len(types))
	for i, typ := range types {
		out[i] = ssaTypeOf(typ)
	}
	return out
}
