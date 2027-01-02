package pass

import (
	"slices"

	"github.com/goccy/wasm2go/internal/ssa"
)

// BranchFold rewrites every BlockIf whose condition is a known constant
// into a BlockPlain that jumps unconditionally to the taken successor.
//
// The not-taken edge is deleted — including the phi argument it
// contributed to the successor — and any block left unreachable from the
// entry is dropped. ConstProp must run first so a constant condition is
// actually an OpConst* value; running BranchFold in the same fixpoint
// loop lets a fold expose a constant branch that the next pass folds
// again.
//
// A malformed rewrite is not a correctness hazard: the caller re-runs
// ssa.Verify after the pipeline and falls back to the legacy compiler on
// any violation.
func BranchFold(f *ssa.Func) bool {
	changed := false
	for _, b := range f.Blocks {
		if b.Kind != ssa.BlockIf || b.Control == nil || len(b.Succs) != 2 {
			continue
		}
		c := b.Control
		if c.Op != ssa.OpConst32 && c.Op != ssa.OpConst64 {
			continue
		}
		// BlockIf: Succs[0] = then, Succs[1] = else; a non-zero
		// condition takes the then-edge.
		notTaken := 1
		if c.AuxInt == 0 {
			notTaken = 0
		}
		removeEdge(b, notTaken)
		b.Kind = ssa.BlockPlain
		b.Control = nil
		changed = true
	}
	if changed {
		removeUnreachable(f)
	}
	return changed
}

// removeEdge deletes the s-th edge out of src. It drops the phi argument
// that the block it leads to held for it, removes the pred/succ entries
// on both blocks, and repairs the Edge.Index back-references that the
// removal shifted.
func removeEdge(src *ssa.Block, s int) {
	dst, p := src.Succs[s].Block, src.Succs[s].Index
	for _, v := range dst.Values {
		if v.Op == ssa.OpPhi {
			v.Args = slices.Delete(v.Args, p, p+1)
		}
	}
	dst.Preds = slices.Delete(dst.Preds, p, p+1)
	for i, e := range dst.Preds[p:] {
		e.Block.Succs[e.Index].Index = p + i
	}
	src.Succs = slices.Delete(src.Succs, s, s+1)
	for i, e := range src.Succs[s:] {
		e.Block.Preds[e.Index].Index = s + i
	}
}

// removeUnreachable drops every block not reachable from f.Entry,
// detaching their outgoing edges first so phi nodes in surviving
// successors stay consistent.
func removeUnreachable(f *ssa.Func) {
	reach := map[*ssa.Block]bool{f.Entry: true}
	work := []*ssa.Block{f.Entry}
	for len(work) > 0 {
		b := work[len(work)-1]
		work = work[:len(work)-1]
		for _, e := range b.Succs {
			if !reach[e.Block] {
				reach[e.Block] = true
				work = append(work, e.Block)
			}
		}
	}
	for _, b := range f.Blocks {
		if reach[b] {
			continue
		}
		for len(b.Succs) > 0 {
			removeEdge(b, 0)
		}
	}
	kept := f.Blocks[:0]
	for _, b := range f.Blocks {
		if reach[b] {
			kept = append(kept, b)
		}
	}
	f.Blocks = kept
}
