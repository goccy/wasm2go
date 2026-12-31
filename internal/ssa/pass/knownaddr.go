package pass

import (
	"slices"

	"github.com/goccy/wasm2go/internal/ssa"
)

// HideKnownAddresses is for what HideMemAddends does not reach: gc also learns
// that x is c where the program finds x equal to the constant c, and what else
// has a constant value there. Where this gives the address of a load or store a
// constant value and that, with the part of the static offset that gc sees, is
// limit or more, the comparison gets a c that gc does not see. It runs after
// HideMemAddends, with the same threshold.
//
// It takes one comparison with == or != at a time that ends a block, one of
// 64-bit values only where addresses have 64 bits (mem64), since the table of
// the hidden constants has elements of the size of an address, and follows
// what foldValue can compute. gc concludes more: from several comparisons,
// from a range, a switch or a branch on the value itself, for a difference,
// and for an equal value that the program computes or loads again.
func HideKnownAddresses(f *ssa.Func, mem64 bool, threshold, limit uint64) {
	var dominated map[*ssa.Block][]*ssa.Block // by the immediate dominator
	for _, b := range f.Blocks {
		cmp, equal := equality(b)
		if equal == nil || !mem64 && cmp.Args[0].Type == ssa.TypeI64 {
			continue
		}
		if dominated == nil {
			dominated = map[*ssa.Block][]*ssa.Block{}
			idom := ssa.Dominators(f)
			for _, d := range f.Blocks {
				if up := idom[d.ID]; up != nil && up != d {
					dominated[up] = append(dominated[up], d)
				}
			}
		}
		known := knownValues{}
		known.add(cmp)
		if known.reachLimit(equal, dominated, threshold, limit) {
			hideConst(f, cmp)
		}
	}
}

// equality returns the comparison of a value with a constant that ends b, and
// the block that is reached only where they are equal, or nil.
func equality(b *ssa.Block) (*ssa.Value, *ssa.Block) {
	if b.Kind != ssa.BlockIf || b.Control == nil {
		return nil, nil
	}
	cmp := peelCopies(b.Control)
	var equal *ssa.Block
	switch cmp.Op {
	case ssa.OpEq32, ssa.OpEq64:
		equal = b.Succs[0].Block
	case ssa.OpNe32, ssa.OpNe64:
		equal = b.Succs[1].Block
	default:
		return nil, nil
	}
	if constArg(cmp) < 0 || len(equal.Preds) != 1 {
		return nil, nil
	}
	return cmp, equal
}

// constArg returns which operand of v is a constant, or -1.
func constArg(v *ssa.Value) int {
	for i, arg := range v.Args {
		if _, ok := intConst(peelCopies(arg)); ok {
			return i
		}
	}
	return -1
}

// hideConst hides the constant operand of the comparison cmp from gc.
func hideConst(f *ssa.Func, cmp *ssa.Value) {
	b, i := cmp.Block, constArg(cmp)
	c := peelCopies(cmp.Args[i])
	op := ssa.OpHiddenConst32
	if c.Op == ssa.OpConst64 {
		op = ssa.OpHiddenConst64
	}
	cmp.Args[i] = b.NewValueBefore(f, slices.Index(b.Values, cmp), op, c.Type, c.AuxInt, nil)
}

// knownValues holds the constant that a value is where a comparison holds, or
// nil for a value that is none, as far as they were asked for.
type knownValues map[*ssa.Value]*ssa.Value

// add adds what the comparison cmp says: that x is c, and so what y is if x is
// the sum of y and a constant.
func (known knownValues) add(cmp *ssa.Value) {
	i := constArg(cmp)
	c, _ := intConst(peelCopies(cmp.Args[i]))
	for x := peelCopies(cmp.Args[1-i]); ; {
		known[x] = &ssa.Value{Op: ssa.OpConst64, Type: x.Type, AuxInt: c}
		if x.Type != ssa.TypeI64 {
			known[x].Op, known[x].AuxInt = ssa.OpConst32, int64(int32(c))
		}
		if x.Op != ssa.OpAdd32 && x.Op != ssa.OpAdd64 {
			return
		}
		i := constArg(x)
		if i < 0 {
			return
		}
		addend, _ := intConst(peelCopies(x.Args[i]))
		c -= addend
		x = peelCopies(x.Args[1-i])
	}
}

// value returns the constant that v is, or nil.
func (known knownValues) value(v *ssa.Value) *ssa.Value {
	v = peelCopies(v)
	if _, ok := intConst(v); ok {
		return v
	}
	c, asked := known[v]
	if asked || v.Op == ssa.OpPhi || len(v.Args) == 0 {
		return c
	}
	known[v] = nil
	args := make([]*ssa.Value, len(v.Args))
	for i, arg := range v.Args {
		if args[i] = known.value(arg); args[i] == nil {
			return nil
		}
	}
	if c = (&ssa.Value{Op: conversion(v), Type: v.Type, AuxInt: v.AuxInt, Args: args}); !foldValue(c) {
		return nil
	}
	known[v] = c
	return c
}

// conversion returns the op of v, for a conversion between 32 and 64 bits,
// which the lowering makes a call of a helper, the one that foldValue knows.
func conversion(v *ssa.Value) ssa.Op {
	if v.Op == ssa.OpHelperCall {
		switch v.Aux {
		case "i64_extend_i32_s":
			return ssa.OpExtend32To64S
		case "i64_extend_i32_u":
			return ssa.OpExtend32To64U
		case "i32_wrap_i64":
			return ssa.OpTrunc64To32
		}
	}
	return v.Op
}

// reachLimit reports whether b, or a block that it dominates, has an access as
// HideKnownAddresses describes it.
func (known knownValues) reachLimit(b *ssa.Block, dominated map[*ssa.Block][]*ssa.Block, threshold, limit uint64) bool {
	for _, v := range b.Values {
		if !isLinearLoad(v.Op) && !isLinearStore(v.Op) {
			continue
		}
		if _, ok := intConst(peelCopies(v.Args[0])); ok {
			continue // the emitter sees to it
		}
		c := known.value(v.Args[0])
		if c == nil {
			continue
		}
		addr := uint64(c.AuxInt)
		if c.Type != ssa.TypeI64 {
			addr = uint64(uint32(c.AuxInt))
		}
		if off := uint64(v.AuxInt); off < threshold {
			addr += off
		}
		if addr >= limit {
			return true
		}
	}
	for _, d := range dominated[b] {
		if known.reachLimit(d, dominated, threshold, limit) {
			return true
		}
	}
	return false
}
