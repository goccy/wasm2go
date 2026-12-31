package ssa

import "slices"

// MayGrowMemory reports whether OpMemSize may give more after the op than
// before it: the op grows the memory, calls what may, or synchronizes with
// another thread that did.
func (op Op) MayGrowMemory() bool {
	switch op {
	case OpMemGrow, OpCallDirect, OpCallIndirect, OpCallImport, OpAtomicCall:
		return true
	}
	return false
}

// MayGrowBefore reports whether the memory may grow on a way from size, a read
// of its size, to v, a value of blk, or to the end of blk if v is nil. Every
// way there comes through size.
func MayGrowBefore(size *Value, blk *Block, v *Value) bool {
	grows := func(vals []*Value) bool {
		return slices.ContainsFunc(vals, func(v *Value) bool { return v.Op.MayGrowMemory() })
	}
	end := len(blk.Values)
	if v != nil {
		end = slices.Index(blk.Values, v)
	}
	def := slices.Index(size.Block.Values, size)
	if blk == size.Block {
		return grows(blk.Values[def:end])
	}
	if grows(size.Block.Values[def:]) || grows(blk.Values[:end]) {
		return true
	}
	seen := map[*Block]bool{size.Block: true}
	for work := []*Block{blk}; len(work) > 0; {
		b := work[len(work)-1]
		work = work[:len(work)-1]
		for _, e := range b.Preds {
			if seen[e.Block] {
				continue
			}
			if grows(e.Block.Values) {
				return true
			}
			seen[e.Block] = true
			work = append(work, e.Block)
		}
	}
	return false
}
