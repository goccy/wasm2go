package transpile_test

import (
	"math/bits"
	"regexp"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// Constant offsets and addresses of 2^31 and more reach the memory they name
// or trap, in vector code as in scalar code of either assembly path.
func TestFarOffsets(t *testing.T) {
	const want = `1082130432 false
1082130432 false
1090519040 false
0 true
7 false
0 true`
	runOOBPrograms(t, "cg_far_offset.wasm", farOffsetMain, []int{0, 1, 2, 3, 4, 5}, false, want)
	t.Run("direct", func(t *testing.T) {
		runOOBPrograms(t, "cg_far_offset.wasm", farOffsetMain, []int{4, 5}, true, want)
	})
}

const farOffsetMain = `package main

import (
	"errors"
	"fmt"

	$IMPORTS
)
` + oobTrapFunc + `
func main() {
	m := pkg.New()
	for _, f := range []func(*$MOD, int32, int32) (int64, error){pkg.Inv_1_0, pkg.Inv_1_1, pkg.Inv_1_2, pkg.Inv_1_3, pkg.Inv_1_4, pkg.Inv_1_5} {
		v, err := f(m, 0, 0)
		fmt.Println(v, isOOBTrap(err))
	}
}
`

// A fused loop reads what the same loop in Go reads, at addresses past 2^31
// too.
func TestFarAddressesInFusedLoops(t *testing.T) {
	if bits.UintSize == 32 {
		t.Skip("a memory of 2 GiB is more than a 32-bit CPU has room for")
	}
	for _, tc := range []struct{ fixture, calls string }{
		{"cg_far_loops.wasm", `
	for i := range int32(8) {
		$CALL{Poke}(1<<31-16+16*i, i+1)
	}
	for _, p := range []int32{1<<31 - 32, 1<<31 - 16, -1 << 31, -16} {
		result(func() int32 { return $CALL{Sum}(p, 1) })
		result(func() int32 { return $CALL{Sum}(p, 3) })
		result(func() int32 { return $CALL{Store}(p, 0, 1) })
		result(func() int32 { return $CALL{Store}(p, 0, 3) })
	}
`},
		{"cg_mem64_far_loops.wasm", `
	for i := range int64(8) {
		$CALL{Poke}(0x110+16*i, int32(i)+1)
		$CALL{Poke}(0x800000f8+16*i, int32(i)+3)
	}
	for _, n := range []int32{1, 4, 8, 1 << 20} {
		result(func() int32 { return $CALL{Floor}(0x100, n) })
		result(func() int32 { return $CALL{Head}(0x100, n) })
	}
`},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			single, multi := requireSameAsPure(t, testfixture.Wasm(t, tc.fixture), transpile.Options{FuseLoops: true}, `package main

import (
	"fmt"

	"prog/pkg"
)

// result prints the result of f, or its trap.
func result(f func() int32) {
	defer printTrap()
	fmt.Println(f())
}

func printTrap() {
	if r := recover(); r != nil {
		fmt.Println(r)
	}
}

func main() {
	m := pkg.New()`+tc.calls+`}
`)
			loop := regexp.MustCompile(`gcasmfxl[0-9]+:`)
			for _, asm := range []map[string]string{single, multi} {
				for _, arch := range []string{"amd64", "arm64"} {
					fused := 0
					for name, text := range asm {
						if strings.Contains(name, arch) {
							fused += len(loop.FindAllString(text, -1))
						}
					}
					if fused != 2 {
						t.Errorf("%d of the 2 loops are fused on %s", fused, arch)
					}
				}
			}
		})
	}
}
