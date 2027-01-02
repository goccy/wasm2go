// Package emit holds the backend-neutral analyses that an SSA-driven
// code emitter needs: usage counting, hoisting decisions, phi staging,
// and the trivial SSA-only predicates those decisions rely on.
//
// Anything Go-syntax specific (Go-AST construction, identifier names,
// type spellings) stays in internal/codegen. Per-architecture assembly
// generation is the internal/gcasm backend (which captures gc's `-S`
// output and transforms it). emit is the analysis layer they share.
package emit

import (
	"slices"
	"strings"

	"github.com/goccy/wasm2go/internal/ssa"
)

// ComputeValueUsage returns a map ValueID → number of times the value
// is referenced as an argument (across all blocks) plus once per Block
// Control that references it. A comparison that only Controls reference
// counts as unused, since each of them writes it again (ComparesInts).
// Used to decide when to hoist a value into a local variable vs inline
// it at the use site.
func ComputeValueUsage(f *ssa.Func) map[ssa.ValueID]int {
	uses := map[ssa.ValueID]int{}
	for _, blk := range f.Blocks {
		for _, v := range blk.Values {
			for _, a := range v.Args {
				if a == nil {
					continue
				}
				uses[a.ID]++
			}
		}
	}
	for _, blk := range f.Blocks {
		if c := blk.Control; c != nil && (uses[c.ID] > 0 || !ComparesInts(c.Op)) {
			uses[c.ID]++
		}
	}
	return uses
}

// ComputeHoist decides which values need a hoisted local. A value is
// hoisted when:
//   - it is a phi (assigned on predecessor edges, read elsewhere), or one
//     of several results of a call (assigned with the others);
//   - it is a side-effecting value that yields a usable scalar (a call
//     returning a value) — must be emitted once, not re-inlined;
//   - it is a memory load — the IR has no Mem token, so a load relies
//     on statement order; inlining a single-use load could float it
//     past an intervening store;
//   - it is a conversion to an f16, which takes a statement;
//   - it is the size of the memory, and the memory may grow before a place
//     where the size would be written inline;
//   - it is referenced two or more times;
//   - it is computed before an innermost loop that uses it, or is the operand
//     of a comparison that is written more than once, and takes more than one
//     instruction (isOneInstruction);
//   - the expression would get too deep (maxExprDepth).
//
// Params are never hoisted (they are bound to the parameter names /
// argument slots provided by the calling convention).
//
// Additionally, the value-side argument of every narrowing store is
// force-hoisted. The Go emitter renders narrowing stores as
// `*(*uint8)(...) = uint8(vN)` and the truncating cast must be a
// runtime conversion — an inlined constant operand would trip Go's
// compile-time constant-overflow check. Force-hoisting args[1]
// guarantees the operand is always a typed local variable. The asm
// emitter does not face the constant-overflow constraint, but
// hoisting these values is harmless there (and keeps the two
// backends' hoist sets identical, which simplifies golden tests).
func ComputeHoist(f *ssa.Func, usage map[ssa.ValueID]int) map[ssa.ValueID]bool {
	hoist := map[ssa.ValueID]bool{}
	for _, blk := range f.Blocks {
		for _, v := range blk.Values {
			switch {
			case v.Op == ssa.OpPhi, v.Op == ssa.OpSelect:
				hoist[v.ID] = true
			case v.Op == ssa.OpParam:
				// never hoisted
			case v.HasSideEffect():
				if IsScalarType(v.Type) && !IsVoidAtomicStore(v) {
					hoist[v.ID] = true
				}
			case IsLoadOp(v.Op), v.Op == ssa.OpHelperCall && v.Aux == "f32_to_f16_bits":
				hoist[v.ID] = true
			case usage[v.ID] >= 2:
				hoist[v.ID] = true
			}
		}
	}
	for _, blk := range f.Blocks {
		for _, v := range blk.Values {
			if IsNarrowingStore(v) {
				if len(v.Args) >= 2 && v.Args[1] != nil {
					hoist[v.Args[1].ID] = true
				}
				continue
			}
			// Atomic stores render as `atomic.StoreUint32(ptr, uint32(vN))`;
			// the unsigned cast needs a typed-variable operand for the same
			// constant-overflow reason as narrowing stores (uint32 of a
			// negative constant is a compile-time error, uint32 of a typed
			// local is a runtime conversion).
			if IsVoidAtomicStore(v) && len(v.Args) >= 3 && v.Args[2] != nil {
				hoist[v.Args[2].ID] = true
			}
		}
	}
	hoistRepeated(f, usage, hoist)
	hoistDeep(f, hoist)
	hoistMemSizes(f, hoist)
	return hoist
}

