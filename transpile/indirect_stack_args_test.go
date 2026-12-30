package transpile_test

import (
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// Arguments that do not fit in registers get to a function that is called
// through a table or an import, with direct calls next to it.
func TestStackArgumentsOfIndirectCalls(t *testing.T) {
	t.Parallel()
	bin := testfixture.Wasm(t, "cg_indirect_stack_args.wasm")
	const main = `package main

import (
	"fmt"

	"prog/pkg"
)

type host struct{}

func (host) Take(_ *pkg.Module, a0, a1, a2, a3, a4, a5, a6, a7, a8, a9, a10, a11, a12, a13, a14, a15, a16, a17, a18 int32, a19 int64) int32 {
	fmt.Println(a0, a1, a2, a3, a4, a5, a6, a7, a8, a9, a10, a11, a12, a13, a14, a15, a16, a17, a18, a19)
	return a16
}

func main() {
	fmt.Println(pkg.New(host{}).Run(1))
}
`
	const want = `614321 614441416 2 3 4 5 6 7 8 9 10 11 12 13 14 15 1 17 614321 19
6.150558985e+08
`
	for _, pure := range []bool{false, true} {
		dir, _ := writeProgram(t, bin, transpile.Options{PureOnly: pure}, false, main)
		for level, got := range goRunAtCPULevels(t, dir) {
			if got != want {
				t.Errorf("pure %v, %s: got\n%s\nwant\n%s", pure, level, got, want)
			}
		}
	}
}
