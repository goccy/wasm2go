package vecasm

import "github.com/goccy/wasm2go/internal/ssa"

// everyByte multiplied by a byte has it 8 times.
const everyByte = 0x0101010101010101

// x64Integers returns the instructions for the operations of the given names, for
// the lanes of the given sizes.
func x64Integers(sizes []lane, ops map[string]string) map[any]x64Op {
	out := map[any]x64Op{}
	for name, op := range ops {
		for _, l := range sizes {
			out["simd_"+[...]string{"i8x16", "i16x8", "i32x4", "i64x2"}[l]+"_"+name] = x64Op{name: op + l.letter()}
		}
	}
	return out
}

// x64Packed does the same for floats.
func x64Packed(ops map[string]x64Op) map[any]x64Op {
	out := map[any]x64Op{}
	for name, op := range ops {
		out["simd_f32x4_"+name], out["simd_f64x2_"+name] = x64Op{op.name + "PS", op.k}, x64Op{op.name + "PD", op.k}
	}
	return out
}

var (
	// x64VectorBinary has the instruction of an operation with two arguments.
	x64VectorBinary = union(
		x64Integers([]lane{0, 1, 2, 3}, map[string]string{"add": "VPADD", "sub": "VPSUB", "eq": "VPCMPEQ", "gt_s": "VPCMPGT"}),
		x64Integers([]lane{0, 1, 2}, map[string]string{"min_s": "VPMINS", "min_u": "VPMINU", "max_s": "VPMAXS", "max_u": "VPMAXU"}),
		x64Integers([]lane{0, 1}, map[string]string{"add_sat_s": "VPADDS", "add_sat_u": "VPADDUS", "sub_sat_s": "VPSUBS", "sub_sat_u": "VPSUBUS", "avgr_u": "VPAVG"}),
		x64Integers([]lane{1, 2}, map[string]string{"mul": "VPMULL"}),
		x64Packed(map[string]x64Op{
			"add": {name: "VADD"}, "sub": {name: "VSUB"}, "mul": {name: "VMUL"}, "div": {name: "VDIV"},
			"eq": {"VCMP", "$0"}, "lt": {"VCMP", "$1"}, "le": {"VCMP", "$2"}, "ne": {"VCMP", "$4"},
		}), map[any]x64Op{
			"simd_v128_and": {name: "VPAND"}, "simd_v128_or": {name: "VPOR"}, "simd_v128_xor": {name: "VPXOR"}, dotProduct: {name: "VPMADDWD"},
			"simd_i8x16_narrow_i16x8_s": {name: "VPACKSSWB"}, "simd_i8x16_narrow_i16x8_u": {name: "VPACKUSWB"},
			"simd_i16x8_narrow_i32x4_s": {name: "VPACKSSDW"}, "simd_i16x8_narrow_i32x4_u": {name: "VPACKUSDW"},
		})

	// x64VectorSwapped has that of one whose arguments change places.
	x64VectorSwapped = union(x64Integers([]lane{0, 1, 2, 3}, map[string]string{"lt_s": "VPCMPGT"}), x64Packed(map[string]x64Op{
		"gt": {"VCMP", "$1"}, "ge": {"VCMP", "$2"}, "pmin": {name: "VMIN"}, "pmax": {name: "VMAX"},
	}), map[any]x64Op{"simd_v128_andnot": {name: "VPANDN"}})

	// x64VectorUnary has that of one with one argument.
	x64VectorUnary = union(x64Integers([]lane{0, 1, 2}, map[string]string{"abs": "VPABS"}), x64Packed(map[string]x64Op{
		"sqrt": {name: "VSQRT"}, "nearest": {"VROUND", "$8"}, "floor": {"VROUND", "$9"}, "ceil": {"VROUND", "$10"}, "trunc": {"VROUND", "$11"},
	}), map[any]x64Op{
		"simd_f32x4_convert_i32x4_s": {name: "VCVTDQ2PS"}, "simd_f64x2_convert_low_i32x4_s": {name: "VCVTDQ2PD"},
		"simd_f64x2_promote_low_f32x4": {name: "VCVTPS2PD"}, "simd_f32x4_demote_f64x2_zero": {name: "VCVTPD2PSX"},
		"simd_i8x16_bitmask": {name: "VPMOVMSKB"}, "simd_i32x4_bitmask": {name: "VMOVMSKPS"}, "simd_i64x2_bitmask": {name: "VMOVMSKPD"},
	})

	// x64Zero has that of one whose other argument is zero. It comes first.
	x64Zero = x64Integers([]lane{0, 1, 2, 3}, map[string]string{"neg": "VPSUB"})

	// x64Extensions has those of one that widens lanes. Two of the upper ones are
	// first the upper halves of lanes of twice the size, which a shift brings down.
	x64Extensions = map[any]x64Extension{
		"simd_i16x8_extend_low_i8x16_s": {op: x64Op{name: "VPMOVSXBW"}}, "simd_i16x8_extend_low_i8x16_u": {op: x64Op{name: "VPMOVZXBW"}, size: 1},
		"simd_i32x4_extend_low_i16x8_s": {op: x64Op{name: "VPMOVSXWD"}}, "simd_i32x4_extend_low_i16x8_u": {op: x64Op{name: "VPMOVZXWD"}, size: 2},
		"simd_i64x2_extend_low_i32x4_s": {op: x64Op{name: "VPMOVSXDQ"}}, "simd_i64x2_extend_low_i32x4_u": {op: x64Op{name: "VPMOVZXDQ"}, size: 4},
		"simd_i16x8_extend_high_i8x16_s": {op: x64Op{name: "VPUNPCKHBW"}, twice: true, then: x64Op{"VPSRAW", "$8"}},
		"simd_i32x4_extend_high_i16x8_s": {op: x64Op{name: "VPUNPCKHWD"}, twice: true, then: x64Op{"VPSRAD", "$16"}},
		"simd_i64x2_extend_high_i32x4_s": {op: x64Op{"VPSHUFD", "$0xee"}, then: x64Op{name: "VPMOVSXDQ"}},
		"simd_i16x8_extend_high_i8x16_u": {op: x64Op{name: "VPUNPCKHBW"}, zero: true, size: 1},
		"simd_i32x4_extend_high_i16x8_u": {op: x64Op{name: "VPUNPCKHWD"}, zero: true, size: 2},
		"simd_i64x2_extend_high_i32x4_u": {op: x64Op{name: "VPUNPCKHDQ"}, zero: true, size: 4},
	}

	// x64Inverted has the comparison whose contrary an operation is.
	x64Inverted = map[any]struct {
		op   string
		swap bool
	}{
		"simd_i8x16_ne": {"VPCMPEQB", false}, "simd_i16x8_ne": {"VPCMPEQW", false}, "simd_i32x4_ne": {"VPCMPEQD", false}, "simd_i64x2_ne": {"VPCMPEQQ", false},
		"simd_i64x2_ge_s": {"VPCMPGTQ", true}, "simd_i64x2_le_s": {"VPCMPGTQ", false},
	}
	// x64Through has those that compare the first argument with the larger or the
	// smaller one of both.
	x64Through = map[any]struct {
		op  string
		l   lane
		not bool
	}{
		"simd_i8x16_ge_s": {"VPMAXS", 0, false}, "simd_i16x8_ge_s": {"VPMAXS", 1, false}, "simd_i32x4_ge_s": {"VPMAXS", 2, false},
		"simd_i8x16_le_s": {"VPMINS", 0, false}, "simd_i16x8_le_s": {"VPMINS", 1, false}, "simd_i32x4_le_s": {"VPMINS", 2, false},
		"simd_i8x16_ge_u": {"VPMAXU", 0, false}, "simd_i16x8_ge_u": {"VPMAXU", 1, false}, "simd_i32x4_ge_u": {"VPMAXU", 2, false},
		"simd_i8x16_le_u": {"VPMINU", 0, false}, "simd_i16x8_le_u": {"VPMINU", 1, false}, "simd_i32x4_le_u": {"VPMINU", 2, false},
		"simd_i8x16_lt_u": {"VPMAXU", 0, true}, "simd_i16x8_lt_u": {"VPMAXU", 1, true}, "simd_i32x4_lt_u": {"VPMAXU", 2, true},
		"simd_i8x16_gt_u": {"VPMINU", 0, true}, "simd_i16x8_gt_u": {"VPMINU", 1, true}, "simd_i32x4_gt_u": {"VPMINU", 2, true},
	}

	// x64Products has the instructions of a product of the lower or the upper
	// lanes: for the two halves of each, and the one that puts them together.
	x64Products = map[any][3]string{
		"simd_i32x4_extmul_low_i16x8_s": {"VPMULLW", "VPMULHW", "VPUNPCKLWD"}, "simd_i32x4_extmul_high_i16x8_s": {"VPMULLW", "VPMULHW", "VPUNPCKHWD"},
		"simd_i32x4_extmul_low_i16x8_u": {"VPMULLW", "VPMULHUW", "VPUNPCKLWD"}, "simd_i32x4_extmul_high_i16x8_u": {"VPMULLW", "VPMULHUW", "VPUNPCKHWD"},
	}
	// x64Widened has that of one whose arguments are widened first, and how they are.
	// For lanes of 32 bits it reads nothing of the upper halves of the larger ones.
	x64Widened = map[any]struct {
		widen x64Extension
		mul   string
	}{
		"simd_i16x8_extmul_low_i8x16_s":  {x64Extensions["simd_i16x8_extend_low_i8x16_s"], "VPMULLW"},
		"simd_i16x8_extmul_low_i8x16_u":  {x64Extensions["simd_i16x8_extend_low_i8x16_u"], "VPMULLW"},
		"simd_i16x8_extmul_high_i8x16_s": {x64Extensions["simd_i16x8_extend_high_i8x16_s"], "VPMULLW"},
		"simd_i16x8_extmul_high_i8x16_u": {x64Extensions["simd_i16x8_extend_high_i8x16_u"], "VPMULLW"},
		"simd_i64x2_extmul_low_i32x4_s":  {x64Extension{op: x64Op{"VPSHUFD", "$0x50"}}, "VPMULDQ"},
		"simd_i64x2_extmul_low_i32x4_u":  {x64Extension{op: x64Op{"VPSHUFD", "$0x50"}}, "VPMULUDQ"},
		"simd_i64x2_extmul_high_i32x4_s": {x64Extension{op: x64Op{"VPSHUFD", "$0xfa"}}, "VPMULDQ"},
		"simd_i64x2_extmul_high_i32x4_u": {x64Extension{op: x64Op{"VPSHUFD", "$0xfa"}}, "VPMULUDQ"},
	}
)