// hoistRepeated adds to hoist the values that would be computed again and again
// if they were written inline: one that a loop uses and that is computed before
// it, and an operand of a comparison that is written more than once. Only loops
// with no loop in them count: in another one the variable would take a register
// from the loops in it.
func hoistRepeated(f *ssa.Func, usage map[ssa.ValueID]int, hoist map[ssa.ValueID]bool) {
	loops := ssa.InnermostLoops(f)
	use := func(v *ssa.Value, blk *ssa.Block, again bool) {
		loop := loops[blk.ID]
		again = again || loop != nil && loops[v.Block.ID] != loop
		// The fusion of vector operations needs their expressions whole.
		if again && v.Op != ssa.OpSimdCall && !isOneInstruction(v, hoist) {
			hoist[v.ID] = true
		}
	}
	written := map[*ssa.Value]bool{} // the comparisons, by a branch
	for _, blk := range f.Blocks {
		for _, v := range blk.Values {
			for i, a := range v.Args {
				if v.Op == ssa.OpPhi {
					use(a, blk.Preds[i].Block, false)
				} else {
					use(a, blk, false)
				}
			}
		}
		switch c := blk.Control; {
		case c == nil:
		case ComparesInts(c.Op):
			for _, a := range c.Args {
				use(a, blk, written[c] || usage[c.ID] > 0)
			}
			written[c] = true
		default:
			use(c, blk, false)
		}
	}
}

// isOneInstruction reports whether v is an integer operation that Go has, or a
// conversion between 32 and 64 bits, on variables and constants. To compute it
// again costs no more than to load it from the stack, where a variable for it
// may end up, or push another one.
func isOneInstruction(v *ssa.Value, hoist map[ssa.ValueID]bool) bool {
	for _, a := range v.Args {
		if len(a.Args) > 0 && !hoist[a.ID] {
			return false
		}
	}
	return v.Op != ssa.OpHelperCall || v.Aux == "i64_extend_i32_s" || v.Aux == "i64_extend_i32_u" || v.Aux == "i32_wrap_i64"
}

// maxExprDepth is the most values that an expression has one within the other.
// What writes, prints or compiles an expression recurses over it, so without a
// limit a module could exhaust the stack, whose overflow no recover catches.
// The time of go/printer grows with the square of the depth, which is why the
// limit is no larger. The deepest expression of the programs that this was
// tried with (perl, llama.cpp, SpiderMonkey, googlesql) has 66 values.
const maxExprDepth = 200

// hoistDeep adds to hoist the values at which an expression reaches
// maxExprDepth. hoist has the phis already, so no value is its own operand.
func hoistDeep(f *ssa.Func, hoist map[ssa.ValueID]bool) {
	depth := make([]int, len(f.Values)) // 0 for a value not reached yet
	var stack []*ssa.Value
	for _, blk := range f.Blocks {
		for _, v := range blk.Values {
			for stack = append(stack, v); len(stack) > 0; {
				v := stack[len(stack)-1]
				d, operands := 1, len(stack)
				for _, a := range v.Args {
					switch {
					case a == nil || hoist[a.ID]:
					case depth[a.ID] == 0:
						stack = append(stack, a)
					default:
						d = max(d, depth[a.ID]+1)
					}
				}
				if len(stack) > operands {
					continue // v again after its operands
				}
				stack = stack[:len(stack)-1]
				depth[v.ID] = d
				if d >= maxExprDepth && IsScalarType(v.Type) {
					hoist[v.ID] = true
				}
			}
		}
	}
}

