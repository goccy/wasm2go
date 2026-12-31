package ssa

import "errors"

// FuncBuilder helps construct a Func incrementally during lowering. It
// hides the bookkeeping of block ordering, value-id assignment, and
// edge wiring behind small typed methods.
//
// Usage pattern:
//
//	b := ssa.NewFuncBuilder("fn42", sig)
//	entry := b.NewBlock(BlockPlain)
//	b.SetEntry(entry)
//	b.SetCurrent(entry)
//	x := b.Const32(7)
//	y := b.Const32(35)
//	z := b.NewValue(OpAdd32, TypeI32, x, y)
//	b.FinishRet(z)
//	f, err := b.Func(), b.Err()
type FuncBuilder struct {
	f *Func
	// cur is the block new values are appended to. Set via SetCurrent.
	cur *Block
	// err is what Err returns.
	err error
	// offset is the Offset of new values and blocks. Set via SetOffset.
	offset uint32
}

// NewFuncBuilder starts a fresh builder for a function with the given
// name and signature.
func NewFuncBuilder(name string, sig FuncSig) *FuncBuilder {
	return &FuncBuilder{f: NewFunc(name, sig)}
}

// Func returns the underlying Func. Called once construction is complete.
func (b *FuncBuilder) Func() *Func { return b.f }

// Err returns an error if the function lacks something that was added to it
// while it had no current block.
func (b *FuncBuilder) Err() error { return b.err }

// NewBlock allocates a Block of the given kind and registers it on the
// function. Use SetCurrent to make it the target of subsequent value
// emits.
func (b *FuncBuilder) NewBlock(kind BlockKind) *Block {
	blk := b.f.NewBlock(kind)
	blk.Offset = b.offset
	return blk
}

// SetOffset sets the Offset of the values and blocks made from now on.
func (b *FuncBuilder) SetOffset(offset uint32) { b.offset = offset }

// SetEntry marks the function's entry block. Must be called exactly once.
func (b *FuncBuilder) SetEntry(blk *Block) { b.f.SetEntry(blk) }

// SetCurrent makes blk the target for subsequent value emits.
func (b *FuncBuilder) SetCurrent(blk *Block) { b.cur = blk }

// Current returns the currently-targeted block. If there is none, it is one
// outside of the function, and Err returns an error.
func (b *FuncBuilder) Current() *Block {
	if b.cur == nil {
		b.err = errors.New("ssa.FuncBuilder: no current block")
		b.cur = &Block{}
	}
	return b.cur
}

// Trap makes the current block end in a trap.
func (b *FuncBuilder) Trap() {
	cur := b.Current()
	cur.Kind, cur.Offset = BlockUnreachable, b.offset
}

// add appends a new value to the current block.
func (b *FuncBuilder) add(op Op, typ Type, args []*Value, auxInt int64, aux interface{}) *Value {
	cur := b.Current()
	v := b.f.newValue(op, typ, args, cur, auxInt, aux)
	v.Offset = b.offset
	cur.Values = append(cur.Values, v)
	return v
}

// NewValue appends a value to the current block, with the given op,
// result type, and operand list. The new value is returned so callers
// can chain.
func (b *FuncBuilder) NewValue(op Op, typ Type, args ...*Value) *Value {
	return b.add(op, typ, args, 0, nil)
}

// NewValueAuxInt is NewValue with a small immediate (used by OpConst*,
// OpLoad*, OpStore* offsets, etc).
func (b *FuncBuilder) NewValueAuxInt(op Op, typ Type, auxInt int64, args ...*Value) *Value {
	return b.add(op, typ, args, auxInt, nil)
}

// NewValueAux is NewValue with a boxed-object aux (used by OpCall*).
func (b *FuncBuilder) NewValueAux(op Op, typ Type, aux interface{}, args ...*Value) *Value {
	return b.add(op, typ, args, 0, aux)
}

// Const32 emits an i32 constant. Convenience wrapper.
func (b *FuncBuilder) Const32(v int32) *Value {
	return b.NewValueAuxInt(OpConst32, TypeI32, int64(v))
}

// Const64 emits an i64 constant. Convenience wrapper.
func (b *FuncBuilder) Const64(v int64) *Value {
	return b.NewValueAuxInt(OpConst64, TypeI64, v)
}

// Param emits a function-parameter accessor. AuxInt = parameter index.
// Typically called once per parameter at the start of the entry block.
func (b *FuncBuilder) Param(idx int, typ Type) *Value {
	return b.NewValueAuxInt(OpParam, typ, int64(idx))
}

// LinkPlain wires the current block (kind Plain) to a single successor.
func (b *FuncBuilder) LinkPlain(succ *Block) { AddEdge(b.Current(), succ) }

// LinkIf wires the current block (kind If) to its then/else successors
// and records the branch condition.
func (b *FuncBuilder) LinkIf(cond *Value, thenBlk, elseBlk *Block) {
	cur := b.Current()
	cur.Control = cond
	AddEdge(cur, thenBlk)
	AddEdge(cur, elseBlk)
}

// FinishRet marks the current block as Ret with the given return values
// as its last instructions. Subsequent values cannot be appended.
func (b *FuncBuilder) FinishRet(results ...*Value) {
	b.Current().Kind = BlockRet
	// Returned values are tracked via the last len(Results) slots; the
	// emit pass will pick them up. Store a synthetic OpCopy of each in
	// the block so the emit pass can find them in a canonical place.
	for _, r := range results {
		b.add(OpCopy, r.Type, []*Value{r}, 0, nil)
	}
}

// FinishThrow marks the current block as Throw: it raises exception tag tagIdx
// with the given operands. Mirrors FinishRet — the operands are stored as
// trailing OpCopy markers so the emit pass finds them in a canonical place.
func (b *FuncBuilder) FinishThrow(tagIdx uint32, operands ...*Value) {
	cur := b.Current()
	cur.Kind = BlockThrow
	cur.TagIndex = tagIdx
	cur.ThrowArgc = len(operands)
	for _, o := range operands {
		b.add(OpCopy, o.Type, []*Value{o}, 0, nil)
	}
}

// FinishRethrow marks the current block as a re-raise of the exception caught by
// the enclosing catch handler (the `rethrow` op). It is a BlockThrow carrying NO
// fresh operands (ThrowArgc stays 0, so every tail-marker consumer is
// unaffected) with the IsRethrow flag set, so the emit pass renders
// `panic(<current catch exc>)` rather than `panic(&wasmExc{Tag,Vals})`.
func (b *FuncBuilder) FinishRethrow() {
	cur := b.Current()
	cur.Kind = BlockThrow
	cur.IsRethrow = true
}