// x64Extension has the instruction that widens lanes of an argument, and one for
// its result, if that is not all. Besides the argument the first one has that
// again if twice is set, or a vector of zeros if zero is: then it takes the upper
// lanes. If zeros widen the lanes, size is that of one before, in bytes.
type x64Extension struct {
	op, then    x64Op
	twice, zero bool
	size        int
}

// step returns what the instruction op makes of x, and of y if that is not nil,
// for a part of an operation. Others of the block have it from the same one.
func (s x64) step(op x64Op, x, y *value) *value {
	return s.share(part{x: x, y: y, op: op}, func() *inst {
		in := &inst{dst: s.out.newValue(ssa.TypeV128), args: []*value{x}, write: func(w *writer, d reg, a []reg) { op.write(w, a[0], d) }}
		if y != nil {
			in.args = append(in.args, y)
			in.write = func(w *writer, d reg, a []reg) { op.write(w, a[1], a[0], d) }
		}
		return in
	})
}

// combine selects the instruction op for v, which has the results x and y of steps.
func (s x64) combine(v *ssa.Value, op string, x, y *value) {
	s.add(&inst{dst: s.result(v), args: []*value{x, y}, write: func(w *writer, d reg, a []reg) { w.on(op, a[1], a[0], d) }})
}

// widenedShuffle is like widened for a shuffle of one vector, whose instruction can
// put in the zeros, too. It returns nil if x is none, or is there for others.
func (s x64) widenedShuffle(x *ssa.Value, e x64Extension) *value {
	x = resolve(x)
	if e.size == 0 || x.Aux != shuffleName || s.needed[x.ID] != 0 {
		return nil
	}
	k, ok := constantOf(x.Args[2])
	if !ok {
		return nil
	}
	f := shuffledBy(x.Args[0], x.Args[1], k)
	if !f.same {
		return nil
	}
	var bytes [2]uint64
	for i := range 16 {
		b := 0x80 // for a zero
		if lane := i / e.size; lane%2 == 0 {
			at := lane/2*e.size + i%e.size
			if e.zero {
				at += 8
			}
			b = f.idx[at]
		}
		bytes[i/8] |= uint64(b) << (8 * (i % 8))
	}
	from := s.use(f.x)
	return s.share(part{x: from, bytes: bytes}, func() *inst {
		return &inst{dst: s.out.newValue(ssa.TypeV128), args: []*value{from}, write: func(w *writer, d reg, a []reg) {
			w.with("VPSHUFB", w.both(bytes[0], bytes[1]), a[0], d)
		}}
	})
}