// hoistMemSizes adds to hoist, which has all other values to hoist, each read
// of the memory's size that would come after a growth if it were written
// inline.
func hoistMemSizes(f *ssa.Func, hoist map[ssa.ValueID]bool) {
	var sizes []*ssa.Value
	mayGrow := false
	for _, blk := range f.Blocks {
		for _, v := range blk.Values {
			mayGrow = mayGrow || v.Op.MayGrowMemory()
			if v.Op == ssa.OpMemSize && !hoist[v.ID] {
				sizes = append(sizes, v)
			}
		}
	}
	if !mayGrow || len(sizes) == 0 {
		return
	}
	// The uses of each value: in blk by v, or at the end of blk if v is nil.
	type use struct {
		blk *ssa.Block
		v   *ssa.Value
	}
	uses := map[*ssa.Value][]use{}
	for _, blk := range f.Blocks {
		for _, v := range blk.Values {
			for i, a := range v.Args {
				if v.Op == ssa.OpPhi {
					uses[a] = append(uses[a], use{blk: blk.Preds[i].Block})
				} else {
					uses[a] = append(uses[a], use{blk, v})
				}
			}
		}
		if blk.Control != nil {
			uses[blk.Control] = append(uses[blk.Control], use{blk: blk})
		}
	}
	// late reports whether the memory may grow between size and a place where
	// the expression of v, which has size in it, is written.
	var late func(size, v *ssa.Value) bool
	late = func(size, v *ssa.Value) bool {
		inline := !hoist[v.ID] && !v.HasSideEffect() && len(uses[v]) > 0
		if !inline && ssa.MayGrowBefore(size, v.Block, v) {
			return true
		}
		return slices.ContainsFunc(uses[v], func(u use) bool {
			if u.v != nil {
				return inline && late(size, u.v)
			}
			again := ComparesInts(v.Op) && u.blk.Control == v
			return (inline || again) && ssa.MayGrowBefore(size, u.blk, nil)
		})
	}
	for _, size := range sizes {
		if late(size, size) {
			hoist[size.ID] = true
		}
	}
}

// ComparesInts reports whether op compares two integers. Such a comparison is
// written again, with its operands, as the condition of each branch it
// decides, even if it is hoisted.
func ComparesInts(op ssa.Op) bool {
	switch op {
	case ssa.OpEq32, ssa.OpEq64, ssa.OpNe32, ssa.OpNe64,
		ssa.OpLtS32, ssa.OpLtS64, ssa.OpLeS32, ssa.OpLeS64,
		ssa.OpLtU32, ssa.OpLtU64, ssa.OpLeU32, ssa.OpLeU64:
		return true
	}
	return false
}

// ComputeStagedPhis returns the phis whose edge-copies must go through
// a parallel-copy staging temp. A phi P needs staging iff, on some
// incoming edge, the right-hand side of P (or of a sibling phi
// assigned on the same edge) reads a phi that is itself a target on
// that edge — the loop-back-edge swap hazard. if/else merges, where
// the only target on an edge is the merge phi itself and the RHS
// comes from outside, never trip this and get a plain direct copy.
func ComputeStagedPhis(f *ssa.Func, hoist map[ssa.ValueID]bool) map[ssa.ValueID]bool {
	staged := map[ssa.ValueID]bool{}
	for _, succ := range f.Blocks {
		var phis []*ssa.Value
		targets := map[ssa.ValueID]bool{}
		for _, v := range succ.Values {
			if v.Op == ssa.OpPhi {
				phis = append(phis, v)
				targets[v.ID] = true
			}
		}
		if len(phis) == 0 {
			continue
		}
		for predIdx := range succ.Preds {
			conflict := false
			for _, phi := range phis {
				if predIdx >= len(phi.Args) {
					continue
				}
				src := phi.Args[predIdx]
				if src == nil || src == phi {
					continue
				}
				refs := map[ssa.ValueID]bool{}
				CollectHoistedRefs(src, hoist, refs)
				for id := range refs {
					// Self-reference (phi A's RHS reads phi A's
					// own value through its iter chain — the
					// canonical loop carry shape) is NOT a swap
					// hazard. The phi's old value flows through
					// the iter slot which is already computed
					// and stored before this edge-copy runs; we
					// then overwrite the phi's slot with the
					// iter value with no need for a temp.
					//
					// Cross-phi reference (phi A's RHS reads phi
					// B with B != A) IS a hazard: writing B
					// first changes what A's read sees, and
					// vice versa. That's the case that needs
					// staging.
					if targets[id] && id != phi.ID {
						conflict = true
					}
				}
			}
			if conflict {
				for _, phi := range phis {
					staged[phi.ID] = true
				}
				break
			}
		}
	}
	return staged
}

// CollectHoistedRefs walks v and gathers the IDs of every hoisted
// value the emitted expression for v would reference. A hoisted value
// is emitted by name, so recursion stops there; a non-hoisted value
// is inlined, so its operands are walked.
func CollectHoistedRefs(v *ssa.Value, hoist map[ssa.ValueID]bool, out map[ssa.ValueID]bool) {
	if v == nil {
		return
	}
	if hoist[v.ID] {
		out[v.ID] = true
		return
	}
	for _, a := range v.Args {
		CollectHoistedRefs(a, hoist, out)
	}
}

