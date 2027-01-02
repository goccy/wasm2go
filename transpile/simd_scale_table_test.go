package transpile_test

import (
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// TestSimdScaleReadsTheTable runs simd_scale_table.wat with the
// translator's own assembly and, with a step budget, with the fused region
// that the compiler's listing gets: both read the scale table's entries,
// whatever they are. Twenty blocks, block k with u16 index k+1,
// table[k+1] = k+1, q = (1,2,3,4) and f32(s) = 2: lane j is
// 2*(j+1)*(1+2+...+20) = 420*(j+1). Then the scale multiplies a value that is
// an argument of the region: with three coefficients lane j is
// (j+1)*(2*2+2+1) = 7*(j+1).
func TestSimdScaleReadsTheTable(t *testing.T) {
	t.Parallel()
	requireFusedRegion(t, "simd_scale_table.wasm")
	bin := testfixture.Wasm(t, "simd_scale_table.wasm")
	const mainSrc = `package main

import (
	"fmt"

	"prog/pkg"
)

func main() {
	m := pkg.New()
	const p, q, s, out = 0x100, 0x1000, 0x2000, 0x3000
	for k := range int32(20) {
		m.Settable(k+1, float32(k+1))
		m.Set16(p+2*k, k+1)
		for j := range int32(4) {
			m.Setf(q+16*k+4*j, float32(j+1))
		}
	}
	m.Setf(s, 2)
	m.Dot(p, q, 20, out, s)
	m.Horner(q, 3, out+16, s)
	for k := range 8 {
		fmt.Println(m.Getf(out + int32(4*k)))
	}
}
`
	for name, opts := range map[string]transpile.Options{
		"default": {},
		"steps":   {StepBudget: true},
		"pure":    {PureOnly: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir, _ := writeProgram(t, bin, opts, false, mainSrc)
			for level, out := range goRunAtCPULevels(t, dir) {
				if want := "420\n840\n1260\n1680\n7\n14\n21\n28\n"; out != want {
					t.Errorf("%s: lanes %q, want %q", level, out, want)
				}
			}
		})
	}
}