// widened returns x with its lanes widened by e.
func (s x64) widened(x *ssa.Value, e x64Extension) *value {
	if wide := s.widenedShuffle(x, e); wide != nil {
		return wide
	}
	from := s.use(x)
	var other *value
	switch {
	case e.twice:
		other = from
	case e.zero:
		other = s.zeroVector()
	}
	wide := s.step(e.op, from, other)
	if e.then.name != "" {
		wide = s.step(e.then, wide, nil)
	}
	return wide
}

// x64Floats is a float, or lanes of them.
type x64Floats struct{ double bool }

func (f x64Floats) letter() string {
	if f.double {
		return "D"
	}
	return "S"
}

// sign returns 64 bits of which those of the signs are set.
func (f x64Floats) sign() uint64 {
	if f.double {
		return 1 << 63
	}
	return 1<<63 | 1<<31
}

// zeroVector is the argument for an instruction that needs zeros, and allOnes
// for one that inverts the bits of another.
func (s x64) zeroVector() *value { return s.constant(constant{kind: ssa.TypeV128}) }
func (s x64) allOnes() *value {
	return s.constant(constant{kind: ssa.TypeV128, lo: ^uint64(0), hi: ^uint64(0)})
}

// three selects the instruction op for v, which has its arguments in the order of
// Go's assembler, the last one first.
func (s x64) three(v *ssa.Value, op x64Op, x, y *ssa.Value) {
	s.both(v, x, y, func(w *writer, d, x, y reg) { op.write(w, y, x, d) })
}

// both selects what write writes for v, whose arguments are x and y. It does not
// write the result before it has read them.
func (s x64) both(v, x, y *ssa.Value, write func(w *writer, d, x, y reg)) {
	s.add(&inst{dst: s.result(v), args: []*value{s.use(x), s.use(y)}, write: func(w *writer, d reg, a []reg) { write(w, d, a[0], a[1]) }})
}

// with is like both for a value that is no operation of the program.
func (s x64) with(v, x *ssa.Value, y *value, write func(w *writer, d, x, y reg)) {
	s.add(&inst{dst: s.result(v), args: []*value{s.use(x), y}, write: func(w *writer, d reg, a []reg) { write(w, d, a[0], a[1]) }})
}

// masked selects the instruction op for v, whose last operand has the bits of mask
// in both halves.
func (s x64) masked(v *ssa.Value, op string, mask uint64) {
	s.unary(v, v.Args[0], func(w *writer, d, x reg) { w.with(op, w.each(mask), x, d) })
}

// minMax selects the instructions for the smaller or the larger of two floats, of
// every lane: -0 is smaller than 0, and a NaN gives one. That of the processor
// returns its second operand for two zeros, and if there is a NaN.
func (s x64) minMax(v *ssa.Value, f x64Floats, isMax bool) {
	op, join, size := "VMINP", "VORPS", f.letter()
	if isMax {
		op, join = "VMAXP", "VANDPS"
	}
	shift, n := "VPSRLD", "$10"
	if f.double {
		shift, n = "VPSRLQ", "$13"
	}
	s.both(v, v.Args[0], v.Args[1], func(w *writer, d, x, y reg) {
		w.on(op+size, x, y, x64Vec)
		w.on(op+size, y, x, x64Vec0)
		w.on(join, x64Vec0, x64Vec, x64Vec)
		w.with("VCMPP"+size, []string{"$3"}, y, x, x64Vec0) // whether one is a NaN
		w.on("VORPS", x64Vec0, x64Vec, x64Vec)
		w.with(shift, []string{n}, x64Vec0, x64Vec0)
		w.on("VANDNPS", x64Vec, x64Vec0, d)
	})
}

