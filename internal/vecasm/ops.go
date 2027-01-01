package vecasm

import (
	"maps"
	"slices"
	"strings"

	"github.com/goccy/wasm2go/internal/ssa"
)

// What the selections for the architectures have in common.

// location is where an instruction accesses the memory: at the sum of what its
// registers have and of off.
type location struct {
	regs []*value
	off  uint64
}

// split returns the address of what is off bytes from addr as another one and how
// far it is from that: without the constants that are added to it for this access
// alone. An address of 32 bits keeps them, as it wraps.
func (s *selector) split(addr *ssa.Value, off uint64) (*ssa.Value, uint64) {
	for {
		if addr = resolve(addr); addr.Op != ssa.OpAdd64 || !s.only(addr) {
			return addr, off
		}
		x, k, ok := constantArg(addr)
		if !ok || k >= 1<<31 {
			return addr, off
		}
		addr, off = x, off+k
	}
}

// operand returns the value for v, of whose register an instruction reads 32 bits
// if v is an i32: they may be the lower ones of an i64.
func (s *selector) operand(v *ssa.Value) *value {
	if v.Type == ssa.TypeI32 {
		v = resolve(v)
		for s.only(v) && (v.Op == ssa.OpTrunc64To32 || v.Op == ssa.OpHelperCall && v.Aux == "i32_wrap_i64") {
			v = resolve(v.Args[0])
		}
	}
	return s.use(v)
}

// unary selects what write writes for v, which has one argument that counts.
func (s *selector) unary(v, x *ssa.Value, write func(w *writer, d, n reg)) {
	s.add(&inst{dst: s.result(v), args: []*value{s.operand(x)}, write: func(w *writer, d reg, a []reg) { write(w, d, a[0]) }})
}

// ones returns the integer of type t with all bits set.
func ones(t ssa.Type) uint64 { return ^uint64(0) >> (64 - bitsOf(t)) }

// bitsOf returns the size of an integer of type t.
func bitsOf(t ssa.Type) int {
	if t == ssa.TypeI64 {
		return 64
	}
	return 32
}

// constantArg returns the constant among the two arguments of v, and the other
// one. The last one may be any if the operation is none that lets them change
// places.
func constantArg(v *ssa.Value) (x *ssa.Value, k uint64, ok bool) {
	if c, ok := constantOf(v.Args[1]); ok {
		return v.Args[0], c.lo, true
	}
	switch v.Op {
	case ssa.OpAdd32, ssa.OpAdd64, ssa.OpMul32, ssa.OpMul64, ssa.OpAnd32, ssa.OpAnd64, ssa.OpOr32, ssa.OpOr64, ssa.OpXor32, ssa.OpXor64:
		if c, ok := constantOf(v.Args[0]); ok {
			return v.Args[1], c.lo, true
		}
	}
	return nil, 0, false
}

// union returns a table with what all of these have.
func union[V any](all ...map[any]V) map[any]V {
	out := map[any]V{}
	for _, m := range all {
		maps.Copy(out, m)
	}
	return out
}

type division struct{ signed, rem bool }

var divisions = map[any]division{
	"i32_div_s": {signed: true}, "i64_div_s": {signed: true}, "i32_div_u_s": {}, "i64_div_u_s": {},
	"i32_rem_s": {signed: true, rem: true}, "i64_rem_s": {signed: true, rem: true}, "i32_rem_u_s": {rem: true}, "i64_rem_u_s": {rem: true},
}

// traps returns the helpers that the division calls for a divisor of 0, and for
// a quotient that is too large. They are zero if that cannot happen.
func (s *selector) traps(v *ssa.Value, div division) (zero, overflow Callee) {
	k, isConst := constantOf(v.Args[1])
	if !isConst || k.lo == 0 {
		zero = s.helper("wasm_trap_div_zero")
	}
	if div.signed && !div.rem && (!isConst || k.lo == ones(v.Type)) {
		overflow = s.helper("wasm_trap_int_overflow")
	}
	return zero, overflow
}

