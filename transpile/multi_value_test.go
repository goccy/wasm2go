package transpile_test

import (
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// Blocks with parameters and several results, and calls with several
// results, give what a WebAssembly engine gives, in the single- and the
// multi-package output, pure and asm alike.
func TestMultiValue(t *testing.T) {
	t.Parallel()
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

type env struct{}

func (env) Minmax(m *base.Module, a, b float64) (float64, float64) { return min(a, b), max(a, b) }

func main() {
	m := pkg.New(env{})
	fmt.Println(pkg.Block(m, 0, 10, 3), pkg.Block(m, 1, 10, 3))
	fmt.Println(pkg.Loop(m, 0), pkg.Loop(m, 1), pkg.Loop(m, 6))
	fmt.Println(pkg.If(m, 0, 5), pkg.If(m, 1, 5), pkg.If(m, 2, 5))
	fmt.Println(pkg.Table(m, 0), pkg.Table(m, 1), pkg.Table(m, 2), pkg.Table(m, -1))
	fmt.Println(pkg.Divmod(m, 17, 5))
	fmt.Println(pkg.Divmod(m, 17, 0))
	fmt.Println(pkg.Gcd(m, 240, 46))
	fmt.Println(pkg.Gcds(m, 12, 12))
	fmt.Println(pkg.Indirect(m, 0, 17, 5), pkg.Indirect(m, 1, 17, 5))
	fmt.Println(pkg.Host(m, 8, 2))
	fmt.Println(pkg.All(m, 3))
	fmt.Println(pkg.Last(m, 48))
	fmt.Println(pkg.Try(m, 4), pkg.Try(m, 10))
}
`
	const want = `7 -7
999 -999 999
-2 11 12
985 1990 990 990
3 2
-1 17
2 -9 47
40
2 3
0.25
18
3
112 90`
	requireOfEachLayout(t, testfixture.Wasm(t, "multi_value"), src, want)
}

// requireOfEachLayout requires the output want of the program src with the
// module bin, translated to Go and to assembly, into one package and into
// several. src calls the functions of the module as those of several packages.
// If there are entryExports, only these exports have functions.
func requireOfEachLayout(t *testing.T, bin []byte, src, want string, entryExports ...string) {
	t.Helper()
	// The exports are methods of the module in the single-package output.
	single := strings.NewReplacer("\t\"m64test/pkg/base\"\n", "", "base.Module", "pkg.Module",
		"pkg.New", "pkg.New", "pkg.InstallDataSegments(", "pkg.InstallDataSegments(", "pkg.InitialMemoryBytes", "pkg.InitialMemoryBytes",
		"pkg.", "(*pkg.Module).").Replace(src)
	for _, c := range []struct {
		name         string
		src          string
		packageBytes int
		opts         transpile.Options
	}{
		{name: "single/pure", src: single, packageBytes: 1 << 30, opts: transpile.Options{PureOnly: true}},
		{name: "single/asm", src: single, packageBytes: 1 << 30},
		{name: "single/outline", src: single, packageBytes: 1 << 30, opts: transpile.Options{OutlineMinValues: 1}},
		// A size of 1 calls most functions from another package.
		{name: "multi/pure", src: src, packageBytes: 1, opts: transpile.Options{PureOnly: true}},
		{name: "multi/asm", src: src, packageBytes: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.opts.EntryExports = entryExports
			dir := buildMem64Bin(t, bin, c.src, codegen.WithMultiPackageThreshold(c.opts, c.packageBytes))
			if got := runMem64(t, dir); got != want {
				t.Fatalf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}