// vector selects the instructions of an operation on vectors.
func (s x64) vector(v *ssa.Value) {
	if v.Aux == "simd_v128_and" {
		for i, y := range v.Args {
			if y = resolve(y); s.only(y) && y.Aux == "simd_v128_not" {
				s.three(v, x64Op{name: "VPANDN"}, y.Args[0], v.Args[1-i])
				return
			}
		}
	}
	if op, ok := x64VectorBinary[v.Aux]; ok {
		if v.Aux == "simd_i32x4_mul" && hasShortFactors(v) {
			op = x64VectorBinary[dotProduct]
		}
		s.three(v, op, v.Args[0], v.Args[1])
		return
	}
	if op, ok := x64VectorSwapped[v.Aux]; ok {
		s.three(v, op, v.Args[1], v.Args[0])
		return
	}
	if op, ok := x64VectorUnary[v.Aux]; ok {
		s.one(v, op, v.Args[0])
		return
	}
	if op, ok := x64Zero[v.Aux]; ok {
		s.with(v, v.Args[0], s.zeroVector(), func(w *writer, d, x, zero reg) { op.write(w, x, zero, d) })
		return
	}
	if e, ok := x64Extensions[v.Aux]; ok {
		// Another operation may need the same. If none does any more, its register
		// has the result.
		s.add(&inst{dst: s.result(v), args: []*value{s.widened(v.Args[0], e)}, tied: true, write: func(*writer, reg, []reg) {}})
		return
	}
	if s.laneOperation(v) || s.comparisonOfLanes(v) || s.product(v) || s.conversion(v) {
		return
	}
	x := v.Args[0]
	switch v.Aux {
	case shuffleName:
		p, ok := constantOf(v.Args[2])
		if !ok {
			s.callGo(v)
			return
		}
		s.shuffle(v, p)
	case "simd_i8x16_swizzle":
		// With its upper bit set, an index gives 0, as one that is out of range has to.
		if p, ok := constantOf(v.Args[1]); ok {
			s.lookup(v, x, p)
			return
		}
		s.both(v, x, v.Args[1], func(w *writer, d, x, y reg) {
			w.with("VPADDUSB", w.each(0x7070707070707070), y, x64Vec)
			w.on("VPSHUFB", x64Vec, x, d)
		})
	case "simd_v128_not":
		s.with(v, x, s.allOnes(), func(w *writer, d, x, ones reg) { w.on("VPXOR", ones, x, d) })
	case "simd_v128_bitselect":
		s.add(&inst{dst: s.result(v), args: []*value{s.use(x), s.use(v.Args[1]), s.use(v.Args[2])}, write: func(w *writer, d reg, a []reg) {
			w.on("VPAND", a[0], a[2], x64Vec)
			w.on("VPANDN", a[1], a[2], d)
			w.on("VPOR", x64Vec, d, d)
		}})
	case "simd_i16x8_extadd_pairwise_i8x16_s":
		s.unary(v, x, func(w *writer, d, x reg) {
			w.with("VMOVDQU", w.each(0x0101010101010101), x64Vec)
			w.on("VPMADDUBSW", x, x64Vec, d)
		})
	case "simd_i16x8_extadd_pairwise_i8x16_u":
		s.masked(v, "VPMADDUBSW", 0x0101010101010101)
	case "simd_i32x4_extadd_pairwise_i16x8_s":
		s.masked(v, "VPMADDWD", 0x0001000100010001)
	case "simd_i32x4_extadd_pairwise_i16x8_u":
		s.unary(v, x, func(w *writer, d, x reg) {
			w.with("VPSRLD", []string{"$16"}, x, x64Vec)
			w.with("VPAND", w.each(0x0000FFFF0000FFFF), x, d)
			w.on("VPADDD", x64Vec, d, d)
		})
	case "simd_i64x2_abs":
		s.with(v, x, s.zeroVector(), func(w *writer, d, x, zero reg) {
			w.on("VPCMPGTQ", x, zero, x64Vec) // the sign everywhere
			w.on("VPXOR", x64Vec, x, d)
			w.on("VPSUBQ", x64Vec, d, d)
		})
	case "simd_i8x16_popcnt":
		// The sum of what a table has for the two halves of a byte.
		s.unary(v, x, func(w *writer, d, x reg) {
			w.with("VPAND", w.each(0x0F0F0F0F0F0F0F0F), x, x64Vec)
			w.with("VPSRLW", []string{"$4"}, x, x64Vec0)
			w.with("VPAND", w.each(0x0F0F0F0F0F0F0F0F), x64Vec0, x64Vec0)
			w.with("VMOVDQU", w.both(0x0302020102010100, 0x0403030203020201), d)
			w.on("VPSHUFB", x64Vec, d, x64Vec)
			w.on("VPSHUFB", x64Vec0, d, d)
			w.on("VPADDB", x64Vec, d, d)
		})
	case anyTrue, "simd_i8x16_all_true", "simd_i16x8_all_true", "simd_i32x4_all_true", "simd_i64x2_all_true":
		s.set(v)
	case "simd_i16x8_bitmask":
		s.with(v, x, s.zeroVector(), func(w *writer, d, x, zero reg) {
			w.on("VPACKSSWB", zero, x, x64Vec)
			w.on("VPMOVMSKB", x64Vec, d)
		})
	case "simd_f32x4_abs", "simd_f64x2_abs":
		s.masked(v, "VANDPS", ^x64Floats{double: v.Aux == "simd_f64x2_abs"}.sign())
	case "simd_f32x4_neg", "simd_f64x2_neg":
		s.masked(v, "VXORPS", x64Floats{double: v.Aux == "simd_f64x2_neg"}.sign())
	case "simd_f32x4_min", "simd_f32x4_max", "simd_f64x2_min", "simd_f64x2_max":
		s.minMax(v, x64Floats{double: v.Aux == "simd_f64x2_min" || v.Aux == "simd_f64x2_max"}, v.Aux == "simd_f32x4_max" || v.Aux == "simd_f64x2_max")
	default:
		s.callGo(v)
	}
}

// limits are the smallest and the largest integer that something can be.
type limits struct{ lo, hi int64 }

// limitsOfBits returns the limits of all integers of n bits, with a sign or without.
func limitsOfBits(n uint32, isSigned bool) limits {
	if isSigned {
		return limits{-1 << (n - 1), 1<<(n-1) - 1}
	}
	return limits{0, 1<<n - 1}
}

// x64Extended has the operations whose lanes of the given size are made of ones of
// half the size, by the limits of these.
var x64Extended = map[lane]map[any]limits{
	1: {
		"simd_i16x8_extend_low_i8x16_s": limitsOfBits(8, true), "simd_i16x8_extend_high_i8x16_s": limitsOfBits(8, true), "simd_v128_load8x8_s": limitsOfBits(8, true),
		"simd_i16x8_extend_low_i8x16_u": limitsOfBits(8, false), "simd_i16x8_extend_high_i8x16_u": limitsOfBits(8, false), "simd_v128_load8x8_u": limitsOfBits(8, false),
	},
	2: {
		"simd_i32x4_extend_low_i16x8_s": limitsOfBits(16, true), "simd_i32x4_extend_high_i16x8_s": limitsOfBits(16, true), "simd_v128_load16x4_s": limitsOfBits(16, true),
		"simd_i32x4_extend_low_i16x8_u": limitsOfBits(16, false), "simd_i32x4_extend_high_i16x8_u": limitsOfBits(16, false), "simd_v128_load16x4_u": limitsOfBits(16, false),
	},
}

