package pass

import "github.com/goccy/wasm2go/internal/ssa"

// ReassocConstAdds folds Add(Add(x, c1), c2) into Add(x, c1+c2)
// (mod 2^32 / mod 2^64, exactly wasm's adds). The pointer-bump chains
// of a loop whose body the module's compiler unrolled have this shape —
// i32 addresses on wasm32, i64 on memory64 — and the memory-addend and
// bounds passes peel only one constant level: without reassociation
// their loads would not share a base. The i64 arm is memory64-only
// (wide): on wasm32 the i64 adds are ordinary scalar arithmetic, and
// rewriting them shifts downstream code shapes for no addressing
// benefit.
func ReassocConstAdds(f *ssa.Func, wide bool) bool {
	changed := false
	for _, b := range f.Blocks {
		for i, v := range b.Values {
			if v == nil || len(v.Args) != 2 {
				continue
			}
			var constOp ssa.Op
			var typ ssa.Type
			var wrap func(a, b int64) int64
			switch v.Op {
			case ssa.OpAdd32:
				constOp, typ = ssa.OpConst32, ssa.TypeI32
				wrap = func(a, b int64) int64 { return int64(int32(uint32(a) + uint32(b))) }
			case ssa.OpAdd64:
				if !wide {
					continue
				}
				constOp, typ = ssa.OpConst64, ssa.TypeI64
				wrap = func(a, b int64) int64 { return int64(uint64(a) + uint64(b)) }
			default:
				continue
			}
			inner, c2 := v.Args[0], v.Args[1]
			if c2 == nil || c2.Op != constOp {
				inner, c2 = c2, inner
			}
			if c2 == nil || c2.Op != constOp || inner == nil || inner.Op != v.Op || len(inner.Args) != 2 {
				continue
			}
			x, c1 := inner.Args[0], inner.Args[1]
			if c1 == nil || c1.Op != constOp {
				x, c1 = c1, x
			}
			if c1 == nil || c1.Op != constOp {
				continue
			}
			sumC := b.NewValueBefore(f, i, constOp, typ, wrap(c1.AuxInt, c2.AuxInt), nil)
			v.Args[0] = x
			v.Args[1] = sumC
			changed = true
		}
	}
	return changed
}
