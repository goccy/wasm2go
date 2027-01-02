package transpile_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
)

// TestNeighboursAtLargeOffsets runs loads and stores of neighbouring values
// at addresses around 1<<24. On arm64, gc makes one instruction of two of
// them, and from 1<<24 on the assembler refuses that instruction for some
// types if it holds the address ("constant is not in pool"). gc knows the
// address where it is a constant, and also where a comparison says what a
// parameter is.
func TestNeighboursAtLargeOffsets(t *testing.T) {
	t.Parallel()
	accesses := []struct {
		load, store, toF64, fromF64 string
		size                        int
	}{
		{"f64.load", "f64.store", "f64.abs", "f64.abs", 8},
		{"f32.load", "f32.store", "f64.promote_f32", "f32.demote_f64", 4},
		{"i32.load", "i32.store", "f64.convert_i32_s", "i32.trunc_f64_s", 4},
		{"i64.load32_s", "i64.store32", "f64.convert_i64_s", "i64.trunc_f64_s", 4},
		{"i64.load", "i64.store", "f64.convert_i64_s", "i64.trunc_f64_s", 8},
	}
	const span = 2*(8+4+4+4+8) + 2*8
	// funcs returns the function put_<name>, which stores two values with
	// every access, one behind the other from offset on, and get_<name>,
	// which reads them all: a digit is the first value or twice the second.
	// The last two are stored in halves of 2 bytes, which gc joins first.
	// They do so only if the parameter is addr.
	funcs := func(typ, name string, addr, offset int) string {
		at := fmt.Sprintf("(%s.const %d)", typ, addr)
		known := "(i32.const 1)"
		if addr != 0 {
			known = fmt.Sprintf("(%s.eq (local.get 0) %s)", typ, at)
			at = "(local.get 0)"
		}
		var stores strings.Builder
		sum := "(f64.const 0)"
		add := func(i int, value string) {
			sum = fmt.Sprintf("(f64.add (f64.mul (f64.const 10) %s) (f64.mul (f64.const %d) %s))", sum, i, value)
		}
		for _, a := range accesses {
			for i := 1; i <= 2; i++ {
				fmt.Fprintf(&stores, "\n      (%s offset=%d %s (%s (local.get %d)))", a.store, offset, at, a.fromF64, i)
				add(i, fmt.Sprintf("(%s (%s offset=%d %s))", a.toF64, a.load, offset, at))
				offset += a.size
			}
		}
		for i := 1; i <= 2; i++ {
			for bit := 0; bit < 64; bit += 16 {
				fmt.Fprintf(&stores, "\n      (i64.store16 offset=%d %s (i64.shr_u (local.get %d) (i64.const %d)))", offset+bit/8, at, i+2, bit)
			}
			add(i, fmt.Sprintf("(f64.load offset=%d %s)", offset, at))
			offset += 8
		}
		return fmt.Sprintf(`
  (func (export "put_%[1]s") (param %[2]s f64 f64) (local i64 i64)
    (local.set 3 (i64.reinterpret_f64 (local.get 1)))
    (local.set 4 (i64.reinterpret_f64 (local.get 2)))
    (if %[3]s (then%[4]s)))
  (func (export "get_%[1]s") (param %[2]s) (result f64)
    (if (result f64) %[3]s (then %[5]s) (else (f64.const 0))))`, name, typ, known, stores.String(), sum)
	}
	for _, tc := range []struct{ name, memory, addr string }{
		{"memory32", "", "i32"},
		{"memory64", "i64", "i64"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := testfixture.WasmOf(t, "(module\n  (memory (export \"memory\") "+tc.memory+" 260)"+
				funcs(tc.addr, "below", 0, 1<<24-span)+
				funcs(tc.addr, "from", 0, 1<<24)+
				funcs(tc.addr, "known", 16000000, 1000000)+
				funcs(tc.addr, "near", 16777000, 4000)+ // no large offset, but a large sum
				funcs(tc.addr, "far", 16900000, 0)+")")
			const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	m := pkg.New()
	pkg.PutBelow(m, 0, 1, 2)
	pkg.PutFrom(m, 0, 3, 4)
	pkg.PutKnown(m, 16000000, 5, 1)
	pkg.PutNear(m, 16777000, 2, 3)
	pkg.PutFar(m, 16900000, 1, 4)
	for _, v := range []float64{pkg.GetBelow(m, 0), pkg.GetFrom(m, 0), pkg.GetKnown(m, 16000000), pkg.GetKnown(m, 0),
		pkg.GetNear(m, 16777000), pkg.GetFar(m, 16900000), pkg.GetFar(m, 1)} {
		fmt.Println(int64(v))
	}
}
`
			requireOfEachLayout(t, bin, src, "141414141414\n383838383838\n525252525252\n0\n262626262626\n181818181818\n0")
		})
	}
}