// limitsOf returns what is known of the integers with a sign in the lanes of v,
// which have 16 or 32 bits.
func (l lane) limitsOf(v *ssa.Value) limits {
	v = resolve(v)
	all := limitsOfBits(l.bits(), true)
	if c, ok := constantOf(v); ok {
		out := limits{all.hi, all.lo}
		for i := range l.count() {
			at, unused := i*l.bits(), 64-l.bits()
			x := int64([2]uint64{c.lo, c.hi}[at/64]>>(at%64)<<unused) >> unused
			out = limits{min(out.lo, x), max(out.hi, x)}
		}
		return out
	}
	if out, ok := x64Extended[l][accessOf(v)]; ok {
		if l == 2 && len(v.Args) == 1 { // no load
			if from := lane(1).limitsOf(v.Args[0]); from.lo >= out.lo {
				return from
			}
		}
		return out
	}
	if size, ok := laneShifts[shiftRightUnsigned][v.Aux]; ok && size == l {
		if k, ok := constantOf(v.Args[1]); ok && uint32(k.lo)%l.bits() != 0 {
			return limitsOfBits(l.bits()-uint32(k.lo)%l.bits(), false)
		}
	}
	if v.Aux == "simd_v128_and" {
		for _, x := range v.Args {
			if _, ok := constantOf(x); ok {
				if mask := l.limitsOf(x); mask.lo >= 0 {
					return limits{0, mask.hi}
				}
			}
		}
	}
	if l == 2 && v.Aux == "simd_i32x4_splat" {
		x := resolve(v.Args[0])
		if c, ok := constantOf(x); ok {
			return limits{int64(int32(c.lo)), int64(int32(c.lo))}
		}
		switch {
		case x.Op == ssa.OpLoad8U, x.Aux == "simd_i8x16_extract_lane_u":
			return limitsOfBits(8, false)
		case x.Op == ssa.OpLoad16U, x.Aux == "simd_i16x8_extract_lane_u":
			return limitsOfBits(16, false)
		case x.Op == ssa.OpLoad8S, x.Op == ssa.OpLoad16S, x.Aux == "i32_extend8_s", x.Aux == "i32_extend16_s", signedExtracts[x.Aux]:
			return limitsOfBits(16, true)
		}
	}
	return all
}

// hasShortFactors reports whether the instruction for dot products of lanes of 16
// bits multiplies the lanes of 32 bits of v: if they all fit into 16 bits with a
// sign, and the upper halves of one factor are zero.
func hasShortFactors(v *ssa.Value) bool {
	x, y := lane(2).limitsOf(v.Args[0]), lane(2).limitsOf(v.Args[1])
	return min(x.lo, y.lo) >= -1<<15 && max(x.hi, y.hi) < 1<<15 && max(x.lo, y.lo) >= 0
}

// comparisonOfLanes selects the instructions of a comparison of integers that
// needs more than one, and reports whether v is one.
func (s x64) comparisonOfLanes(v *ssa.Value) bool {
	if c, ok := x64Inverted[v.Aux]; ok {
		x, y := v.Args[0], v.Args[1]
		if c.swap {
			x, y = y, x
		}
		s.add(&inst{dst: s.result(v), args: []*value{s.use(x), s.use(y), s.allOnes()}, early: true, write: func(w *writer, d reg, a []reg) {
			w.on(c.op, a[1], a[0], d)
			w.on("VPXOR", a[2], d, d)
		}})
		return true
	}
	c, ok := x64Through[v.Aux]
	if !ok {
		return false
	}
	if !c.not {
		s.both(v, v.Args[0], v.Args[1], func(w *writer, d, x, y reg) {
			w.on(c.op+c.l.letter(), y, x, x64Vec)
			w.on("VPCMPEQ"+c.l.letter(), x, x64Vec, d)
		})
		return true
	}
	s.add(&inst{dst: s.result(v), args: []*value{s.use(v.Args[0]), s.use(v.Args[1]), s.allOnes()}, early: true, write: func(w *writer, d reg, a []reg) {
		w.on(c.op+c.l.letter(), a[1], a[0], x64Vec)
		w.on("VPCMPEQ"+c.l.letter(), a[0], x64Vec, d)
		w.on("VPXOR", a[2], d, d)
	}})
	return true
}

// product selects the instructions of a multiplication of integers that needs more
// than one, and reports whether v is one.
func (s x64) product(v *ssa.Value) bool {
	if ops, ok := x64Products[v.Aux]; ok {
		x, y := s.use(v.Args[0]), s.use(v.Args[1])
		s.combine(v, ops[2], s.step(x64Op{name: ops[0]}, x, y), s.step(x64Op{name: ops[1]}, x, y))
		return true
	}
	if ops, ok := x64Widened[v.Aux]; ok {
		s.combine(v, ops.mul, s.widened(v.Args[0], ops.widen), s.widened(v.Args[1], ops.widen))
		return true
	}
	switch v.Aux {
	case "simd_i16x8_q15mulr_sat_s":
		s.both(v, v.Args[0], v.Args[1], func(w *writer, d, x, y reg) {
			w.on("VPMULHRSW", y, x, d)
			w.with("VPCMPEQW", w.each(0x8000800080008000), d, x64Vec) // the one that is too large
			w.on("VPXOR", x64Vec, d, d)
		})
	case "simd_i64x2_mul":
		// The products of a lower half and an upper half count for the upper half
		// of the result alone.
		s.both(v, v.Args[0], v.Args[1], func(w *writer, d, x, y reg) {
			w.with("VPSRLQ", []string{"$32"}, x, x64Vec)
			w.on("VPMULUDQ", y, x64Vec, x64Vec)
			w.with("VPSRLQ", []string{"$32"}, y, x64Vec0)
			w.on("VPMULUDQ", x, x64Vec0, x64Vec0)
			w.on("VPADDQ", x64Vec0, x64Vec, x64Vec)
			w.with("VPSLLQ", []string{"$32"}, x64Vec, x64Vec)
			w.on("VPMULUDQ", y, x, d)
			w.on("VPADDQ", x64Vec, d, d)
		})
	default:
		return false
	}
	return true
}