// lane is the size of the lanes of an operation, as the logarithm of the bytes.
type lane uint32

func (l lane) bits() uint32  { return 8 << l }
func (l lane) count() uint32 { return 16 >> l }

// letter is what names the lanes in the instructions of amd64.
func (l lane) letter() string { return "BWDQ"[l : l+1] }

// number returns the constant that v is, the lane or the offset of an operation.
func (s *selector) number(v *ssa.Value) uint64 {
	k, ok := constantOf(v)
	if !ok {
		s.fail("a lane or an offset that is not constant")
	}
	return k.lo
}

// shiftKind is which of the shifts of lanes one is.
type shiftKind uint8

const (
	shiftLeft shiftKind = iota
	shiftRight
	shiftRightUnsigned
)

const dotProduct = "simd_i32x4_dot_i16x8_s"

// The operations on one lane, the shifts, and the accesses to the memory of a
// lane.
var (
	splats = map[any]lane{"simd_i8x16_splat": 0, "simd_i16x8_splat": 1, "simd_i32x4_splat": 2, "simd_i64x2_splat": 3, "simd_f32x4_splat": 2, "simd_f64x2_splat": 3}

	extracts = map[any]lane{
		"simd_i8x16_extract_lane_s": 0, "simd_i8x16_extract_lane_u": 0, "simd_i16x8_extract_lane_s": 1, "simd_i16x8_extract_lane_u": 1,
		"simd_i32x4_extract_lane": 2, "simd_i64x2_extract_lane": 3, "simd_f32x4_extract_lane": 2, "simd_f64x2_extract_lane": 3,
	}
	// Those that extend the sign of the lane.
	signedExtracts = map[any]bool{"simd_i8x16_extract_lane_s": true, "simd_i16x8_extract_lane_s": true}

	replaces = map[any]lane{
		"simd_i8x16_replace_lane": 0, "simd_i16x8_replace_lane": 1, "simd_i32x4_replace_lane": 2, "simd_i64x2_replace_lane": 3,
		"simd_f32x4_replace_lane": 2, "simd_f64x2_replace_lane": 3,
	}
	// By shiftKind.
	laneShifts = [...]map[any]lane{
		{"simd_i8x16_shl": 0, "simd_i16x8_shl": 1, "simd_i32x4_shl": 2, "simd_i64x2_shl": 3},
		{"simd_i8x16_shr_s": 0, "simd_i16x8_shr_s": 1, "simd_i32x4_shr_s": 2, "simd_i64x2_shr_s": 3},
		{"simd_i8x16_shr_u": 0, "simd_i16x8_shr_u": 1, "simd_i32x4_shr_u": 2, "simd_i64x2_shr_u": 3},
	}

	// The conditions that a lane, or that every one, is not zero.
	anyTrue = "simd_v128_any_true"
	allTrue = map[any]lane{"simd_i8x16_all_true": 0, "simd_i16x8_all_true": 1, "simd_i32x4_all_true": 2, "simd_i64x2_all_true": 3}

	loadSplats = map[any]lane{"simd_v128_load8_splat": 0, "simd_v128_load16_splat": 1, "simd_v128_load32_splat": 2, "simd_v128_load64_splat": 3}
	loadLanes  = map[any]lane{"simd_v128_load8_lane": 0, "simd_v128_load16_lane": 1, "simd_v128_load32_lane": 2, "simd_v128_load64_lane": 3}
	storeLanes = map[any]lane{"simd_v128_store8_lane": 0, "simd_v128_store16_lane": 1, "simd_v128_store32_lane": 2, "simd_v128_store64_lane": 3}
)

