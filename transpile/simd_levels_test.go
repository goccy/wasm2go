package transpile_test

import (
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// TestGcasmSimdJumpTable runs a function that has both a jump table and
// feature-gated SIMD instructions at every CPU level against the pure Go
// bodies. Each level's body must jump through a table of its own, and none
// may be reached without its test. With a step budget, arm64 has such bodies,
// too.
func TestGcasmSimdJumpTable(t *testing.T) {
	single, multi := requireSameAsPure(t, testfixture.Wasm(t, "cg_simd_jumptable.wasm"), transpile.Options{StepBudget: true}, `package main

import (
	"fmt"

	"prog/pkg"
)

func main() {
	m := pkg.New()
	for op := int32(0); op <= 11; op++ {
		fmt.Println($CALL{Step}(op, 0, 16), $CALL{Step}(op, 16, 0), $CALL{Step}(op, 3, 9))
	}
}
`)
	for layout, asm := range map[string]map[string]string{"single": single, "multi": multi} {
		for _, suffix := range map[string][]string{
			"amd64": {"avx2", "avx", "noavx"},
			"arm64": {"dotprod", "generic"},
		}[runtime.GOARCH] {
			if !regexp.MustCompile(`TEXT ·[Ff]n\d+` + suffix + `\(SB\)`).MatchString(asm[runtime.GOARCH+".s"]) {
				t.Errorf("%s: no %s body", layout, suffix)
			}
			if !regexp.MustCompile(`TEXT ·[Ff]n\d+` + suffix + `_jtpc\(SB\)`).MatchString(asm[runtime.GOARCH+".s"]) {
				t.Errorf("%s: the %s body has no jump table of its own", layout, suffix)
			}
		}
	}
}

// TestGcasmSimdDotOfLocals runs 8-bit dot products whose sources die at the
// product, at every CPU level against the pure Go bodies: the register the
// arm64 body needs for a permutation must not be one of the sources'.
func TestGcasmSimdDotOfLocals(t *testing.T) {
	t.Parallel()
	bin := testfixture.Wasm(t, "cg_simd_dot8_locals.wasm")
	for name, opts := range map[string]transpile.Options{
		"default":      {},
		"unroll+steps": {SIMDUnroll: 4, StepBudget: true},
	} {
		t.Run(name, func(t *testing.T) {
			requireSameAsPure(t, bin, opts, `package main

import (
	"fmt"

	"prog/pkg"
)

func main() {
	m := pkg.New()
	for i := int32(0); i < 512; i++ {
		$CALL{Seed8}(i, (i*73+i*i*5+11)%256)
	}
	for n := int32(1); n < 20; n++ {
		fmt.Println($CALL{Dot1}(n, 200+n, n), $CALL{Dot2}(n, 200+3*n, n))
	}
}
`)
		})
	}
}

// TestGcasmSimdMemory64 runs the SIMD loads and stores of a memory64 module,
// past 4 GiB, at every CPU level against the pure Go bodies.
func TestGcasmSimdMemory64(t *testing.T) {
	t.Parallel()
	bin := testfixture.Wasm(t, "simd_m64_word_gather_high.wasm")
	for name, opts := range map[string]transpile.Options{"table": {}, "converted": {F16Table: true}} {
		t.Run(name, func(t *testing.T) {
			asm, _ := requireSameAsPure(t, bin, opts, `package main

import (
	"fmt"
	"math"

	"prog/pkg"
)

func f16(h uint16) float32 {
	s, e, f := uint32(h>>15)<<31, uint32(h>>10)&0x1f, uint32(h)&0x3ff
	switch e {
	case 0x1f:
		return math.Float32frombits(s | 0x7f800000 | f<<13)
	case 0:
		return float32(math.Copysign(float64(f)/1024/16384, 1-2*float64(h>>15)))
	}
	return math.Float32frombits(s | (e+112)<<23 | f<<13)
}

func main() {
	m := pkg.New()
	$CALL{Settable}(0, 0)
	for i := range 65536 {
		$CALL{Settable}(int64(i), f16(uint16(i)))
	}
	const src, dst = 0x40000, 0x50000
	for _, w := range []uint64{0x3555c20040003c00, 0x0001800003ff7bff, 0xffff000012345678} {
		$CALL{Setword}(src+0x100000008, int64(w))
		for k := range 4 {
			$CALL{Setf}(dst+16+int64(4*k), float32(k+1))
		}
		$CALL{Gather}(src, dst)
		for k := range 4 {
			fmt.Printf("%08x ", math.Float32bits($CALL{Getf}(dst+int64(4*k))))
		}
		fmt.Println()
	}
}
`)
			// Functions left to their Go bodies would give the same results.
			if runtime.GOARCH == "amd64" && !strings.Contains(asm["amd64.s"], "noavx(SB)") {
				t.Error("no assembly bodies for the SIMD functions")
			}
		})
	}
}

// The addresses of a memory64 module are 64-bit arguments of a fused function,
// whatever they consist of, and one without any address has no such arguments.
func TestFusedAddressesMemory64(t *testing.T) {
	t.Parallel()
	const fixture = "cg_simd_m64_addresses.wasm"
	if n := len(translateFused(t, fixture, transpile.Options{StepBudget: true, PureOnly: true}).FusedSimd); n == 0 {
		t.Error("no region of SIMD instructions is fused")
	}
	for name, opts := range map[string]transpile.Options{
		"assembly": {},
		"steps":    {StepBudget: true}, // the assembly is made from the fused functions
		"pure":     {PureOnly: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, _ := writeProgram(t, testfixture.Wasm(t, fixture), opts, false, resultMain(`
	for i, p := range []int64{0x10010, 0x10020, 0x100000010, 0x100000020} {
		$CALL{Set}(p, float32(i+2))
	}
	$CALL{Near}()
	result(func() int32 { return int32($CALL{Get}(1024)) })
	$CALL{Far}()
	result(func() int32 { return int32($CALL{Get}(1036)) })
	$CALL{Offsets}(0x10000)
	result(func() int32 { return int32($CALL{Get}(1028)) })
	result(func() int32 { return int32($CALL{Plain}(2, 3, 1)) })
	result(func() int32 { return int32($CALL{Scaled}(0x10010, 2, 1)) })
`))
			requireOutput(t, dir, "9\n25\n9\n12\n24\n")
		})
	}
}

// TestGcasmSimdUnusedValue: a SIMD value the module never uses, inside a
// fused region, does not keep the generated code from compiling.
func TestGcasmSimdUnusedValue(t *testing.T) {
	requireSameAsPure(t, testfixture.Wasm(t, "cg_simd_unused.wasm"), transpile.Options{}, `package main

import (
	"fmt"

	"prog/pkg"
)

func main() {
	m := pkg.New()
	fmt.Println($CALL{Abs}(0), $CALL{Abs}(3))
}
`)
}
