package codegen

import (
	"cmp"
	"fmt"
	"go/ast"
	"slices"

	"github.com/goccy/wasm2go/internal/emit"
	"github.com/goccy/wasm2go/internal/ssa"
	"github.com/goccy/wasm2go/internal/wasm"
)

// Operations as functions.
//
// Some operations have no instructions in the assembly of a function's own (see
// internal/vecasm): a call through a table or of the host, one that lets the
// memory grow, and the like. For each of them there is a Go function that does
// this operation alone, and which the assembly calls like a helper. It is in the
// package of the Module, as the helpers are.

// operationKey is what makes two operations the same function.
type operationKey struct {
	op     ssa.Op
	auxInt int64
	aux    any
	sig    string
	offset any // of an atomic access, if it is a constant
}

// operation returns the name of the function that does v, and its signature. Its
// parameters are the operands of v.
func (t *translator) operation(v *ssa.Value) (string, ssa.FuncSig) {
	sig := ssa.FuncSig{Results: t.resultsOf(v)}
	key := operationKey{op: v.Op, auxInt: v.AuxInt, aux: v.Aux}
	// An atomic access is written for the offset that it has.
	var offset *ssa.Value
	for i, x := range v.Args {
		sig.Params = append(sig.Params, x.Type)
		if v.Op == ssa.OpAtomicCall && i == 1 {
			if offset = cmp.Or(ssaConstBase(x), ssaConstBase64(x)); offset != nil {
				key.offset = offset.AuxInt
			}
		}
	}
	key.sig = fmt.Sprint(sig)
	f := t.operations[key]
	if f == nil {
		b := ssa.NewFuncBuilder(fmt.Sprintf("op%d", len(t.operations)), sig)
		entry := b.NewBlock(ssa.BlockPlain)
		b.SetEntry(entry)
		b.SetCurrent(entry)
		var args, results []*ssa.Value
		for i, typ := range sig.Params {
			if i == 1 && offset != nil {
				args = append(args, b.NewValueAuxInt(offset.Op, typ, offset.AuxInt))
				continue
			}
			args = append(args, b.Param(i, typ))
		}
		op := b.NewValueAux(v.Op, v.Type, v.Aux, args...)
		op.AuxInt = v.AuxInt
		for i, typ := range sig.Results {
			if len(sig.Results) > 1 {
				results = append(results, b.NewValueAuxInt(ssa.OpSelect, typ, int64(i), op))
			} else {
				results = append(results, op)
			}
		}
		b.FinishRet(results...)
		f = b.Func()
		t.operations[key] = f
		t.operationOrder = append(t.operationOrder, key)
	}
	return t.fieldName(f.Name), sig
}

// keepOperations drops the functions for operations but the first n.
func (t *translator) keepOperations(n int) {
	for _, key := range t.operationOrder[n:] {
		delete(t.operations, key)
	}
	t.operationOrder = t.operationOrder[:n]
}

// resultsOf returns the types of the results of v.
func (t *translator) resultsOf(v *ssa.Value) []ssa.Type {
	switch v.Op {
	case ssa.OpCallImport:
		return ssaTypesOf(t.mod.FuncTypeOf(uint32(v.AuxInt)).Results)
	case ssa.OpCallIndirect:
		_, typeIdx := v.Indexes()
		return ssaTypesOf(t.mod.Types[typeIdx].Results)
	}
	if v.Type == ssa.TypeMem || emit.IsVoidAtomicStore(v) {
		return nil
	}
	return []ssa.Type{v.Type}
}

// emitOperations emits the functions that operation named.
func (t *translator) emitOperations() ([]ast.Decl, error) {
	var out []ast.Decl
	for _, key := range t.operationOrder {
		f := t.operations[key]
		body, err := newSSAEmitter(t).emitFuncBody(f)
		if err != nil {
			return nil, fmt.Errorf("the function for an operation: %w", err)
		}
		out = append(out, &ast.FuncDecl{
			Name: newID(t.fieldName(f.Name)),
			Type: t.funcSignature(wasm.FuncType{Params: valTypesOf(f.Sig.Params), Results: valTypesOf(f.Sig.Results)}, true),
			Body: body,
		})
	}
	return out, nil
}

// valTypesOf returns the types of WebAssembly for those of values that are no
// references.
func valTypesOf(types []ssa.Type) []wasm.ValType {
	numbers := []wasm.ValType{wasm.ValI32, wasm.ValI64, wasm.ValF32, wasm.ValF64, wasm.ValV128}
	var out []wasm.ValType
	for _, typ := range types {
		i := slices.IndexFunc(numbers, func(n wasm.ValType) bool { return ssaTypeOf(n) == typ })
		out = append(out, numbers[max(i, 0)]) // a condition is an i32
	}
	return out
}