// conversion selects the instructions of a conversion between integers and floats
// that needs more than one, and reports whether v is one. The instruction to
// integers gives the smallest one for what it has none for.
func (s x64) conversion(v *ssa.Value) bool {
	x := v.Args[0]
	switch v.Aux {
	case "simd_f32x4_convert_i32x4_u":
		s.unary(v, x, func(w *writer, d, x reg) {
			w.with("VPSRLD", []string{"$16"}, x, x64Vec)
			w.with("VPAND", w.each(0x0000FFFF0000FFFF), x, d)
			w.on("VCVTDQ2PS", x64Vec, x64Vec)
			w.on("VCVTDQ2PS", d, d)
			w.with("VMULPS", w.each(0x4780000047800000), x64Vec, x64Vec) // by 65536
			w.on("VADDPS", x64Vec, d, d)
		})
	case "simd_f64x2_convert_low_i32x4_u":
		// As the lowest bits of 2 to the power of 52, which is taken away.
		s.unary(v, x, func(w *writer, d, x reg) {
			w.with("VPUNPCKLDQ", w.each(0x4330000043300000), x, d)
			w.with("VSUBPD", w.each(0x4330000000000000), d, d)
		})
	case "simd_i32x4_trunc_sat_f32x4_s":
		s.unary(v, x, func(w *writer, d, x reg) {
			w.with("VCMPPS", []string{"$7"}, x, x, x64Vec) // whether it is no NaN
			w.on("VANDPS", x, x64Vec, x64Vec)
			w.with("VCMPPS", append([]string{"$5"}, w.each(0x4F0000004F000000)...), x64Vec, x64Vec0) // not below 2 to the power of 31
			w.on("VCVTTPS2DQ", x64Vec, d)
			w.on("VPXOR", x64Vec0, d, d)
		})
	case "simd_i32x4_trunc_sat_f32x4_u":
		// The sum of what there is an integer with a sign for, or the smallest one,
		// and of what is above 2 to the power of 31.
		s.add(&inst{dst: s.result(v), args: []*value{s.use(x), s.zeroVector()}, early: true, write: func(w *writer, d reg, a []reg) {
			limit := w.each(0x4F0000004F000000)
			w.on("VMAXPS", a[1], a[0], d) // 0 for a NaN, too
			w.with("VSUBPS", limit, d, x64Vec)
			w.with("VCMPPS", append([]string{"$5"}, limit...), x64Vec, x64Vec0)
			w.on("VCVTTPS2DQ", x64Vec, x64Vec)
			w.on("VPXOR", x64Vec0, x64Vec, x64Vec)
			w.on("VPMAXSD", a[1], x64Vec, x64Vec)
			w.on("VCVTTPS2DQ", d, d)
			w.on("VPADDD", x64Vec, d, d)
		}})
	case "simd_i32x4_trunc_sat_f64x2_s_zero":
		s.unary(v, x, func(w *writer, d, x reg) {
			w.with("VCMPPD", []string{"$7"}, x, x, x64Vec)
			w.on("VANDPD", x, x64Vec, x64Vec)
			w.with("VMINPD", w.each(0x41DFFFFFFFC00000), x64Vec, x64Vec) // the largest integer
			w.on("VCVTTPD2DQX", x64Vec, d)
		})
	case "simd_i32x4_trunc_sat_f64x2_u_zero":
		s.with(v, x, s.zeroVector(), func(w *writer, d, x, zero reg) {
			w.on("VMAXPD", zero, x, x64Vec)
			w.with("VMINPD", w.each(0x41EFFFFFFFE00000), x64Vec, x64Vec) // the largest integer
			w.with("VROUNDPD", []string{"$11"}, x64Vec, x64Vec)
			w.with("VADDPD", w.each(0x4330000000000000), x64Vec, x64Vec) // has it as its lowest bits
			w.with("VSHUFPS", []string{"$0x88"}, zero, x64Vec, d)
		})
	default:
		return false
	}
	return true
}

func (s x64) splat(v *ssa.Value, l lane) {
	isFloat := v.Args[0].Type.IsFloat()
	in := &inst{dst: s.result(v), args: []*value{s.operand(v.Args[0])}, write: func(w *writer, d reg, a []reg) {
		x := a[0]
		if !isFloat {
			w.on("VMOVQ", x, d)
			x = d
		}
		w.spread(l, d, x, a[1:])
	}}
	if l == 0 {
		in.args, in.early = append(in.args, s.zeroVector()), true
	}
	s.add(in)
}

// spread copies the lowest lane of x to every lane of d. For one of 8 bits it needs
// a register with zeros.
func (w *writer) spread(l lane, d, x reg, zero []reg) {
	switch l {
	case 0:
		w.on("VPSHUFB", zero[0], x, d)
	case 1:
		w.with("VPSHUFLW", []string{"$0"}, x, d)
		w.with("VPSHUFD", []string{"$0"}, d, d)
	case 2:
		w.with("VPSHUFD", []string{"$0"}, x, d)
	case 3:
		w.on("VMOVDDUP", x, d)
	}
}

func (s x64) extract(v *ssa.Value, l lane, i uint32) {
	isFloat := v.Type.IsFloat()
	s.unary(v, v.Args[0], func(w *writer, d, x reg) {
		switch {
		case isFloat && i == 0:
			w.move(v.Type, d, x)
		case isFloat && l == 2:
			w.with("VPSHUFD", []string{number(int64(i))}, x, d)
		case isFloat:
			w.on("VPUNPCKHQDQ", x, x, d)
		case l >= 2 && i == 0:
			w.on([...]string{2: "VMOVD", 3: "VMOVQ"}[l], x, d)
		default:
			w.with("VPEXTR"+l.letter(), []string{number(int64(i))}, x, d)
			if signedExtracts[v.Aux] {
				w.on([...]string{"MOVBLSX", "MOVWLSX"}[l], d, d)
			}
		}
	})
}

