package transpile_test

import (
	"fmt"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// A memory whose declared maximum is 0 does not grow, unlike one that
// declares none.
func TestMemoryGrowsToItsMaximum(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ limits, address, want string }{
		{"0 0", "i32", "0 -1 0"},
		{"i64 0", "i64", "0 0 1"},
	} {
		t.Run(c.limits, func(t *testing.T) {
			t.Parallel()
			bin := testfixture.WasmOf(t, fmt.Sprintf(`(module (memory %s)
  (func (export "grow") (param %[2]s) (result %[2]s) (memory.grow (local.get 0))))`, c.limits, c.address))
			dir := buildMem64Bin(t, bin, `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	m := pkg.New()
	fmt.Println(m.Grow(0), m.Grow(1), m.Grow(0))
}
`, transpile.Options{PureOnly: true})
			if got := runMem64(t, dir); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}