// laneOperation selects the instructions of an operation that is a shift or
// works on one lane, and reports whether v is one.
func (s *selector) laneOperation(v *ssa.Value) bool {
	for kind, shifts := range laneShifts {
		if l, ok := shifts[v.Aux]; ok {
			s.shiftLanes(v, l, shiftKind(kind))
			return true
		}
	}
	if l, ok := splats[v.Aux]; ok {
		s.splat(v, l)
		return true
	}
	if l, ok := replaces[v.Aux]; ok {
		s.replace(v, l, uint32(s.number(v.Args[1]))%l.count())
		return true
	}
	l, ok := extracts[v.Aux]
	if ok {
		s.extract(v, l, uint32(s.number(v.Args[1]))%l.count())
	}
	return ok
}

// reads returns how many bytes v reads of x, a vector among its arguments: those
// up to the last one that the result has something of.
func (s *selector) reads(v, x *ssa.Value) int {
	if l, ok := extracts[v.Aux]; ok {
		return int(uint32(s.number(v.Args[1]))%l.count()+1) << l
	}
	if v.Aux != shuffleName {
		return whole
	}
	p, _ := constantOf(v.Args[2])
	f := shuffledBy(v.Args[0], v.Args[1], p)
	n := 0
	for _, from := range f.idx {
		if [...]*ssa.Value{f.x, f.y}[from/16] == resolve(x) {
			n = max(n, from%16+1)
		}
	}
	return n
}

const (
	vectorStoreName = "simd_v128_store"
	shuffleName     = "simd_i8x16_shuffle"
)

// memory64Accesses has the names above and those of the other accesses of
// vectors, by the ones they have for a memory with 64-bit addresses.
var memory64Accesses = func() map[any]any {
	names := slices.Concat(slices.Collect(maps.Keys(vectorLoads)), slices.Collect(maps.Keys(loadSplats)),
		slices.Collect(maps.Keys(loadLanes)), slices.Collect(maps.Keys(storeLanes)), []any{vectorStoreName})
	out := map[any]any{}
	for _, name := range names {
		out["simd_m64"+strings.TrimPrefix(name.(string), "simd")] = name
	}
	return out
}()

// accessOf returns the name of v, an access of a vector, for a memory with 32-bit
// addresses.
func accessOf(v *ssa.Value) any {
	if name, ok := memory64Accesses[v.Aux]; ok {
		return name
	}
	return v.Aux
}

// laneAccess returns which lane v, whose name is access, loads or stores. If v
// does neither, it is done by a Go function.
func (s *selector) laneAccess(v *ssa.Value, access any) (l lane, i uint32, isLoad, ok bool) {
	if l, isLoad = loadLanes[access]; !isLoad {
		if l, ok = storeLanes[access]; !ok {
			s.callGo(v)
			return 0, 0, false, false
		}
	}
	return l, uint32(s.number(v.Args[2])) % l.count(), isLoad, true
}

// shuffled is a shuffle: the byte i of the result is the byte idx[i] of x and y,
// one after the other. If it takes bytes of one argument alone, both are that one,
// and the places are those in it.
type shuffled struct {
	x, y *ssa.Value
	idx  [16]int
	same bool // x and y are the same value
}

func shuffledBy(x, y *ssa.Value, p constant) shuffled {
	f := shuffled{x: resolve(x), y: resolve(y)}
	for i := range f.idx {
		f.idx[i] = int([2]uint64{p.lo, p.hi}[i/8]>>(8*(i%8))) & 31
		if f.x == f.y {
			f.idx[i] &= 15
		}
	}
	if !slices.ContainsFunc(f.idx[:], func(i int) bool { return i >= 16 }) {
		f.y = f.x
	} else if !slices.ContainsFunc(f.idx[:], func(i int) bool { return i < 16 }) {
		f.x = f.y
		for i := range f.idx {
			f.idx[i] -= 16
		}
	}
	f.same = f.x == f.y
	return f
}

// is reports whether the byte i of the result is the byte want(i), counted from
// the first one of from, for each.
func (f *shuffled) is(from int, want func(i int) int) bool {
	for i, got := range f.idx {
		k := (want(i) + from) % 32
		if f.same {
			k %= 16
		}
		if got != k {
			return false
		}
	}
	return true
}
