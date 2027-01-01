package transpile_test

import (
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// Vectors get to a function and back as they are, whether it is called
// directly, through a table, as an import or by the host.
func TestVectorParametersAndResults(t *testing.T) {
	t.Parallel()
	bin := testfixture.Wasm(t, "cg_v128_calls.wasm")
	const main = `package main

import (
	"fmt"

	"prog/pkg"
)

type host struct{}

func (host) Take(_ *pkg.Module, a int32, v [2]uint64, b int64) { fmt.Println("take", a, v, b) }

func (host) Give(_ *pkg.Module, v [2]uint64, n int32) [2]uint64 {
	fmt.Println("give", v, n)
	return [2]uint64{v[1] + uint64(n), v[0]}
}

func main() {
	m := pkg.New(host{})
	fmt.Println($CALL{Swap}([2]uint64{1, 2}, 3))
	fmt.Println($CALL{Vectors}(16))
	for i := range int32(2) {
		fmt.Println($CALL{Table}(16, i, 0), $CALL{Table}(16, i, 1))
	}
	fmt.Println($CALL{Lane}(2), $CALL{Lane}(3))
}
`
	const want = `[12884901893 12884901892]
take 1 [8589934593 17179869187] 2
take 3 [0 0] 4
give [8589934593 17179869187] 8
4610031187446118260
103079215126 55834574870
give [8589934593 17179869187] 9
give [8589934593 17179869187] 9
25769803789 17179869206
give [8589934593 17179869187] 1
12884901890 8589934593
`
	for _, c := range []struct {
		name  string
		opts  transpile.Options
		multi bool
	}{
		{"Go", transpile.Options{PureOnly: true}, false},
		{"assembly", transpile.Options{}, false},
		{"assembly in several packages", transpile.Options{}, true},
	} {
		src := main
		if c.multi {
			src = strings.NewReplacer("pkg.Module", "base.Module", `"prog/pkg"`, "\"prog/pkg\"\n\t\"prog/pkg/base\"").Replace(main)
		}
		dir, _ := writeProgram(t, bin, c.opts, c.multi, src)
		for level, got := range goRunAtCPULevels(t, dir) {
			if got != want {
				t.Errorf("%s, %s: got\n%s\nwant\n%s", c.name, level, got, want)
			}
		}
	}
}
