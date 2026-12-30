package transpile_test

import (
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// TestVectorBoundsOfMemory64: a vector access traps if and only if one of its
// bytes is out of memory, also at an address so close to 2^64 that the end of
// the access is at the start of memory.
func TestVectorBoundsOfMemory64(t *testing.T) {
	requireSameAsPure(t, testfixture.Wasm(t, "cg_mem64_simd_bounds.wasm"), transpile.Options{}, `package main

import (
	"fmt"

	"prog/pkg"
)

// out reports whether one of size bytes at p plus off is out of memory.
func out(p int64, off, size uint64) bool {
	return uint64(p) > 1<<16 || off > 1<<16 || uint64(p)+off+size > 1<<16
}

// call prints what f returns. It traps if and only if trap is set.
func call(name string, p int64, trap bool, f func() int32) {
	defer expect(name, p, trap)
	fmt.Println(name, p, f())
}

func expect(name string, p int64, trap bool) {
	if r := recover(); (r != nil) != trap {
		panic(fmt.Sprintf("%s at %d: the trap is %v, want one: %v", name, p, r, trap))
	}
}

func main() {
	m := pkg.New()
	for i := range int64(1 << 14) {
		$CALL{Poke}(4*i, int32(i)*0x01010101+1)
	}
	for _, p := range []int64{
		0, 1, 57328, 57329, 65472, 65488, 65504, 65520, 65521, 65532, 65533, 65536,
		-1, -4, -8, -15, -16, -17, -31, -32, -33, -48, -64, -8192, -8200, -1 << 32, -1<<32 - 8, -1 << 63,
	} {
		call("one", p, out(p, 16, 16),func() int32 { return $CALL{One}(p) })
		call("far", p, true, func() int32 { return $CALL{Far}(p) })
		call("group", p, out(p, 0, 32), func() int32 { return $CALL{Group}(p) })
		back := out(p+48, 0, 16) || out(p, 16, 16)
		call("back", p, back, func() int32 { return $CALL{Back}(p) })
		call("back_fused", p, back, func() int32 { return $CALL{BackFused}(p, 0x8000) })
		call("past", p, out(p+16, 0, 16) || out(p+32, 0, 16), func() int32 { return $CALL{Past}(p, 0x8000) })
		call("page", p, out(p, 8192, 16), func() int32 { return $CALL{Page}(p, 0x8000) })
		call("wide", p, true, func() int32 { return $CALL{Wide}(p, 0x8000) })
		call("splat", p, out(p, 0, 4), func() int32 { return $CALL{Narrow}(p, 0, 0, 0, 0x8000) })
		call("zero64", p, out(p, 0, 8), func() int32 { return $CALL{Narrow}(0, p, 0, 0, 0x8000) })
		call("extend", p, out(p, 0, 8), func() int32 { return $CALL{Narrow}(0, 0, p, 0, 0x8000) })
		call("zero32", p, out(p, 8, 4), func() int32 { return $CALL{Narrow}(0, 0, 0, p, 0x8000) })
		call("lane", p, out(p, 8, 4), func() int32 { return $CALL{Lane}(p, 0x8000) })
		call("store", p, out(p, 16, 16), func() int32 { return $CALL{Store}(p, 0x40) })
	}
}
`)
}
