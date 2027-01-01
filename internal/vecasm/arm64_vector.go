package vecasm

import (
	"fmt"
	"maps"
	"slices"

	"github.com/goccy/wasm2go/internal/ssa"
)

// The parts that the instructions for vectors have in common. Those here are
// for lanes of 8 bits, or of floats of 32 bits, if nothing else is added.
const (
	lanes16  = 1 << 22
	lanes32  = 2 << 22
	lanes64  = 3 << 22
	doubles  = 1 << 22
	unsigned = 1 << 29
	upper    = 1 << 30 // of an argument, or of the result, that has half the size

	opORR   = 0x4EA01C00
	opNOT   = 0x6E205800
	opADD   = 0x4E208400
	opMUL   = 0x4E209C00
	opMLA   = 0x4E209400
	opMLS   = 0x6E209400
	opCMEQ  = 0x6E208C00
	opCMEQ0 = 0x4E209800 // with zero
	opCMGT  = 0x4E203400
	opCMGE  = 0x4E203C00
	opSSHL  = 0x4E204400
	opADDP  = 0x4E20BC00
	opUMAXP = 0x6E20A400
	opSMAX  = 0x4E206400
	opSMIN  = 0x4E206C00
	opUQSUB = 0x6E202C00
	opUABD  = 0x6E207400
	opBSL   = 0x6E601C00

	opSMULL  = 0x0E20C000
	opSMLAL  = 0x0E208000
	opSMLSL  = 0x0E20A000
	opSADDW  = 0x0E201000
	opSSUBW  = 0x0E203000
	opSADDLP = 0x4E202800
	opSADALP = 0x4E206800
	opXTN    = 0x0E212800
	opSQXTN  = 0x0E214800
	opSQXTUN = 0x2E212800
	opREV64  = 0x4E200800
	opREV32  = 0x6E200800
	opREV16  = 0x4E201800

	opFCMEQ  = 0x4E20E400
	opFCMGE  = 0x6E20E400
	opFCMGT  = 0x6EA0E400
	opFCVTZS = 0x4EA1B800
	opFCVTZU = 0x6EA1B800
	opSCVTF  = 0x4E21D800
	opUCVTF  = 0x6E21D800

	// With a number of bits, see shiftLeft and shiftRight.
	opSHL   = 0x4F005400
	opSSHR  = 0x4F000400
	opSSRA  = 0x4F001400
	opSSHLL = 0x0F00A400
	// By no bits, which extends lanes of 8, 16 or 32 bits.
	from8  = 8 << 16
	from16 = 16 << 16
	from32 = 32 << 16

	opUZP1 = 0x4E001800
	opTRN1 = 0x4E002800
	opZIP1 = 0x4E003800
	opUZP2 = 0x4E005800
	opTRN2 = 0x4E006800
	opZIP2 = 0x4E007800
	opEXT  = 0x6E000000
	opTBL  = 0x4E000000
	opTBL2 = 0x4E002000 // in two registers that follow each other

	// With a lane, see lane.at.
	opDUP       = 0x4E000400
	opDUPScalar = 0x5E000400
	opDUPInt    = 0x4E000C00
	opINS       = 0x6E000400
	opINSInt    = 0x4E001C00
	opUMOV      = 0x0E003C00
	opSMOV      = 0x0E002C00
)

// vecScratch0 is a second register for what one instruction of the form needs,
// which only the moves between blocks use apart from that. vecScratch follows it.
const vecScratch0 = vecScratch - 1

// integers returns the instructions for the operations of the given names, for
// every size of lanes, also for those of which wasm has no operation.
func integers(ops map[string]uint32) map[any]uint32 {
	out := map[any]uint32{}
	for name, op := range ops {
		for i, shape := range []string{"i8x16", "i16x8", "i32x4", "i64x2"} {
			out["simd_"+shape+"_"+name] = op | uint32(i)<<22
		}
	}
	return out
}

// floats does the same for floats.
func floats(ops map[string]uint32) map[any]uint32 {
	out := map[any]uint32{}
	for name, op := range ops {
		out["simd_f32x4_"+name], out["simd_f64x2_"+name] = op, op|doubles
	}
	return out
}

// widening does the same for those whose result has lanes of twice the size. Of
// each there is one for the lower half of the arguments, and one for the upper.
// sizes has what the instruction has for lanes of 8, 16 and 32 bits.
func widening(name string, op uint32, sizes [3]uint32) map[any]uint32 {
	out := map[any]uint32{}
	for i, shapes := range [][2]string{{"i16x8", "i8x16"}, {"i32x4", "i16x8"}, {"i64x2", "i32x4"}} {
		for j, half := range []string{"low", "high"} {
			for k, sign := range []string{"s", "u"} {
				out["simd_"+shapes[0]+"_"+name+"_"+half+"_"+shapes[1]+"_"+sign] = op | sizes[i] | uint32(j)*upper | uint32(k)*unsigned
			}
		}
	}
	return out
}

