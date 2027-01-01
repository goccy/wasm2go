package transpile_test

import (
	"os"
	"testing"
)

// tryTableModule returns testdata/<name>.wasm. Not every wat2wasm in use knows
// try_table, so it is checked in. It is what
//
//	wat2wasm --enable-exceptions --enable-tail-call <name>.wat
//
// makes.
func tryTableModule(t *testing.T, name string) []byte {
	t.Helper()
	bin, err := os.ReadFile("../testdata/" + name + ".wasm")
	if err != nil {
		t.Fatal(err)
	}
	return bin
}

// The clauses of a try_table take the exceptions of its body, with the
// operands and with a reference that throw_ref raises again.
func TestTryTable(t *testing.T) {
	t.Parallel()
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

func trapOf(f func()) (trap any) {
	defer func() { trap = recover() }()
	f()
	return nil
}

func main() {
	m := pkg.New()
	for _, a := range [][2]int32{{0, 0}, {0, 5}, {1, 0}, {1, 5}, {2, 5}, {3, 0}} {
		fmt.Print(pkg.Which(m, a[0], a[1]), " ")
	}
	fmt.Println(pkg.Operands(m, 7))
	for _, f := range []struct {
		name string
		f    func(*base.Module, int32) int32
	}{
		{"again", pkg.Again}, {"past", pkg.Past}, {"first", pkg.First}, {"returns", pkg.Returns},
		{"tryLabel", pkg.TryLabel}, {"params", pkg.Params}, {"loopParam", pkg.LoopParam}, {"loop", pkg.Loop},
		{"keep", pkg.Keep}, {"picked", pkg.Picked}, {"null", pkg.Null}, {"tail", pkg.Tail},
		{"quiet", pkg.Quiet}, {"stores", pkg.Stores}, {"second", pkg.Second},
	} {
		fmt.Println(f.name, f.f(m, 0), f.f(m, 1), f.f(m, 4))
	}
	fmt.Println(pkg.RaiseKept(m), pkg.RaiseKept(m))
	fmt.Println(trapOf(func() { pkg.RaiseNull(m) }))
	fmt.Println(trapOf(func() { pkg.Uncaught(m, 1) }))
	fmt.Println(pkg.Past(m, 3))
}
`
	const want = `0 1005 0 2 0 3 4.29496730325e+09
again -1 1 4
past 7 1 4
first 5 6 6
returns -7 1 4
tryLabel 8 1 4
params 52 1 4
loopParam 0 101 110
loop 1 1 4
keep 0 1 1
picked 12 11 11
null 1 0 0
tail 3 41 44
quiet 1 2 5
stores 0 1 4
second 1 2 5
4 4
wasm: null exception reference
wasm: uncaught exception
3`
	requireOfEachLayout(t, tryTableModule(t, "eh_try_table"), src, want)
}

// Without a tag there is no exception, so throw_ref can only trap.
func TestTryTableWithoutTag(t *testing.T) {
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

func main() {
	var m *base.Module = pkg.New()
	defer func() { fmt.Println(recover()) }()
	fmt.Println(pkg.F(m, 0))
	fmt.Println(pkg.F(m, 1))
}
`
	requireOfEachLayout(t, tryTableModule(t, "eh_try_table_no_tag"), src, "5\nwasm: null exception reference")
}
