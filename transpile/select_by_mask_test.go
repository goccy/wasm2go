package transpile_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
)

// TestSelectByMask: a value is chosen or computed by whether a constant that
// another choice gave, often -1 or 0, is zero. The Go compiler fails on arm64
// where it sees such a test.
func TestSelectByMask(t *testing.T) {
	t.Parallel()
	const c, less = "(local.get $c)", "(i32.lt_s (local.get $c) (i32.const 7))"
	mask := func(typ string, a, b int, c string) string {
		return fmt.Sprintf("(select (%s.const %d) (%s.const %d) %s)", typ, a, typ, b, c)
	}
	choose := func(holds bool, a, b int32) int32 {
		if holds {
			return a
		}
		return b
	}
	tests := []struct {
		name, mask string
		want       func(c int32) int32
	}{
		{"mask", mask("i32", -1, 0, c), func(c int32) int32 { return choose(c != 0, -1, 0) }},
		{"inverted", mask("i32", 0, -1, c), func(c int32) int32 { return choose(c != 0, 0, -1) }},
		{"less", mask("i32", -1, 0, less), func(c int32) int32 { return choose(c < 7, -1, 0) }},
		{"lessInverted", mask("i32", 0, -1, less), func(c int32) int32 { return choose(c < 7, 0, -1) }},
		{"ofBlocks", "(if (result i32) " + less + " (then (block (result i32) (i32.const -1))) (else (i32.const 0)))",
			func(c int32) int32 { return choose(c < 7, -1, 0) }},
		{"eqz", "(i32.eqz " + mask("i32", -1, 0, c) + ")", func(c int32) int32 { return choose(c != 0, 0, 1) }},
		{"ne", "(i32.ne (i32.const 0) " + mask("i32", 0, -1, less) + ")", func(c int32) int32 { return choose(c < 7, 0, 1) }},
		{"and", "(i32.and " + mask("i32", -1, 0, c) + " (i32.const -1))", func(c int32) int32 { return choose(c != 0, -1, 0) }},
		{"bit", "(i32.and " + mask("i32", 4, 3, c) + " (i32.const 4))", func(c int32) int32 { return choose(c != 0, 4, 0) }},
		{"same", "(i32.and " + mask("i32", 4, 5, c) + " (i32.const 4))", func(c int32) int32 { return 4 }},
		{"wrapped", "(i32.wrap_i64 " + mask("i64", -1, 0, c) + ")", func(c int32) int32 { return choose(c != 0, -1, 0) }},
		{"wide", "(i64.eqz " + mask("i64", 0, -1, c) + ")", func(c int32) int32 { return choose(c != 0, 1, 0) }},
		{"extended", "(i32.extend8_s (i32.eqz " + mask("i32", -1, 0, less) + "))", func(c int32) int32 { return choose(c < 7, 0, 1) }},
		{"twice", mask("i32", 0, -1, mask("i32", 0, -1, c)), func(c int32) int32 { return choose(c != 0, -1, 0) }},
		{"ofChoice", mask("i32", -1, 0, "(select "+less+" (local.get $x) (local.get $c))"), func(c int32) int32 { return choose(c < 7, -1, 0) }},
		{"afterEmptyIf", "(if (result i32) " + c + " (then (if (local.get $x) (then)) (i32.const -1)) (else (i32.const 0)))",
			func(c int32) int32 { return choose(c != 0, -1, 0) }},
		{"andOfTwo", "(i32.and (if (result i32) " + c + " (then (local.set $n (i32.const -1)) (i32.const -1)) (else (local.set $n (i32.const 0)) (i32.const 0))) (local.get $n))",
			func(c int32) int32 { return choose(c != 0, -1, 0) }},
		{"ofJoinedConstant", "(if (result i32) " + c + " (then (select (i32.const -1) (if (result i32) (local.get $x) (then (i32.const -1)) (else (i32.const -1))) (local.get $y))) (else (i32.const 0)))",
			func(c int32) int32 { return choose(c != 0, -1, 0) }},
		{"ofWrappedConstant", "(select (i32.wrap_i64 (i64.const -1)) (i32.const 0) " + c + ")", func(c int32) int32 { return choose(c != 0, -1, 0) }},
		{"ofTwo", "(i32.add " + mask("i32", -1, 0, c) + " " + mask("i32", 1, -1, c) + ")", func(c int32) int32 { return choose(c != 0, 0, -1) }},
	}
	// Each of them makes one function of each mask.
	uses := []struct {
		name, body string
		want       func(x, y, mask int32) int32
	}{
		{"Select", "(select (local.get $x) (local.get $y) (local.get $m))",
			func(x, y, mask int32) int32 { return choose(mask != 0, x, y) }},
		{"SelectAndValue", "(i32.add (select (local.get $x) (local.get $y) (local.get $m)) (i32.mul (local.get $m) (i32.ne (local.get $m) (i32.const 0))))",
			func(x, y, mask int32) int32 { return choose(mask != 0, x+mask, y) }},
		{"Bits", "(i32.add (i32.and (local.get $x) (local.get $m)) (select (local.get $x) (local.get $y) (i32.and (local.get $y) (local.get $m))))",
			func(x, y, mask int32) int32 { return x&mask + choose(y&mask != 0, x, y) }},
		{"AndOnes", "(if (result i32) (i32.eq (local.get $y) (i32.const -1)) (then (select (local.get $x) (i32.const 5) (i32.and (local.get $y) (local.get $m)))) (else (i32.const 3)))",
			func(x, y, mask int32) int32 { return 3 }},
		{"Value", "(i32.add (i32.mul (i32.eqz (local.get $m)) (local.get $x)) (local.get $m))",
			func(x, y, mask int32) int32 { return choose(mask == 0, x, mask) }},
	}
	var wat, calls, want strings.Builder
	wat.WriteString("(module\n")
	// The translator has the code after a block before the one in it.
	places := []struct{ name, set string }{{"", "(local.set $m %s)"}, {"InBlock", "(block (local.set $m %s))"}}
	for _, tt := range tests {
		for _, use := range uses {
			for _, place := range places {
				name := strings.ToUpper(tt.name[:1]) + tt.name[1:] + use.name + place.name
				fmt.Fprintf(&wat, "(func (export %q) (param $x i32) (param $y i32) (param $c i32) (result i32) (local $m i32) (local $n i32)\n"+
					"  "+place.set+"\n  %s)\n", name, tt.mask, use.body)
				fmt.Fprintf(&calls, "\tfmt.Println(%q", name)
				want.WriteString(name)
				for _, c := range []int32{0, 1, -1, 7} {
					fmt.Fprintf(&calls, ", pkg.%s(m, 10, 20, %d)", name, c)
					fmt.Fprintf(&want, " %d", use.want(10, 20, tt.want(c)))
				}
				calls.WriteString(")\n")
				want.WriteString("\n")
			}
		}
	}
	wat.WriteString(")")
	requireOfEachLayout(t, testfixture.WasmOf(t, wat.String()), `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	m := pkg.New()
`+calls.String()+"}\n", strings.TrimSpace(want.String()))
}