func union(all ...map[any]uint32) map[any]uint32 {
	out := map[any]uint32{}
	for _, m := range all {
		maps.Copy(out, m)
	}
	return out
}

var (
	// vectorBinary has the instruction of an operation with two arguments.
	vectorBinary = union(integers(map[string]uint32{
		"add": opADD, "sub": opADD | unsigned,
		"add_sat_s": 0x4E200C00, "add_sat_u": 0x6E200C00, "sub_sat_s": 0x4E202C00, "sub_sat_u": 0x6E202C00,
		"min_s": 0x4E206C00, "min_u": 0x6E206C00, "max_s": 0x4E206400, "max_u": 0x6E206400,
		"avgr_u": 0x6E201400, "q15mulr_sat_s": 0x6E20B400,
		"eq": opCMEQ, "ne": opCMEQ, "gt_s": opCMGT, "gt_u": opCMGT | unsigned, "ge_s": opCMGE, "ge_u": opCMGE | unsigned,
	}), floats(map[string]uint32{
		"add": 0x4E20D400, "sub": 0x4EA0D400, "mul": 0x6E20DC00, "div": 0x6E20FC00, "max": 0x4E20F400, "min": 0x4EA0F400,
		"eq": opFCMEQ, "ne": opFCMEQ, "gt": opFCMGT, "ge": opFCMGE,
	}), widening("extmul", opSMULL, [3]uint32{0, lanes16, lanes32}), map[any]uint32{
		"simd_v128_and": 0x4E201C00, "simd_v128_andnot": 0x4E601C00, "simd_v128_or": opORR, "simd_v128_xor": 0x6E201C00,
		"simd_i16x8_mul": opMUL | lanes16, "simd_i32x4_mul": opMUL | lanes32, "simd_i8x16_swizzle": opTBL,
	})

	// vectorSwapped has that of one whose arguments change places.
	vectorSwapped = union(integers(map[string]uint32{"lt_s": opCMGT, "lt_u": opCMGT | unsigned, "le_s": opCMGE, "le_u": opCMGE | unsigned}),
		floats(map[string]uint32{"lt": opFCMGT, "le": opFCMGE}))

	// vectorUnary has that of one with one argument.
	vectorUnary = union(integers(map[string]uint32{"abs": 0x4E20B800, "neg": 0x6E20B800}), floats(map[string]uint32{
		"abs": 0x4EA0F800, "neg": 0x6EA0F800, "sqrt": 0x6EA1F800,
		"ceil": 0x4EA18800, "floor": 0x4E219800, "trunc": 0x4EA19800, "nearest": 0x4E218800,
	}), widening("extend", opSSHLL, [3]uint32{from8, from16, from32}), map[any]uint32{
		"simd_v128_not": opNOT, "simd_i8x16_popcnt": 0x4E205800,
		"simd_i16x8_extadd_pairwise_i8x16_s": opSADDLP, "simd_i16x8_extadd_pairwise_i8x16_u": opSADDLP | unsigned,
		"simd_i32x4_extadd_pairwise_i16x8_s": opSADDLP | lanes16, "simd_i32x4_extadd_pairwise_i16x8_u": opSADDLP | lanes16 | unsigned,
		"simd_i32x4_trunc_sat_f32x4_s": opFCVTZS, "simd_i32x4_trunc_sat_f32x4_u": opFCVTZU,
		"simd_f32x4_convert_i32x4_s": opSCVTF, "simd_f32x4_convert_i32x4_u": opUCVTF,
		"simd_f64x2_promote_low_f32x4": 0x0E617800, "simd_f32x4_demote_f64x2_zero": 0x0E616800,
		"simd_f64x2_convert_low_i32x4_s": opSSHLL | from32, "simd_f64x2_convert_low_i32x4_u": opSSHLL | from32 | unsigned,
		"simd_i32x4_trunc_sat_f64x2_s_zero": opFCVTZS | doubles, "simd_i32x4_trunc_sat_f64x2_u_zero": opFCVTZU | doubles,
	})

	// vectorThen has a second instruction, which works on the result of the one
	// above.
	vectorThen = map[any]uint32{
		"simd_i8x16_ne": opNOT, "simd_i16x8_ne": opNOT, "simd_i32x4_ne": opNOT, "simd_i64x2_ne": opNOT, "simd_f32x4_ne": opNOT, "simd_f64x2_ne": opNOT,
		"simd_f64x2_convert_low_i32x4_s": opSCVTF | doubles, "simd_f64x2_convert_low_i32x4_u": opUCVTF | doubles,
		"simd_i32x4_trunc_sat_f64x2_s_zero": opSQXTN | lanes32, "simd_i32x4_trunc_sat_f64x2_u_zero": opSQXTN | lanes32 | unsigned,
	}

	// vectorNarrow has that of one whose arguments each become a half of the
	// result.
	vectorNarrow = map[any]uint32{
		"simd_i8x16_narrow_i16x8_s": opSQXTN, "simd_i8x16_narrow_i16x8_u": opSQXTUN,
		"simd_i16x8_narrow_i32x4_s": opSQXTN | lanes16, "simd_i16x8_narrow_i32x4_u": opSQXTUN | lanes16,
	}
)

