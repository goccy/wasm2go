package transpile_test

import (
	"math/bits"
	"testing"
)

// A vector loop traps if and only if an access of one of its iterations does,
// also if its pointer wraps, and if it runs so often that the distance the
// pointer goes wraps.
func TestRangeOfVectorLoops(t *testing.T) {
	if bits.UintSize == 32 {
		t.Skip("a memory of almost 4 GiB is more than a 32-bit CPU has room for")
	}
	t.Parallel()
	for _, tc := range []struct{ fixture, calls string }{
		{"cg_vector_loop_range.wasm", `
	const end = -1 << 17
	for i := range int32(1 << 7) {
		$CALL{Poke}(4*i, i*0x01010101+1)
		$CALL{Poke}(end-1<<9+4*i, i*0x01010101+2)
	}
	for _, p := range []int32{0, 1, end - 96, end - 64, end - 48, end - 32, end - 31, end - 16, end, -1, -4, -16, -17, -32, -33, -48, -64} {
		for _, n := range []int32{1, 2, 3, 5} {
			result(func() int32 { return $CALL{Ahead}(p, n) })
			result(func() int32 { return $CALL{AheadStore}(p, 0x8000, n) })
			result(func() int32 { return $CALL{Group}(p, 0x8000, n) })
			result(func() int32 { return $CALL{Gap}(p, n) })
		}
	}
	// 2^32 iterations, of which the memory has room for one.
	result(func() int32 { return $CALL{Ahead}(end - 96, 0) })
`},
		{"cg_mem64_vector_loop_range.wasm", `
	for i := range int64(1 << 14) {
		$CALL{Poke}(4*i, int32(i)*0x01010101+1)
	}
	result(func() int32 { return $CALL{Still}(0, 65520, 65521) })
	result(func() int32 { return $CALL{Still}(0, 65520, 65522) })
	for _, p := range []int64{0, 1, 65472, 65488, 65504, 65520, 65521, 65532, 65533, 65536, -1, -4, -8, -15, -16, -17, -31, -32, -33, -48, -64, -1 << 63} {
		result(func() int32 { return $CALL{Down}(p, 0) })
		result(func() int32 { return $CALL{Down}(p, 1) })
		result(func() int32 { return $CALL{Down}(p, 3) })
		result(func() int32 { return $CALL{Rows}(0, p, 1) })
		result(func() int32 { return $CALL{Rows}(64, p, 3) })
		for _, n := range []int32{-1 << 31, -1, 0, 1, 2, 3, 100} {
			result(func() int32 { return $CALL{Floor}(p, n) })
			result(func() int32 { return $CALL{FloorWide}(p, int64(n)) })
			result(func() int32 { return $CALL{Zero}(p, n) })
			result(func() int32 { return $CALL{ZeroWide}(p, int64(n)) })
			result(func() int32 { return $CALL{Ahead}(p, n) })
			result(func() int32 { return $CALL{Head}(p, 0x8000, n) })
			result(func() int32 { return $CALL{Still}(0, p, n) })
		}
		result(func() int32 { return $CALL{FloorWide}(p, -1<<63) })
		// The pointer would go up by a multiple of 2^64.
		result(func() int32 { return $CALL{FloorWide}(p, 1<<59+2) })
		result(func() int32 { return $CALL{ZeroWide}(p, 1<<60+1) })
	}
`},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			requireVectorLoopOutput(t, tc.fixture, tc.calls)
		})
	}
}
