package codegen

import (
	"go/ast"
	"go/token"
	"math/bits"
	"slices"

	"github.com/goccy/wasm2go/internal/ssa"
)

// Counted loops
//
// A loop that is known at its entry to go around n times compares the addresses
// of all iterations there, where memory is a reservation (see "Memory64 bounds
// checks" in emit_memguard.go).
//
// Take a loop L that only computes and loads: none of its values has a side
// effect, the only cycle in it is the one through its header, and its only exit
// is at the end of its only latch, which goes around while x != y. Let x-y be
// first + j*d, modulo 2^64, in the iterations j = 0, 1, ..., for a constant
// d = 2^k * m with m odd. The last iteration, n, is the smallest j where that is
// 0, so -first/m, the product with the inverse of m, is 2^k * n. Rotated right
// by k it is n. Where the product is no multiple of 2^k the loop never ends, and
// the rotation gives at least 2^(64-k). For a comparison of 32-bit values all
// terms are multiplied by 2^32, and the rotation is by 32 more.
//
// An access whose block dominates the latch runs in every iteration, at the
// address a + j*D for an a that the entry knows. Where D is a positive constant,
// the edges that enter L trap unless
//
//	n <= last/D && a <= last-n*D
//
// for the last address below a limit that is not 0. Then no sum wraps and every
// address is below the limit: no iteration needs a comparison, whichever loads gc
// keeps. Else the address of some iteration is not below the limit: the loop would
// have trapped there, or at a load before it with the same trap, and nothing it did
// until then can be observed. Only the step budget (Options.StepBudget) could have
// run out first, so its loops are not counted.
//
// What the code before L did can be observed. If gc knew that the entry traps, it
// would drop the loads whose values are used only after it, and not trap where
// such a load is out of bounds, but after the stores that follow the load. So gc
// must not be able to prove that it does: the entry traps if a value is greater
// than a constant that gc does not know (constsIndexExpr), and that constant may
// be the largest number, for all gc knows.

// memCountShiftMax is the largest k of a counted loop: every limit is below
// 2^(64-k) then (memReserveMax64).
const memCountShiftMax = 16

// memCount says how often a counted loop goes around: the value of around when
// the loop is entered, rotated right by shift.
type memCount struct {
	around memStride
	shift  int
}

// memRangeOf reports whether v is an access of a counted loop that the loop's
// entry edges check for all iterations, and how.
func (em *ssaEmitter) memRangeOf(li *memLoopInfo, v *ssa.Value) (*memLoop, memStride, bool) {
	size, off, atomic, ok := em.memAccessShape(v)
	if !ok || atomic || off+size < off || off+size > linearMemoryGuardBytes || v.Block == nil ||
		em.vectorTests || em.t.accessesHaveLines() || em.t.opts.StepBudget || em.t.memInstanceLimit() ||
		em.t.linearMemoryLimit() == 0 {
		return nil, memStride{}, false
	}
	l, s, ok := li.strideAt(v.Block, v.Args[0], nil)
	if !ok || l.count == nil || s.advance == 0 || s.advance > linearMemoryGuardBytes {
		return nil, memStride{}, false
	}
	return l, s, true
}

// countOf returns how often l goes around if it is a counted loop, or nil.
func (li *memLoopInfo) countOf(l *memLoop) *memCount {
	if len(l.latches) != 1 {
		return nil
	}
	latch := l.latches[0]
	cond := memPeelCopies(latch.Control)
	if latch.Kind != ssa.BlockIf || cond == nil || latch.Succs[0].Block != l.header || l.body[latch.Succs[1].Block.ID] ||
		slices.ContainsFunc(latch.Values, (*ssa.Value).HasSideEffect) || !li.startReachedFirst(l, latch) {
		return nil
	}
	narrow := 0
	switch cond.Op {
	case ssa.OpNe64:
	case ssa.OpNe32:
		narrow = 32
	default:
		return nil
	}
	_, s, ok := li.strideAt(latch, cond.Args[0], cond.Args[1])
	d := s.advance << narrow
	shift := bits.TrailingZeros64(d)
	if !ok || d == 0 || shift-narrow > memCountShiftMax {
		return nil
	}
	m := uint64(int64(d) >> shift)
	inverse := m // in the lowest 3 bits; each step doubles them
	for range 5 {
		inverse *= 2 - m*inverse
	}
	k := -inverse << narrow
	for i := range s.terms {
		s.terms[i].coef *= k
	}
	s.scale *= k
	s.c *= k
	return &memCount{around: s, shift: shift}
}

// memRangeGuards returns the checks of entry's ranges on the header's
// predecessor edge predIdx.
func (em *ssaEmitter) memRangeGuards(entry *memLoopEntry, predIdx int, emitExpr func(*ssa.Value) (ast.Expr, error)) ([]ast.Stmt, error) {
	if len(entry.ranges) == 0 {
		return nil, nil
	}
	count, n, known, err := em.memEntryValue(entry.loop.count.around, predIdx, emitExpr)
	if err != nil {
		return nil, err
	}
	shift := entry.loop.count.shift
	n = bits.RotateLeft64(n, -shift)
	if !known && shift != 0 {
		em.useHelper("i64_rotr")
		count = &ast.CallExpr{Fun: newID("uint64"), Args: []ast.Expr{&ast.CallExpr{
			Fun:  em.helperRef("i64_rotr"),
			Args: []ast.Expr{&ast.CallExpr{Fun: newID("int64"), Args: []ast.Expr{count}}, uintLit(uint64(shift))},
		}}}
	}
	last := em.t.linearMemoryLimit() - 1
	var guards []ast.Stmt
	compared := uint64(0) // the largest advance for which the count is compared
	for _, s := range entry.ranges {
		addr, _, _, err := em.memEntryValue(s, predIdx, emitExpr)
		if err != nil {
			return nil, err
		}
		most := last / s.advance
		cond := &ast.BinaryExpr{X: addr, Op: token.GTR}
		switch {
		case !known:
			cond.Y = &ast.BinaryExpr{X: em.constsIndexExpr(last), Op: token.SUB, Y: &ast.BinaryExpr{X: count, Op: token.MUL, Y: uintLit(s.advance)}}
			if s.advance > compared {
				compared = s.advance
				cond = &ast.BinaryExpr{X: &ast.BinaryExpr{X: count, Op: token.GTR, Y: em.constsIndexExpr(most)}, Op: token.LOR, Y: cond}
			}
		case n <= most:
			cond.Y = em.constsIndexExpr(last - n*s.advance)
		default: // it traps
			cond.X, cond.Y = uintLit(n), em.constsIndexExpr(most)
		}
		guards = append(guards, em.trapStmt(cond, "memoryOutOfBounds"))
	}
	return guards, nil
}