// lane is the size of the lanes of an operation, as the logarithm of the bytes.
type lane uint32

func (l lane) bits() uint32  { return 8 << l }
func (l lane) count() uint32 { return 16 >> l }

// at returns what an instruction that works on the lane i has in addition.
func (l lane) at(i uint32) uint32 { return (i<<1 | 1) << l << 16 }

// shiftLeft returns what an instruction that shifts lanes by n bits has in
// addition, and shiftRight does for a shift to the right, by one bit at least.
func (l lane) shiftLeft(n uint32) uint32  { return (l.bits() + n) << 16 }
func (l lane) shiftRight(n uint32) uint32 { return (2*l.bits() - n) << 16 }

// The operations on one lane and the shifts.
var (
	splats = map[any]lane{"simd_i8x16_splat": 0, "simd_i16x8_splat": 1, "simd_i32x4_splat": 2, "simd_i64x2_splat": 3, "simd_f32x4_splat": 2, "simd_f64x2_splat": 3}

	extracts = map[any]lane{
		"simd_i8x16_extract_lane_s": 0, "simd_i8x16_extract_lane_u": 0, "simd_i16x8_extract_lane_s": 1, "simd_i16x8_extract_lane_u": 1,
		"simd_i32x4_extract_lane": 2, "simd_i64x2_extract_lane": 3, "simd_f32x4_extract_lane": 2, "simd_f64x2_extract_lane": 3,
	}
	replaces = map[any]lane{
		"simd_i8x16_replace_lane": 0, "simd_i16x8_replace_lane": 1, "simd_i32x4_replace_lane": 2, "simd_i64x2_replace_lane": 3,
		"simd_f32x4_replace_lane": 2, "simd_f64x2_replace_lane": 3,
	}
	shiftsLeft          = map[any]lane{"simd_i8x16_shl": 0, "simd_i16x8_shl": 1, "simd_i32x4_shl": 2, "simd_i64x2_shl": 3}
	shiftsRight         = map[any]lane{"simd_i8x16_shr_s": 0, "simd_i16x8_shr_s": 1, "simd_i32x4_shr_s": 2, "simd_i64x2_shr_s": 3}
	shiftsRightUnsigned = map[any]lane{"simd_i8x16_shr_u": 0, "simd_i16x8_shr_u": 1, "simd_i32x4_shr_u": 2, "simd_i64x2_shr_u": 3}

	// The conditions that a lane, or that every one, is not zero.
	anyTrue = "simd_v128_any_true"
	allTrue = map[any]lane{"simd_i8x16_all_true": 0, "simd_i16x8_all_true": 1, "simd_i32x4_all_true": 2, "simd_i64x2_all_true": 3}

	// bitmasks has the instructions that gather the signs of the lanes of a half:
	// they move next to each other, twice as many of them with each instruction.
	bitmasks = map[any][]uint32{
		"simd_i8x16_bitmask": {opSSHR | unsigned | lane(0).shiftRight(7), opSSRA | unsigned | lane(1).shiftRight(7), opSSRA | unsigned | lane(2).shiftRight(14), opSSRA | unsigned | lane(3).shiftRight(28)},
		"simd_i16x8_bitmask": {opSSHR | unsigned | lane(1).shiftRight(15), opSSRA | unsigned | lane(2).shiftRight(15), opSSRA | unsigned | lane(3).shiftRight(30)},
		"simd_i32x4_bitmask": {opSSHR | unsigned | lane(2).shiftRight(31), opSSRA | unsigned | lane(3).shiftRight(31)},
		"simd_i64x2_bitmask": {opSSHR | unsigned | lane(3).shiftRight(63)},
	}
)

// words selects the instruction op for v, and then the second one for its
// result, if it is not 0.
func (s *selector) words(v *ssa.Value, op, then uint32, args ...*ssa.Value) {
	in := &inst{dst: s.result(v), write: func(w *writer, d reg, a []reg) {
		w.word(op, d, a[0], secondOf(a))
		if then != 0 {
			w.word(then, d, d, 0)
		}
	}}
	for _, x := range args {
		in.args = append(in.args, s.use(x))
	}
	s.add(in)
}

// secondOf returns the register for the second operand, which is left out of an
// instruction that has one only.
func secondOf(a []reg) reg {
	if len(a) < 2 {
		return 0
	}
	return a[1]
}

