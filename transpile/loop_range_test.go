package transpile_test

import (
	"bytes"
	"io"
	"math/bits"
	"runtime"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// A fused loop traps if and only if an access of one of its iterations does,
// also if its pointer wraps, and if it runs so often that the distance the
// pointer goes wraps.
func TestRangeOfFusedLoops(t *testing.T) {
	if bits.UintSize == 32 {
		t.Skip("a memory of almost 4 GiB is more than a 32-bit CPU has room for")
	}
	t.Parallel()
	for _, tc := range []struct {
		fixture string
		loops   int
		calls   string
	}{
		{"cg_loop_range.wasm", 4, `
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
		{"cg_mem64_loop_range.wasm", 8, `
	for i := range int64(1 << 14) {
		$CALL{Poke}(4*i, int32(i)*0x01010101+1)
	}
	result(func() int32 { return $CALL{Still}(0, 65520, 65521) })
	result(func() int32 { return $CALL{Still}(0, 65520, 65522) })
	for _, p := range []int64{0, 1, 65472, 65488, 65504, 65520, 65521, 65532, 65533, 65536, -1, -4, -8, -15, -16, -17, -31, -32, -33, -48, -64, -1 << 63} {
		result(func() int32 { return $CALL{Down}(p, 0) })
		result(func() int32 { return $CALL{Down}(p, 1) })
		result(func() int32 { return $CALL{Down}(p, 3) })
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
			requireFusedLoopOutput(t, tc.fixture, tc.loops, tc.calls)
		})
	}
}

// requireFusedLoopOutput makes the calls on the fixture with its loops fused,
// unrolled and not, requires the output of the pure Go bodies, and that the
// assembly fuses as many loops as given.
func requireFusedLoopOutput(t *testing.T, fixture string, loops int, calls string) {
	t.Helper()
	bin, main := testfixture.Wasm(t, fixture), resultMain(calls)
	want := pureOutput(t, bin, transpile.Options{}, main)
	for _, unroll := range []int{0, 4} {
		dir, asm := writeProgram(t, bin, transpile.Options{FuseLoops: true, FuseLoopUnroll: unroll}, false, main)
		requireOutput(t, dir, want)
		if n := fusedLoops(asm); n != loops {
			t.Errorf("unrolled %d times: %d loops are fused, not %d", unroll, n, loops)
		}
	}
}

// A loop whose addresses may go a little past 2^32 and stay in memory, for
// which only a module that starts with 65535 pages or more has room, is not
// fused as whole: its range tests take such an address for one past the end.
func TestFusedLoopOfFullMemory(t *testing.T) {
	t.Parallel()
	m, err := transpile.Parse(bytes.NewReader(testfixture.Wasm(t, "cg_loop_range.wasm")))
	if err != nil {
		t.Fatal(err)
	}
	for pages, loops := range map[uint64]int{65534: 4, 65535: 0, 65536: 0} {
		m.Memories[0].Limits.Min, m.Memories[0].Limits.Max = pages, pages
		res, err := transpile.Translate(io.Discard, m, transpile.Options{Package: "pkg", OutputImportPath: "prog/pkg", FuseLoops: true})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, files := range []map[string][]byte{res.Files, res.Sidecars, res.AuxFiles} {
			for name, text := range files {
				if strings.Contains(name, runtime.GOARCH) {
					asm, _ := testfixture.ExpandAsmMacros(string(text))
					n += len(fusedLoopLabel.FindAllString(asm, -1))
				}
			}
		}
		if n != loops {
			t.Errorf("%d loops are fused with a memory of %d pages, not %d", n, pages, loops)
		}
	}
}