// IsScalarType reports whether t is an emittable scalar value type
// (a real Go value, not the Mem state token, Tuple, or Invalid).
func IsScalarType(t ssa.Type) bool {
	switch t {
	case ssa.TypeI32, ssa.TypeI64, ssa.TypeF32, ssa.TypeF64, ssa.TypeBool, ssa.TypeV128, ssa.TypeRef:
		// v128 and references count: a [2]uint64 or an any works as a
		// hoisted local exactly like a scalar does.
		return true
	}
	return false
}

// IsLoadOp reports whether op is a memory-or-global read that must be
// preserved in statement order. Loads are not flagged HasSideEffect
// (they don't write state) but must still be ordered relative to
// stores/calls; ComputeHoist force-hoists them so they emit as
// in-order statements.
//
// Note: a similar predicate exists in internal/ssa for the
// memory-classification pass. That one tracks only true linear-memory
// loads (no OpGlobalGet) because globals don't participate in the
// memory model it analyzes. This predicate, used by the hoist
// decision, must include OpGlobalGet because globals are observable
// across calls and the emitter relies on statement-order semantics
// to keep them sound.
func IsLoadOp(op ssa.Op) bool {
	switch op {
	case ssa.OpExcPending, ssa.OpExcTag, ssa.OpExcVal:
		// Reads of the module's exception state: a call or a raise can
		// change them, so they must not float across one.
		return true
	case ssa.OpLoad8U, ssa.OpLoad8S, ssa.OpLoad16U, ssa.OpLoad16S,
		ssa.OpLoad32, ssa.OpLoad32U, ssa.OpLoad32S, ssa.OpLoad64,
		ssa.OpLoadF32, ssa.OpLoadF64,
		ssa.OpGlobalGet,
		// OpLocalGet reads a mutable local var (EH mutable-locals mode); it
		// must emit as an in-order statement, not be reused across an
		// intervening OpLocalSet.
		ssa.OpLocalGet:
		return true
	}
	return false
}

// IsVoidAtomicStore reports whether v is an OpAtomicCall atomic store.
// The lowering never pushes a store's result (wasm atomic stores leave
// nothing on the operand stack), so the value only ever appears in
// statement position. It must NOT be hoisted: the Go emitter renders
// the full-width forms as sync/atomic Store intrinsics, which yield no
// value, so a hoisted `vN = <store>` would not compile. (The remaining
// sub-word store helpers still return a dummy scalar; discarding it in
// an expression statement is fine.)
func IsVoidAtomicStore(v *ssa.Value) bool {
	if v == nil {
		return false
	}
	name, _ := v.Aux.(string)
	switch v.Op {
	case ssa.OpAtomicCall:
		return strings.HasPrefix(name, "atomicStore")
	case ssa.OpSimdMemCall:
		// SIMD stores are void too: they must stay in statement position
		// rather than being hoisted into a dummy result variable. Both
		// pointer widths spell the same store family — missing the
		// memory64 prefix here hoisted every m64 store into `vN = ...`
		// form, which kept it out of window fusion entirely.
		return strings.HasPrefix(name, "simd_v128_store") ||
			strings.HasPrefix(name, "simd_m64_v128_store")
	}
	return false
}

// IsNarrowingStore reports whether v is a memory store that writes
// strictly fewer bits than its value argument carries. Such stores
// need their value operand hoisted into a typed local so a backend
// that lowers the narrowing as a typed cast (e.g. the Go backend's
// `uint8(vN)`) sees a runtime conversion rather than a literal that
// would trigger compile-time overflow checks.
func IsNarrowingStore(v *ssa.Value) bool {
	if v == nil || len(v.Args) < 2 || v.Args[1] == nil {
		return false
	}
	var elemBits int
	switch v.Op {
	case ssa.OpStore8:
		elemBits = 8
	case ssa.OpStore16:
		elemBits = 16
	case ssa.OpStore32:
		elemBits = 32
	case ssa.OpStore64:
		elemBits = 64
	case ssa.OpStoreF32:
		elemBits = 32
	case ssa.OpStoreF64:
		elemBits = 64
	default:
		return false
	}
	return elemBits < v.Args[1].Type.Bits()
}