// update selects an instruction whose result begins as what the first argument
// has.
func (s *selector) update(v *ssa.Value, op uint32, args ...*ssa.Value) {
	in := &inst{dst: s.result(v), tied: true, write: func(w *writer, d reg, a []reg) {
		w.word(op, d, a[1], secondOf(a[1:]))
	}}
	for _, x := range args {
		in.args = append(in.args, s.use(x))
	}
	s.add(in)
}

const dotProduct = "simd_i32x4_dot_i16x8_s"

// products is a sum of several dot products. What the lower lanes of their
// arguments give and what the upper ones give is summed up apart, and only the
// lanes of the two sums are added in pairs.
type products struct {
	sums [2]*value // after the one whose turn it is next, from the last to the first
	left int       // how many there are up to that one
}

// sum selects the end of a sum with several dot products, and reports whether v
// is one.
func (s *selector) sum(v *ssa.Value) bool {
	if vectorBinary[v.Aux] != opADD|lanes32 || s.summed[v] {
		return false
	}
	var dots, others []*ssa.Value
	for adds := []*ssa.Value{v}; len(adds) > 0; {
		x := adds[len(adds)-1]
		adds = adds[:len(adds)-1]
		for _, y := range x.Args {
			switch y = resolve(y); {
			case s.only(y) && y.Aux == dotProduct:
				dots = append(dots, y)
			case s.only(y) && y.Aux == v.Aux:
				s.summed[y] = true
				adds = append(adds, y)
			default:
				others = append(others, y)
			}
		}
	}
	if len(dots) < 2 {
		return false
	}
	add := func(dst *value, op uint32, x, y *value) {
		s.add(&inst{dst: dst, args: []*value{x, y}, write: func(w *writer, d reg, a []reg) { w.word(op, d, a[0], a[1]) }})
	}
	dst := s.result(v)
	for _, x := range others {
		before := s.out.newValue(ssa.TypeV128)
		add(dst, opADD|lanes32, before, s.use(x))
		dst = before
	}
	p := &products{sums: [2]*value{s.out.newValue(ssa.TypeV128), s.out.newValue(ssa.TypeV128)}, left: len(dots)}
	add(dst, opADDP|lanes32, p.sums[0], p.sums[1])
	for _, x := range dots {
		s.needed[x.ID] = true
		s.products[x] = p
	}
	return true
}

// dot selects the instructions of a dot product.
func (s *selector) dot(v *ssa.Value) {
	x, y := s.use(v.Args[0]), s.use(v.Args[1])
	p := s.products[v]
	if p == nil {
		s.add(&inst{dst: s.result(v), args: []*value{x, y}, write: func(w *writer, d reg, a []reg) {
			w.word(opSMULL|lanes16, vecScratch0, a[0], a[1])
			w.word(opSMULL|lanes16|upper, vecScratch, a[0], a[1])
			w.word(opADDP|lanes32, d, vecScratch0, vecScratch)
		}})
		return
	}
	p.left--
	for i, after := range p.sums {
		half := uint32(i) * upper
		if p.left == 0 {
			s.add(&inst{dst: after, args: []*value{x, y}, write: func(w *writer, d reg, a []reg) {
				w.word(opSMULL|lanes16|half, d, a[0], a[1])
			}})
			continue
		}
		p.sums[i] = s.out.newValue(ssa.TypeV128)
		s.add(&inst{dst: after, args: []*value{p.sums[i], x, y}, tied: true, write: func(w *writer, d reg, a []reg) {
			w.word(opSMLAL|lanes16|half, d, a[1], a[2])
		}})
	}
}

// difference selects the instruction for the absolute difference of lanes, and
// reports whether v is one. Wasm has no operation for it, and compilers write the
// larger one minus the smaller one, or combine the differences both ways, of which
// one is 0 as it stops there.
func (s *selector) difference(v *ssa.Value) bool {
	if len(v.Args) != 2 {
		return false
	}
	x, y := resolve(v.Args[0]), resolve(v.Args[1])
	if !s.only(x) || !s.only(y) || len(x.Args) != 2 || len(y.Args) != 2 {
		return false
	}
	a, b, c, d := resolve(x.Args[0]), resolve(x.Args[1]), resolve(y.Args[0]), resolve(y.Args[1])
	isSame, isSwapped := a == c && b == d, a == d && b == c
	size := vectorBinary[x.Aux] & lanes64
	first, second := vectorBinary[x.Aux]&^lanes64, vectorBinary[y.Aux]&^lanes64
	if vectorBinary[y.Aux]&lanes64 != size {
		return false
	}
	switch op := vectorBinary[v.Aux]; {
	case op == opORR && isSwapped && first == opUQSUB && second == opUQSUB:
		s.words(v, opUABD|size, 0, a, b)
	case op == opADD|unsigned|size && (isSame || isSwapped) && first&^unsigned == opSMAX && second == first^opSMAX^opSMIN:
		s.words(v, opUABD&^unsigned|first&unsigned|size, 0, a, b)
	default:
		return false
	}
	return true
}

