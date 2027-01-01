package transpile_test

import (
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
)

// Globals of the type v128 have their initial values, and keep what a loop, a
// callee and a swap put into them.
func TestV128Globals(t *testing.T) {
	t.Parallel()
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

var m *base.Module = pkg.New()

func show() {
	pkg.Store(m, 64)
	var words [8]uint64
	for i := range words {
		words[i] = uint64(pkg.Load(m, int32(64+8*i)))
	}
	fmt.Printf("%x\n", words)
}

func main() {
	show()
	pkg.Advance(m, 5)
	show()
	fmt.Printf("%x\n", uint64(pkg.Across(m)))
	pkg.Swap(m)
	show()
	pkg.Advance(m, 1)
	show()
}
`
	// $step, $sum and $unset, the low lane of each first, $after and $before.
	const want = `[102030405060708 fffffffffffffffe fedcba9876543210 5 0 0 b 7]
[102030405060708 fffffffffffffffe 3e6c9ac8f725538 fffffffffffffffb 0 0 b 7]
50a1b1411f63f66
[102030405060708 fffffffffffffffe 0 0 6ecd2b89e846a50 fffffffffffffff5 b 7]
[102030405060708 fffffffffffffffe 102030405060708 fffffffffffffffe 6ecd2b89e846a50 fffffffffffffff5 b 7]`
	requireOfEachLayout(t, testfixture.Wasm(t, "cg_v128_globals"), src, want)
}