func (s x64) replace(v *ssa.Value, l lane, i uint32) {
	isFloat := v.Args[2].Type.IsFloat()
	s.both(v, v.Args[0], v.Args[2], func(w *writer, d, x, y reg) {
		switch {
		case !isFloat:
			w.with("VPINSR"+l.letter(), []string{number(int64(i))}, y, x, d)
		case l == 2:
			w.with("VINSERTPS", []string{number(int64(i << 4))}, y, x, d)
		case i == 0:
			w.with("VBLENDPD", []string{"$1"}, y, x, d)
		default:
			w.on("VPUNPCKLQDQ", y, x, d)
		}
	})
}

func (s x64) shiftLanes(v *ssa.Value, l lane, kind shiftKind) {
	op := [...]string{"VPSLL", "VPSRA", "VPSRL"}[kind]
	k, isConst := constantOf(v.Args[1])
	n := k.lo % uint64(l.bits())
	args := []*value{s.use(v.Args[0])}
	if !isConst {
		args = append(args, s.use(v.Args[1]))
	}
	// by writes the shift of x by as many bits, and by more, for lanes of that
	// size. The instruction takes a number that is not constant from a vector
	// register.
	by := func(w *writer, op string, more uint64, d, x reg) {
		if isConst {
			w.with(op, []string{imm(n + more)}, x, d)
			return
		}
		w.on(op, x64Vec0, x, d)
	}
	count := func(w *writer, a []reg, more uint64) {
		if isConst {
			return
		}
		w.on("MOVL", a[1], x64Scratch)
		w.with("ANDL", []string{imm(uint64(l.bits() - 1))}, x64Scratch)
		if more != 0 {
			w.with("ADDL", []string{imm(more)}, x64Scratch)
		}
		w.on("VMOVD", x64Scratch, x64Vec0)
	}
	in := &inst{dst: s.result(v), args: args}
	s.add(in)
	switch {
	case l == 0 && kind == shiftRight:
		// Each byte becomes the upper one of two.
		in.write = func(w *writer, d reg, a []reg) {
			x := a[0]
			count(w, a, 8)
			w.on("VPUNPCKLBW", x, x, x64Vec)
			by(w, "VPSRAW", 8, x64Vec, x64Vec)
			w.on("VPUNPCKHBW", x, x, d)
			by(w, "VPSRAW", 8, d, d)
			w.on("VPACKSSWB", d, x64Vec, d)
		}
	case l == 0:
		// What moves to the other one of two bytes does not belong there, and a mask
		// takes it away.
		mask, outer := uint64(0xFF)<<n&0xFF, uint64(0) // and the byte of the two that nothing comes to
		if kind == shiftRightUnsigned {
			mask, outer = 0xFF>>n, 1
		}
		if !isConst {
			in.args = append(in.args, s.allOnes())
		}
		in.write = func(w *writer, d reg, a []reg) {
			if isConst {
				by(w, op+"W", 0, d, a[0])
				w.with("VPAND", w.each(mask*everyByte), d, d)
				return
			}
			count(w, a, 0)
			by(w, op+"W", 0, x64Vec, a[2])
			w.with("VPSHUFB", w.each(outer*everyByte), x64Vec, x64Vec)
			by(w, op+"W", 0, d, a[0])
			w.on("VPAND", x64Vec, d, d)
		}
	case l == 3 && kind == shiftRight:
		// Without the sign, which is put back by a subtraction.
		in.write = func(w *writer, d reg, a []reg) {
			count(w, a, 0)
			by(w, "VPSRLQ", 0, d, a[0])
			if isConst {
				w.with("VMOVDQU", w.each(1<<63>>n), x64Vec)
			} else {
				w.with("VMOVDQU", w.each(1<<63), x64Vec)
				w.on("VPSRLQ", x64Vec0, x64Vec, x64Vec)
			}
			w.on("VPXOR", x64Vec, d, d)
			w.on("VPSUBQ", x64Vec, d, d)
		}
	default:
		in.write = func(w *writer, d reg, a []reg) {
			count(w, a, 0)
			by(w, op+l.letter(), 0, d, a[0])
		}
	}
}

// bytesOf returns the operand for the instruction that looks up the bytes p, and
// takes 0 for one that is not there: it does so if the upper bit is set.
func (w *writer) bytesOf(p constant) []string {
	of := [2]uint64{p.lo, p.hi}
	for i := range 16 {
		if of[i/8]>>(8*(i%8))&0xFF > 15 {
			of[i/8] |= 0x80 << (8 * (i % 8))
		}
	}
	return w.both(of[0], of[1])
}

// lookup selects the instruction that takes the bytes p of x.
func (s x64) lookup(v, x *ssa.Value, p constant) {
	s.unary(v, x, func(w *writer, d, x reg) { w.with("VPSHUFB", w.bytesOf(p), x, d) })
}