// vector selects the instructions of an operation on vectors.
func (s *selector) vector(v *ssa.Value) {
	if s.sum(v) || s.accumulate(v) || s.difference(v) {
		return
	}
	if op, ok := vectorBinary[v.Aux]; ok {
		s.words(v, op, vectorThen[v.Aux], v.Args[0], v.Args[1])
		return
	}
	if op, ok := vectorSwapped[v.Aux]; ok {
		s.words(v, op, 0, v.Args[1], v.Args[0])
		return
	}
	if op, ok := vectorUnary[v.Aux]; ok {
		s.words(v, op, vectorThen[v.Aux], v.Args[0])
		return
	}
	if op, ok := vectorNarrow[v.Aux]; ok {
		s.add(&inst{dst: s.result(v), args: []*value{s.use(v.Args[0]), s.use(v.Args[1])}, early: true, write: func(w *writer, d reg, a []reg) {
			w.word(op, d, a[0], 0)
			w.word(op|upper, d, a[1], 0)
		}})
		return
	}
	if ops, ok := bitmasks[v.Aux]; ok {
		s.unary(v, v.Args[0], func(w *writer, d, n reg) {
			for _, op := range ops {
				w.word(op, vecScratch, n, 0)
				n = vecScratch
			}
			w.word(opUMOV|lane(0).at(0), scratch, vecScratch, 0)
			w.word(opUMOV|lane(0).at(8), d, vecScratch, 0)
			w.op("ORRW", fmt.Sprintf("%s<<%d", d, 1<<(len(ops)-1)), scratch.String(), d.String())
		})
		return
	}
	if s.laneOperation(v) {
		return
	}
	switch v.Aux {
	case anyTrue, "simd_i8x16_all_true", "simd_i16x8_all_true", "simd_i32x4_all_true", "simd_i64x2_all_true":
		s.set(v)
	case "simd_i8x16_shuffle":
		p, ok := constantOf(v.Args[2])
		if !ok {
			s.fail("a shuffle whose lanes are not constant")
			return
		}
		s.shuffle(v, p)
	case "simd_v128_bitselect":
		s.update(v, opBSL, v.Args[2], v.Args[0], v.Args[1])
	case dotProduct:
		s.dot(v)
	case "simd_i64x2_mul":
		// The products of a lower half and an upper half count for the upper half
		// of the result alone.
		s.add(&inst{dst: s.result(v), args: []*value{s.use(v.Args[0]), s.use(v.Args[1])}, write: func(w *writer, d reg, a []reg) {
			w.word(opREV64|lanes32, vecScratch, a[1], 0)
			w.word(opMUL|lanes32, vecScratch, vecScratch, a[0])
			w.word(opSADDLP|lanes32|unsigned, vecScratch, vecScratch, 0)
			w.word(opSHL|lane(3).shiftLeft(32), vecScratch, vecScratch, 0)
			w.word(opXTN|lanes32, vecScratch0, a[0], 0)
			w.word(opXTN|lanes32, d, a[1], 0)
			w.word(opSMLAL|lanes32|unsigned, vecScratch, vecScratch0, d)
			w.word(opORR, d, vecScratch, vecScratch)
		}})
	case "simd_f32x4_pmin", "simd_f64x2_pmin", "simd_f32x4_pmax", "simd_f64x2_pmax":
		greater := uint32(opFCMGT)
		if v.Aux == "simd_f64x2_pmin" || v.Aux == "simd_f64x2_pmax" {
			greater |= doubles
		}
		isMax := v.Aux == "simd_f32x4_pmax" || v.Aux == "simd_f64x2_pmax"
		s.add(&inst{dst: s.result(v), args: []*value{s.use(v.Args[0]), s.use(v.Args[1])}, write: func(w *writer, d reg, a []reg) {
			if isMax {
				w.word(greater, vecScratch, a[1], a[0])
			} else {
				w.word(greater, vecScratch, a[0], a[1])
			}
			w.word(opBSL, vecScratch, a[1], a[0])
			w.word(opORR, d, vecScratch, vecScratch)
		}})
	default:
		s.fail("%v", v.Aux)
	}
}

