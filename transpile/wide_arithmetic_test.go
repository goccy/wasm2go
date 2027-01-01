package transpile_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/transpile"
)

// wideArithmeticModule returns a module that exports a function for each of
// i64.add128, i64.sub128, i64.mul_wide_s and i64.mul_wide_u, and one more for
// each that returns only the high half: a function of several results keeps
// its Go body, one of a single result becomes assembly. In subHighOfLow the
// high half of the first operand is the constant 0, which amd64 loads between
// the subtraction of the low halves and the use of its borrow. The module is
// made here, since the wat2wasm of current Linux distributions does not know
// the instructions.
func wideArithmeticModule() []byte {
	section := func(id byte, items ...[]byte) []byte {
		body := slices.Concat([]byte{byte(len(items))}, slices.Concat(items...))
		return slices.Concat([]byte{id, byte(len(body))}, body)
	}
	export := func(name string, idx byte) []byte {
		return slices.Concat([]byte{byte(len(name))}, []byte(name), []byte{0, idx})
	}
	body := func(code ...byte) []byte { // no locals
		return slices.Concat([]byte{byte(len(code) + 2), 0}, code, []byte{0x0b})
	}
	const i64, get, set, drop, zero, wide = 0x7e, 0x20, 0x21, 0x1a, 0x42, 0xfc
	high := func(code ...byte) []byte { // the second result of code
		return body(append(code, set, 0, drop, get, 0)...)
	}
	return slices.Concat(
		[]byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00},
		section(1,
			[]byte{0x60, 4, i64, i64, i64, i64, 2, i64, i64},
			[]byte{0x60, 2, i64, i64, 2, i64, i64},
			[]byte{0x60, 4, i64, i64, i64, i64, 1, i64},
			[]byte{0x60, 2, i64, i64, 1, i64}),
		section(3, []byte{0}, []byte{0}, []byte{1}, []byte{1}, []byte{2}, []byte{2}, []byte{2}, []byte{3}, []byte{3}),
		section(5, []byte{0, 1}),
		section(7, export("add128", 0), export("sub128", 1), export("mulS", 2), export("mulU", 3),
			export("addHigh", 4), export("subHigh", 5), export("subHighOfLow", 6), export("mulSHigh", 7), export("mulUHigh", 8)),
		section(10,
			body(get, 0, get, 1, get, 2, get, 3, wide, 19),
			body(get, 0, get, 1, get, 2, get, 3, wide, 20),
			body(get, 0, get, 1, wide, 21),
			body(get, 0, get, 1, wide, 22),
			high(get, 0, get, 1, get, 2, get, 3, wide, 19),
			high(get, 0, get, 1, get, 2, get, 3, wide, 20),
			high(get, 0, zero, 0, get, 2, get, 3, wide, 20),
			high(get, 0, get, 1, wide, 21),
			high(get, 0, get, 1, wide, 22)),
	)
}

// The instructions give what math/big gives, for numbers whose halves are at
// and around the ends of their ranges.
func TestWideArithmetic(t *testing.T) {
	t.Parallel()
	const src = `package main

import (
	"fmt"
	"math"
	"math/big"

	"m64test/pkg"
	"m64test/pkg/base"
)

var two128 = new(big.Int).Lsh(big.NewInt(1), 128)

// wide returns the number of the two halves, from 0 to 2^128-1.
func wide(lo, hi int64) *big.Int {
	n := new(big.Int).SetUint64(uint64(hi))
	return n.Lsh(n, 64).Or(n, new(big.Int).SetUint64(uint64(lo)))
}

func unsigned(n int64) *big.Int { return new(big.Int).SetUint64(uint64(n)) }

func main() {
	m := pkg.New()
	defer func(m *base.Module) {}(m)
	nums := []int64{0, 1, -1, 2, math.MinInt64, math.MaxInt64, 1 << 32, -1 << 32, 0x123456789abcdef0, -0x123456789abcdef1}
	n, wrong := 0, 0
	// compare compares both halves, and the high one that high gives.
	compare := func(name string, lo, hi, high int64, want *big.Int, args ...int64) {
		n++
		if got := wide(lo, hi); got.Cmp(want.Mod(want, two128)) != 0 || high != hi {
			wrong++
			if wrong < 10 {
				fmt.Printf("%s %x = %x with the high half %x, want %x\n", name, args, got, high, want)
			}
		}
	}
	for _, a := range nums {
		for _, b := range nums {
			lo, hi := pkg.MulS(m, a, b)
			compare("mulS", lo, hi, pkg.MulSHigh(m, a, b), new(big.Int).Mul(big.NewInt(a), big.NewInt(b)), a, b)
			lo, hi = pkg.MulU(m, a, b)
			compare("mulU", lo, hi, pkg.MulUHigh(m, a, b), new(big.Int).Mul(unsigned(a), unsigned(b)), a, b)
			for _, c := range nums {
				for _, d := range nums {
					lo, hi := pkg.Add128(m, a, b, c, d)
					compare("add128", lo, hi, pkg.AddHigh(m, a, b, c, d), new(big.Int).Add(wide(a, b), wide(c, d)), a, b, c, d)
					lo, hi = pkg.Sub128(m, a, b, c, d)
					compare("sub128", lo, hi, pkg.SubHigh(m, a, b, c, d), new(big.Int).Sub(wide(a, b), wide(c, d)), a, b, c, d)
					lo, hi = pkg.Sub128(m, a, 0, c, d)
					compare("sub128", lo, hi, pkg.SubHighOfLow(m, a, b, c, d), new(big.Int).Sub(unsigned(a), wide(c, d)), a, 0, c, d)
				}
			}
		}
	}
	fmt.Println(n, wrong)
}
`
	// The exports are methods of the module in the single-package output.
	single := strings.NewReplacer("\t\"m64test/pkg/base\"\n", "", "base.Module", "pkg.Module", "pkg.New(", "pkg.New(", "pkg.", "(*pkg.Module).").Replace(src)
	for _, c := range []struct {
		name         string
		src          string
		packageBytes int
		opts         transpile.Options
	}{
		{name: "single/pure", src: single, packageBytes: 1 << 30, opts: transpile.Options{PureOnly: true}},
		{name: "single/asm", src: single, packageBytes: 1 << 30},
		{name: "multi/asm", src: src, packageBytes: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := buildMem64Bin(t, wideArithmeticModule(), c.src, codegen.WithMultiPackageThreshold(c.opts, c.packageBytes))
			if got, want := strings.TrimSpace(runMem64(t, dir)), "30200 0"; got != want {
				t.Errorf("got\n%s\nwant %s", got, want)
			}
		})
	}
}
