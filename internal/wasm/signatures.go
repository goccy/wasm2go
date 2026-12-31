package wasm

// signature is what an instruction without a rule of its own takes and gives.
type signature struct {
	params  []ValType
	results []ValType
	mem     bool   // it takes a memarg, and an address below params
	align   uint32 // the greatest alignment that the memarg may have, as a power of 2
	lanes   byte   // the lane immediate that it takes is below lanes, unless 0
}

// The signatures of the instructions, by opcode, and by the opcode after the
// prefix 0xfd and 0xfe. The other opcodes have none, or a rule of their own in
// bodyValidator.
var (
	plainSignatures  [256]*signature
	simdSignatures   [256]*signature
	atomicSignatures [256]*signature
)

func init() {
	type types = []ValType
	const i, l, f, d, v = ValI32, ValI64, ValF32, ValF64, ValV128
	set := func(sigs *[256]*signature, sig signature, ops ...byte) {
		for _, op := range ops {
			sigs[op] = &sig
		}
	}
	setRange := func(sigs *[256]*signature, first, last byte, sig signature) {
		for op := int(first); op <= int(last); op++ {
			sigs[op] = &sig
		}
	}

	plain := &plainSignatures
	for _, a := range []struct {
		t     ValType
		align uint32
		ops   []byte
	}{
		{i, 0, []byte{OpI32Load8S, OpI32Load8U}},
		{i, 1, []byte{OpI32Load16S, OpI32Load16U}},
		{i, 2, []byte{OpI32Load}},
		{l, 0, []byte{OpI64Load8S, OpI64Load8U}},
		{l, 1, []byte{OpI64Load16S, OpI64Load16U}},
		{l, 2, []byte{OpI64Load32S, OpI64Load32U}},
		{l, 3, []byte{OpI64Load}},
		{f, 2, []byte{OpF32Load}},
		{d, 3, []byte{OpF64Load}},
	} {
		set(plain, signature{results: types{a.t}, mem: true, align: a.align}, a.ops...)
	}
	for _, a := range []struct {
		t     ValType
		align uint32
		op    byte
	}{
		{i, 0, OpI32Store8}, {i, 1, OpI32Store16}, {i, 2, OpI32Store},
		{l, 0, OpI64Store8}, {l, 1, OpI64Store16}, {l, 2, OpI64Store32}, {l, 3, OpI64Store},
		{f, 2, OpF32Store}, {d, 3, OpF64Store},
	} {
		set(plain, signature{params: types{a.t}, mem: true, align: a.align}, a.op)
	}
	for _, n := range []struct {
		t                                                         ValType
		firstUnary, lastUnary, firstBinary, lastBinary, firstTest byte // of its values
		firstCompare, lastCompare                                 byte
	}{
		{i, OpI32Clz, OpI32Popcnt, OpI32Add, OpI32Rotr, OpI32Eqz, OpI32Eq, OpI32GeU},
		{l, OpI64Clz, OpI64Popcnt, OpI64Add, OpI64Rotr, OpI64Eqz, OpI64Eq, OpI64GeU},
		{f, OpF32Abs, OpF32Sqrt, OpF32Add, OpF32Copysign, 0, OpF32Eq, OpF32Ge},
		{d, OpF64Abs, OpF64Sqrt, OpF64Add, OpF64Copysign, 0, OpF64Eq, OpF64Ge},
	} {
		setRange(plain, n.firstUnary, n.lastUnary, signature{params: types{n.t}, results: types{n.t}})
		setRange(plain, n.firstBinary, n.lastBinary, signature{params: types{n.t, n.t}, results: types{n.t}})
		setRange(plain, n.firstCompare, n.lastCompare, signature{params: types{n.t, n.t}, results: types{i}})
		if n.firstTest != 0 {
			set(plain, signature{params: types{n.t}, results: types{i}}, n.firstTest)
		}
	}
	for _, c := range []struct {
		from, to ValType
		ops      []byte
	}{
		{l, i, []byte{OpI32WrapI64}},
		{f, i, []byte{OpI32TruncF32S, OpI32TruncF32U, OpI32ReinterpretF32}},
		{d, i, []byte{OpI32TruncF64S, OpI32TruncF64U}},
		{i, i, []byte{OpI32Extend8S, OpI32Extend16S}},
		{i, l, []byte{OpI64ExtendI32S, OpI64ExtendI32U}},
		{f, l, []byte{OpI64TruncF32S, OpI64TruncF32U}},
		{d, l, []byte{OpI64TruncF64S, OpI64TruncF64U, OpI64ReinterpretF64}},
		{l, l, []byte{OpI64Extend8S, OpI64Extend16S, OpI64Extend32S}},
		{i, f, []byte{OpF32ConvertI32S, OpF32ConvertI32U, OpF32ReinterpretI32}},
		{l, f, []byte{OpF32ConvertI64S, OpF32ConvertI64U}},
		{d, f, []byte{OpF32DemoteF64}},
		{i, d, []byte{OpF64ConvertI32S, OpF64ConvertI32U}},
		{l, d, []byte{OpF64ConvertI64S, OpF64ConvertI64U, OpF64ReinterpretI64}},
		{f, d, []byte{OpF64PromoteF32}},
	} {
		set(plain, signature{params: types{c.from}, results: types{c.to}}, c.ops...)
	}

	simd := &simdSignatures
	// Most take one or two vectors: the others replace these.
	setRange(simd, 0x23, 0xff, signature{params: types{v, v}, results: types{v}})
	for _, op := range []byte{0x9a, 0xa2, 0xa5, 0xa6, 0xaf, 0xb0, 0xb2, 0xb3, 0xb4, 0xbb, 0xc2, 0xc5, 0xc6, 0xcf, 0xd0, 0xd2, 0xd3, 0xd4, 0xe2, 0xee} {
		simd[op] = nil // no instruction
	}
	set(simd, signature{params: types{v}, results: types{v}},
		0x4d,       // v128.not
		0x5e, 0x5f, // f32x4.demote_f64x2_zero, f64x2.promote_low_f32x4
		0x60, 0x61, 0x62, 0x80, 0x81, 0xa0, 0xa1, 0xc0, 0xc1, // abs and neg of integers, i8x16.popcnt
		0x67, 0x68, 0x69, 0x6a, 0x74, 0x75, 0x7a, 0x94, // ceil, floor, trunc and nearest
		0x7c, 0x7d, 0x7e, 0x7f, // extadd_pairwise
		0x87, 0x88, 0x89, 0x8a, 0xa7, 0xa8, 0xa9, 0xaa, 0xc7, 0xc8, 0xc9, 0xca, // extend
		0xe0, 0xe1, 0xe3, 0xec, 0xed, 0xef, // abs, neg and sqrt of floats
		0xf8, 0xf9, 0xfa, 0xfb, 0xfc, 0xfd, 0xfe, 0xff) // trunc_sat and convert
	set(simd, signature{params: types{v, v, v}, results: types{v}}, 0x52)                                                                // v128.bitselect
	set(simd, signature{params: types{v}, results: types{i}}, 0x53, 0x63, 0x64, 0x83, 0x84, 0xa3, 0xa4, 0xc3, 0xc4)                      // any_true, all_true, bitmask
	set(simd, signature{params: types{v, i}, results: types{v}}, 0x6b, 0x6c, 0x6d, 0x8b, 0x8c, 0x8d, 0xab, 0xac, 0xad, 0xcb, 0xcc, 0xcd) // shifts
	set(simd, signature{params: types{v, v}, results: types{v}}, 0x0e)                                                                   // i8x16.swizzle
	set(simd, signature{results: types{v}, mem: true, align: 4}, 0x00)                                                                   // v128.load
	set(simd, signature{params: types{v}, mem: true, align: 4}, 0x0b)                                                                    // v128.store
	setRange(simd, 0x01, 0x06, signature{results: types{v}, mem: true, align: 3})                                                        // v128.load8x8_s, …
	for n := range byte(4) {
		set(simd, signature{results: types{v}, mem: true, align: uint32(n)}, 0x07+n)                                   // v128.load8_splat, …
		set(simd, signature{params: types{v}, results: types{v}, mem: true, align: uint32(n), lanes: 16 >> n}, 0x54+n) // v128.load8_lane, …
		set(simd, signature{params: types{v}, mem: true, align: uint32(n), lanes: 16 >> n}, 0x58+n)                    // v128.store8_lane, …
	}
	set(simd, signature{results: types{v}, mem: true, align: 2}, 0x5c) // v128.load32_zero
	set(simd, signature{results: types{v}, mem: true, align: 3}, 0x5d) // v128.load64_zero
	for _, s := range []struct {
		t                     ValType
		lanes, splat, replace byte
		extract               []byte
	}{
		{i, 16, 0x0f, 0x17, []byte{0x15, 0x16}},
		{i, 8, 0x10, 0x1a, []byte{0x18, 0x19}},
		{i, 4, 0x11, 0x1c, []byte{0x1b}},
		{l, 2, 0x12, 0x1e, []byte{0x1d}},
		{f, 4, 0x13, 0x20, []byte{0x1f}},
		{d, 2, 0x14, 0x22, []byte{0x21}},
	} {
		set(simd, signature{params: types{s.t}, results: types{v}}, s.splat)
		set(simd, signature{params: types{v, s.t}, results: types{v}, lanes: s.lanes}, s.replace)
		set(simd, signature{params: types{v}, results: types{s.t}, lanes: s.lanes}, s.extract...)
	}

	atomic := &atomicSignatures
	set(atomic, signature{params: types{i}, results: types{i}, mem: true, align: 2}, 0x00)    // memory.atomic.notify
	set(atomic, signature{params: types{i, l}, results: types{i}, mem: true, align: 2}, 0x01) // memory.atomic.wait32
	set(atomic, signature{params: types{l, l}, results: types{i}, mem: true, align: 3}, 0x02) // memory.atomic.wait64
	for n, a := range []struct {
		t     ValType
		align uint32
	}{{i, 2}, {l, 3}, {i, 0}, {i, 1}, {l, 0}, {l, 1}, {l, 2}} {
		n := byte(n)
		set(atomic, signature{results: types{a.t}, mem: true, align: a.align}, 0x10+n)                                                             // load
		set(atomic, signature{params: types{a.t}, mem: true, align: a.align}, 0x17+n)                                                              // store
		set(atomic, signature{params: types{a.t}, results: types{a.t}, mem: true, align: a.align}, 0x1e+n, 0x25+n, 0x2c+n, 0x33+n, 0x3a+n, 0x41+n) // rmw
		set(atomic, signature{params: types{a.t, a.t}, results: types{a.t}, mem: true, align: a.align}, 0x48+n)                                    // rmw.cmpxchg
	}
}