// laneOperation selects the instructions of an operation that is a shift or
// works on one lane, and reports whether v is one.
func (s *selector) laneOperation(v *ssa.Value) bool {
	if l, ok := splats[v.Aux]; ok {
		op := opDUPInt | l.at(0)
		if v.Args[0].Type.IsFloat() {
			op = opDUP | l.at(0)
		}
		s.words(v, op, 0, v.Args[0])
		return true
	}
	if l, ok := shiftsLeft[v.Aux]; ok {
		s.shift(v, l, opSHL, opSSHL|unsigned)
		return true
	}
	if l, ok := shiftsRight[v.Aux]; ok {
		s.shift(v, l, opSSHR, opSSHL)
		return true
	}
	if l, ok := shiftsRightUnsigned[v.Aux]; ok {
		s.shift(v, l, opSSHR|unsigned, opSSHL|unsigned)
		return true
	}
	l, isReplace := replaces[v.Aux]
	if !isReplace {
		var ok bool
		if l, ok = extracts[v.Aux]; !ok {
			return false
		}
	}
	k, ok := constantOf(v.Args[1])
	if !ok {
		s.fail("a lane that is not constant")
		return true
	}
	at := l.at(uint32(k.lo) % l.count())
	switch {
	case isReplace && v.Args[2].Type.IsFloat():
		s.update(v, opINS|at, v.Args[0], v.Args[2])
	case isReplace:
		s.update(v, opINSInt|at, v.Args[0], v.Args[2])
	case v.Type.IsFloat():
		s.words(v, opDUPScalar|at, 0, v.Args[0])
	case v.Aux == "simd_i8x16_extract_lane_s" || v.Aux == "simd_i16x8_extract_lane_s":
		s.words(v, opSMOV|at, 0, v.Args[0])
	case l == 3:
		s.words(v, opUMOV|upper|at, 0, v.Args[0])
	default:
		s.words(v, opUMOV|at, 0, v.Args[0])
	}
	return true
}

// shift selects the shift v, by a number of bits that an instruction of its own
// takes, constant, or by one from a register, for which byVector shifts to the
// left, or for a negative number to the right.
func (s *selector) shift(v *ssa.Value, l lane, constant, byVector uint32) {
	if k, ok := constantOf(v.Args[1]); ok {
		n := uint32(k.lo) % l.bits()
		switch {
		case n == 0:
			s.unary(v, v.Args[0], func(w *writer, d, n reg) { w.move(ssa.TypeV128, d, n) })
		case constant == opSHL:
			s.words(v, constant|l.shiftLeft(n), 0, v.Args[0])
		default:
			s.words(v, constant|l.shiftRight(n), 0, v.Args[0])
		}
		return
	}
	s.add(&inst{dst: s.result(v), args: []*value{s.use(v.Args[0]), s.use(v.Args[1])}, write: func(w *writer, d reg, a []reg) {
		w.op("ANDW", imm(uint64(l.bits()-1)), a[1].String(), scratch.String())
		if constant != opSHL {
			w.op("NEG", scratch.String(), scratch.String())
		}
		w.word(opDUPInt|l.at(0), vecScratch, scratch, 0)
		w.word(byVector|uint32(l)<<22, d, a[0], vecScratch)
	}})
}

// laneTest returns the condition of a test of lanes.
func (s *selector) laneTest(v *ssa.Value) (test, bool) {
	l, all := allTrue[v.Aux]
	if !all && v.Aux != anyTrue {
		return test{}, false
	}
	t := test{args: []*value{s.use(v.Args[0])}, cond: condNE}
	if all {
		t.cond = condEQ
	}
	t.flags = func(w *writer, a []reg) {
		x := a[0]
		if all {
			w.word(opCMEQ0|uint32(l)<<22, vecScratch, x, 0) // whether any is zero
			x = vecScratch
		}
		w.word(opUMAXP|lanes32, vecScratch, x, x)
		w.op("FMOVD", vecScratch.String(), scratch.String())
		w.op("CMP", "$0", scratch.String())
	}
	return t, true
}

// accumulate selects one instruction for a sum or a difference and the
// operation that its second argument comes from, and reports whether there is
// one.
func (s *selector) accumulate(v *ssa.Value) bool {
	sum, ok := vectorBinary[v.Aux]
	minus := sum&unsigned != 0
	size := sum & lanes64
	if !ok || sum&^(unsigned|lanes64) != opADD || size == 0 {
		return false
	}
	half := size - lanes16 // that of lanes which are half as large
	for i := range 2 {
		x, y := v.Args[i], resolve(v.Args[1-i])
		if minus && i == 1 || !s.only(y) {
			continue
		}
		op := vectorBinary[y.Aux]
		switch {
		case op == opMUL|size:
			if op = opMLA | size; minus {
				op = opMLS | size
			}
			s.update(v, op, x, y.Args[0], y.Args[1])
			return true
		case op&^(unsigned|upper) == opSMULL|half:
			if op ^= opSMULL ^ opSMLAL; minus {
				op ^= opSMLAL ^ opSMLSL
			}
			s.update(v, op, x, y.Args[0], y.Args[1])
			return true
		}
		switch op = vectorUnary[y.Aux]; {
		case op&^unsigned == opSADDLP|half && !minus && vectorThen[y.Aux] == 0:
			s.update(v, op^opSADDLP^opSADALP, x, y.Args[0])
			return true
		case op&^(unsigned|upper) == opSSHLL|4<<(size>>22)<<16 && vectorThen[y.Aux] == 0:
			half := op&(unsigned|upper) | half
			if op = opSADDW | half; minus {
				op = opSSUBW | half
			}
			s.words(v, op, 0, x, y.Args[0])
			return true
		}
		l, right := shiftsRight[y.Aux]
		op = opSSRA
		if !right {
			l, right = shiftsRightUnsigned[y.Aux]
			op |= unsigned
		}
		if !right || minus || uint32(l)<<22 != size {
			continue
		}
		if k, ok := constantOf(y.Args[1]); ok && uint32(k.lo)%l.bits() != 0 {
			s.update(v, op|l.shiftRight(uint32(k.lo)%l.bits()), x, y.Args[0])
			return true
		}
	}
	return false
}

