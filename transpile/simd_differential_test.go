package transpile_test

// Differential testing for the SIMD fusion machinery. wasm2go serves
// many products, and the fusion passes rewrite generated Go across all
// of them — so beyond llama's byte-equality gate, this test pins four
// independently produced executions of the same module against each
// other:
//
//	translation with fusion  x  translation without fusion
//	    x
//	gcasm splices, at each CPU level  x  pure Go bodies (PureOnly)
//
// The pure bodies execute the synthetic fused helpers' ordinary Go
// bodies, making it an oracle that shares no code with the splice
// synthesizers; the fusion-off translation shares no code with the
// fusion passes at all. Any divergence between the configurations is a
// bug in one of them.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

func TestGcasmSimdDifferential(t *testing.T) {
	t.Parallel()
	bin := testfixture.Wasm(t, "cg_simd.wasm")

	const mainSrc = `package main

import (
	"fmt"
	"math"

	"prog/pkg"
)

func main() {
	m := pkg.New()
	fmt.Println(m.Intarith(-123456, 789), m.Widen(-32768, 32767), m.Memv(0), m.Shuf(0x55), m.Cmpmask(-5, 3))
	fmt.Printf("%#x\n", uint64(m.Minmaxnan(math.Float64frombits(0x7ff8000000000000), math.Float32frombits(0x7fc00000))))
}
`

	// Values verified against the wazero reference in the codegen
	// fixture test; every configuration must reproduce them. The last
	// one is 4 * 0x7ff8000000000000 + 4 * 0x7fc000007fc00000.
	const want = "1646524174 2147451134 437725748 176 131342\n0xfee00001ff000000"

	// Two backends over the same fixed expectations: the gcasm asm
	// bundle (with fused splices) and the pure ABIInternal reference.
	for _, pure := range []bool{false, true} {
		name := "gcasm"
		if pure {
			name = "pure"
		}
		t.Run(name, func(t *testing.T) {
			dir, _ := writeProgram(t, bin, transpile.Options{PureOnly: pure}, false, mainSrc)
			if !pure {
				// The files that detect the CPU's features are those of
				// the assembly, for every system.
				for _, file := range []string{
					"cpufeat_amd64.go", "cpufeat_amd64.s", "cpufeat_amd64.h",
					"cpufeat_arm64_darwin.go", "cpufeat_arm64_linux.go", "cpufeat_arm64_other.go",
				} {
					if _, err := os.Stat(filepath.Join(dir, "pkg", file)); err != nil {
						t.Error(err)
					}
				}
			}
			for level, out := range goRunAtCPULevels(t, dir) {
				if got := strings.TrimSpace(out); got != want {
					t.Errorf("%s: got %q, want %q", level, got, want)
				}
			}
		})
	}
}