// shuffle selects the instructions of a shuffle that takes the bytes p of its two
// arguments: one instruction for a pattern that there is one for, and else a
// lookup in each.
func (s x64) shuffle(v *ssa.Value, p constant) {
	f := shuffledBy(v.Args[0], v.Args[1], p)
	isZero := func(v *ssa.Value) bool {
		c, ok := constantOf(v)
		return ok && c.lo == 0 && c.hi == 0
	}
	if f.is(0, func(i int) int { return i }) {
		s.unary(v, f.x, func(w *writer, d, n reg) { w.move(ssa.TypeV128, d, n) })
		return
	}
	// lanes returns which lane of the arguments each one of the result is, if the
	// shuffle is one of such lanes.
	lanes := func(l lane) ([]int, bool) {
		size := 1 << l
		out := make([]int, l.count())
		for i, from := range f.idx {
			if i%size == 0 {
				out[i/size] = from / size
			}
			if from != out[i/size]*size+i%size {
				return nil, false
			}
		}
		return out, true
	}
	words, isWords := lanes(2)
	pick := func(of []int) string {
		k := 0
		for i, from := range of {
			k |= from % 4 << (2 * i)
		}
		return number(int64(k))
	}
	if isWords && f.same {
		s.one(v, x64Op{"VPSHUFD", pick(words)}, f.x)
		return
	}
	for _, o := range []struct {
		from int
		x, y *ssa.Value
	}{{0, f.x, f.y}, {16, f.y, f.x}} {
		for l := range lane(4) {
			size, half := 1<<l, 8>>l
			for h, op := range []string{"VPUNPCKL", "VPUNPCKH"} {
				if f.is(o.from, func(i int) int { return i/size%2*16 + (h*half+i/size/2)*size + i%size }) {
					s.three(v, x64Op{name: op + [...]string{"BW", "WD", "DQ", "QDQ"}[l]}, o.x, o.y)
					return
				}
			}
		}
		for n := 1; n < 16; n++ {
			if !f.is(o.from, func(i int) int { return i + n }) {
				continue
			}
			switch {
			case isZero(o.y):
				s.one(v, x64Op{"VPSRLDQ", number(int64(n))}, o.x)
			case isZero(o.x):
				s.one(v, x64Op{"VPSLLDQ", number(int64(16 - n))}, o.y)
			default:
				s.three(v, x64Op{"VPALIGNR", number(int64(n))}, o.y, o.x)
			}
			return
		}
	}
	if halves, ok := lanes(1); ok {
		// Each from its place in one of the two.
		mask, isBlend := 0, true
		for i, from := range halves {
			isBlend = isBlend && from%8 == i
			mask |= from / 8 << i
		}
		if isBlend {
			s.three(v, x64Op{"VPBLENDW", number(int64(mask))}, f.x, f.y)
			return
		}
		// Those of one half, among themselves.
		for h, op := range []string{"VPSHUFLW", "VPSHUFHW"} {
			inHalf := f.same
			for i, from := range halves {
				if i/4 == h {
					inHalf = inHalf && from/4 == h
				} else {
					inHalf = inHalf && from == i
				}
			}
			if inHalf {
				s.one(v, x64Op{op, pick(halves[4*h : 4*h+4])}, f.x)
				return
			}
		}
	}
	if isWords && words[0]/4 == words[1]/4 && words[2]/4 == words[3]/4 {
		// Two of each, as it takes some of both.
		x, y := f.x, f.y
		if words[0] >= 4 {
			x, y = y, x
		}
		s.three(v, x64Op{"VSHUFPS", pick(words)}, x, y)
		return
	}
	// The bytes that each argument gives, and 16 for those of the other one.
	var of [2]constant
	for i, from := range f.idx {
		for j := range of {
			b := uint64(16)
			if from/16 == j {
				b = uint64(from % 16)
			}
			if i < 8 {
				of[j].lo |= b << (8 * i)
			} else {
				of[j].hi |= b << (8 * (i - 8))
			}
		}
	}
	switch {
	case f.same || isZero(f.y):
		s.lookup(v, f.x, of[0])
	case isZero(f.x):
		s.lookup(v, f.y, of[1])
	default:
		s.both(v, f.x, f.y, func(w *writer, d, x, y reg) {
			w.with("VPSHUFB", w.bytesOf(of[0]), x, x64Vec)
			w.with("VPSHUFB", w.bytesOf(of[1]), y, d)
			w.on("VPOR", x64Vec, d, d)
		})
	}
}

// x64VectorLoads has the instructions of the loads of vectors that need only one.
var x64VectorLoads = map[any]string{
	"simd_v128_load": "VMOVDQU", "simd_v128_load_nc": "VMOVDQU", "simd_v128_load_rng": "VMOVDQU",
	"simd_v128_load32_zero": "VMOVD", "simd_v128_load64_zero": "VMOVQ", "simd_v128_load32_splat": "VBROADCASTSS", "simd_v128_load64_splat": "VMOVDDUP",
	"simd_v128_load8x8_s": "VPMOVSXBW", "simd_v128_load8x8_u": "VPMOVZXBW", "simd_v128_load16x4_s": "VPMOVSXWD", "simd_v128_load16x4_u": "VPMOVZXWD",
	"simd_v128_load32x2_s": "VPMOVSXDQ", "simd_v128_load32x2_u": "VPMOVZXDQ",
}

// vectorMemory selects the instructions of a load or a store of a vector. What
// is out of bounds traps as it does for the other accesses, so those that leave
// it to one before them to trap are no different here.
func (s x64) vectorMemory(v *ssa.Value) {
	off, access := s.number(v.Args[1]), accessOf(v)
	if op, ok := x64VectorLoads[access]; ok {
		s.load(v, op, off)
		return
	}
	if access == vectorStoreName {
		s.store(v, v.Args[2], "VMOVDQU", off)
		return
	}
	p := s.locate(v.Args[0], off)
	n := len(p.regs)
	if l, ok := loadSplats[access]; ok {
		s.add(&inst{dst: s.result(v), args: append(p.regs, s.zeroVector()), early: true, write: func(w *writer, d reg, a []reg) {
			w.with("VPINSR"+l.letter(), []string{"$0", p.there(w, a)}, a[n], d)
			w.spread(l, d, d, a[n:])
		}})
		return
	}
	l, i, isLoad, ok := s.laneAccess(v, access)
	if !ok {
		return
	}
	in := &inst{args: append(p.regs, s.use(v.Args[3])), write: func(w *writer, _ reg, a []reg) {
		switch {
		case l == 2 && i == 0:
			w.op("VMOVD", w.name(a[n]), p.there(w, a))
		case l == 3:
			w.op([...]string{"VMOVQ", "VMOVHPD"}[i], w.name(a[n]), p.there(w, a))
		default:
			w.op("VPEXTR"+l.letter(), number(int64(i)), w.name(a[n]), p.there(w, a))
		}
	}}
	if isLoad {
		in.dst = s.result(v)
		in.write = func(w *writer, d reg, a []reg) {
			w.with("VPINSR"+l.letter(), []string{number(int64(i)), p.there(w, a)}, a[n], d)
		}
	}
	s.add(in)
}