// shuffle selects the instructions of a shuffle that takes the bytes p of its
// two arguments: one instruction for a pattern that there is one for, and else a
// lookup in a table.
func (s *selector) shuffle(v *ssa.Value, p constant) {
	x, y := v.Args[0], v.Args[1]
	var idx [16]int
	for i := range idx {
		idx[i] = int([2]uint64{p.lo, p.hi}[i/8]>>(8*(i%8))) & 31
	}
	if resolve(x) == resolve(y) {
		for i := range idx {
			idx[i] &= 15
		}
	}
	if !slices.ContainsFunc(idx[:], func(i int) bool { return i >= 16 }) {
		y = x
	} else if !slices.ContainsFunc(idx[:], func(i int) bool { return i < 16 }) {
		x = y
		for i := range idx {
			idx[i] -= 16
		}
	}
	same := resolve(x) == resolve(y)
	// is reports whether the byte i of the result is the byte want(i), counted
	// from the first one of from, for each.
	is := func(from int, want func(i int) int) bool {
		for i, got := range idx {
			k := (want(i) + from) % 32
			if same {
				k %= 16
			}
			if got != k {
				return false
			}
		}
		return true
	}
	if is(0, func(i int) int { return i }) {
		s.unary(v, x, func(w *writer, d, n reg) { w.move(ssa.TypeV128, d, n) })
		return
	}
	orders := []struct {
		from int
		args [2]*ssa.Value
	}{{0, [2]*ssa.Value{x, y}}, {16, [2]*ssa.Value{y, x}}}
	for _, o := range orders {
		from, args := o.from, o.args
		for l := range lane(4) {
			size, count := 1<<l, 16>>l
			// at returns from which argument the lane i of the result comes, and
			// which lane that is there.
			for _, c := range []struct {
				op uint32
				at func(i int) (int, int)
			}{
				{opZIP1, func(i int) (int, int) { return i % 2, i / 2 }},
				{opZIP2, func(i int) (int, int) { return i % 2, count/2 + i/2 }},
				{opUZP1, func(i int) (int, int) { return i / (count / 2), i % (count / 2) * 2 }},
				{opUZP2, func(i int) (int, int) { return i / (count / 2), i%(count/2)*2 + 1 }},
				{opTRN1, func(i int) (int, int) { return i % 2, i / 2 * 2 }},
				{opTRN2, func(i int) (int, int) { return i % 2, i/2*2 + 1 }},
			} {
				if is(from, func(i int) int { arg, k := c.at(i / size); return arg*16 + k*size + i%size }) {
					s.words(v, c.op|uint32(l)<<22, 0, args[0], args[1])
					return
				}
			}
			for k := range count {
				if is(from, func(i int) int { return k*size + i%size }) {
					s.words(v, opDUP|l.at(uint32(k)), 0, args[0])
					return
				}
			}
			// The lanes of each larger one in the other order.
			for larger, op := range []uint32{1: opREV16, 2: opREV32, 3: opREV64} {
				if whole := 1 << larger; whole > size && is(from, func(i int) int { return i/whole*whole + whole - size - i%whole/size*size + i%size }) {
					s.words(v, op|uint32(l)<<22, 0, args[0])
					return
				}
			}
		}
		for n := 1; n < 16; n++ {
			if is(from, func(i int) int { return i + n }) {
				s.words(v, opEXT|uint32(n)<<11, 0, args[0], args[1])
				return
			}
		}
	}
	// One argument, but for one lane.
	for _, o := range orders {
		from, args := o.from, o.args
		for l := range lane(4) {
			size := 1 << l
			for k := range 16 / size {
				lane0 := idx[k*size]
				if lane0%size != 0 || !is(from, func(i int) int {
					if i/size == k {
						return lane0 - from + 32 + i%size
					}
					return i
				}) {
					continue
				}
				source := args[0]
				if lane0/16 != from/16 {
					source = args[1]
				}
				s.update(v, opINS|l.at(uint32(k))|uint32(lane0%16)<<11, args[0], source)
				return
			}
		}
	}
	table := constant{kind: ssa.TypeV128}
	for i := range 8 {
		table.lo |= uint64(idx[i]) << (8 * i)
		table.hi |= uint64(idx[i+8]) << (8 * i)
	}
	if same {
		s.add(&inst{dst: s.result(v), args: []*value{s.use(x), s.constant(table)}, write: func(w *writer, d reg, a []reg) {
			w.word(opTBL, d, a[0], a[1])
		}})
		return
	}
	s.add(&inst{dst: s.result(v), args: []*value{s.use(x), s.use(y), s.constant(table)}, write: func(w *writer, d reg, a []reg) {
		w.move(ssa.TypeV128, vecScratch0, a[0])
		w.move(ssa.TypeV128, vecScratch, a[1])
		w.word(opTBL2, d, vecScratch0, a[2])
	}})
}

