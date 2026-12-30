package transpile_test

import (
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// TestUnrolledLoopValues: a loop whose body is copied leaves the values of the
// last iteration, and its variables take each other's values, as in the loop
// that is not copied.
func TestUnrolledLoopValues(t *testing.T) {
	t.Parallel()
	bin := testfixture.Wasm(t, "cg_loop_values.wasm")
	outputs := func(opts transpile.Options) map[string]string {
		dir, _ := writeProgram(t, bin, opts, false, `package main

import (
	"fmt"

	"prog/pkg"
)

func main() {
	m := pkg.New()
	m.Fill()
	for f := range int32(6) {
		for n := int32(1); n < 10; n++ {
			fmt.Println(f, n, m.Run(f, 256, 8192, 40, 3, n))
		}
	}
}
`)
		return goRunAtCPULevels(t, dir)
	}
	want := outputs(transpile.Options{PureOnly: true})["host"]
	for name, opts := range map[string]transpile.Options{
		"asm":  {SIMDUnroll: 4},
		"pure": {SIMDUnroll: 4, PureOnly: true},
	} {
		for level, got := range outputs(opts) {
			if got != want {
				t.Errorf("%s, %s: got\n%s\nwithout copies of the loop bodies\n%s", name, level, got, want)
			}
		}
	}
}