// The accesses to memory of vectors, with what is done with a result, and those
// of one lane.
var (
	vectorLoads = map[any]struct {
		memoryOp
		then uint32
	}{
		"simd_v128_load": {vectorLoad, 0}, "simd_v128_load_nc": {vectorLoad, 0}, "simd_v128_load_rng": {vectorLoad, 0},
		"simd_v128_load32_zero": {loads[ssa.OpLoadF32], 0}, "simd_v128_load64_zero": {loads[ssa.OpLoadF64], 0},
		"simd_v128_load8x8_s": {loads[ssa.OpLoadF64], opSSHLL | from8}, "simd_v128_load8x8_u": {loads[ssa.OpLoadF64], opSSHLL | from8 | unsigned},
		"simd_v128_load16x4_s": {loads[ssa.OpLoadF64], opSSHLL | from16}, "simd_v128_load16x4_u": {loads[ssa.OpLoadF64], opSSHLL | from16 | unsigned},
		"simd_v128_load32x2_s": {loads[ssa.OpLoadF64], opSSHLL | from32}, "simd_v128_load32x2_u": {loads[ssa.OpLoadF64], opSSHLL | from32 | unsigned},
	}
	loadSplats = map[any]lane{"simd_v128_load8_splat": 0, "simd_v128_load16_splat": 1, "simd_v128_load32_splat": 2, "simd_v128_load64_splat": 3}
	loadLanes  = map[any]lane{"simd_v128_load8_lane": 0, "simd_v128_load16_lane": 1, "simd_v128_load32_lane": 2, "simd_v128_load64_lane": 3}
	storeLanes = map[any]lane{"simd_v128_store8_lane": 0, "simd_v128_store16_lane": 1, "simd_v128_store32_lane": 2, "simd_v128_store64_lane": 3}
)

// access returns the instruction that stores the lane i. With 1<<22 it loads it.
func (l lane) access(i uint32) uint32 {
	at := i << l // in bytes
	op := 0x0D000000 | at>>3<<30 | at>>2&1<<12 | at&3<<10 | min(uint32(l), 2)<<14
	if l == 3 {
		op |= 1 << 10
	}
	return op
}

// vectorMemory selects the instructions of a load or a store of a vector. What
// is out of bounds traps as it does for the other accesses, so those that leave
// it to one before them to trap are no different here.
func (s *selector) vectorMemory(v *ssa.Value) {
	off, ok := constantOf(v.Args[1])
	if !ok {
		s.fail("an offset that is not constant")
		return
	}
	if l, ok := vectorLoads[v.Aux]; ok {
		s.load(v, l.memoryOp, off.lo, l.then)
		return
	}
	if v.Aux == "simd_v128_store" {
		s.store(v, v.Args[2], vectorStore, off.lo)
		return
	}
	if l, ok := loadSplats[v.Aux]; ok {
		s.add(&inst{dst: s.result(v), args: []*value{s.pointer(v.Args[0], off.lo)}, write: func(w *writer, d reg, a []reg) {
			w.word(0x4D40C000|uint32(l)<<10, d, a[0], 0)
		}})
		return
	}
	l, isLoad := loadLanes[v.Aux]
	if !isLoad {
		if l, ok = storeLanes[v.Aux]; !ok {
			s.fail("%v", v.Aux)
			return
		}
	}
	k, ok := constantOf(v.Args[2])
	if !ok {
		s.fail("a lane that is not constant")
		return
	}
	op := l.access(uint32(k.lo) % l.count())
	if isLoad {
		s.add(&inst{dst: s.result(v), args: []*value{s.use(v.Args[3]), s.pointer(v.Args[0], off.lo)}, tied: true, write: func(w *writer, d reg, a []reg) {
			w.word(op|1<<22, d, a[1], 0)
		}})
		return
	}
	s.add(&inst{args: []*value{s.use(v.Args[3]), s.pointer(v.Args[0], off.lo)}, write: func(w *writer, _ reg, a []reg) {
		w.word(op, a[0], a[1], 0)
	}})
}
