package transpile_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
)

// A function with so many parameters that assembly cannot call its Go body: the
// wrapper of the Go compiler for such a call has them in its frame, which the
// linker limits. Functions of other packages call it too.
func TestManyParameters(t *testing.T) {
	t.Parallel()
	const n = 100
	params, args := strings.Repeat("i64 ", n), strings.Repeat("(local.get 0)", n)
	sum := "(local.get 0)"
	for i := 1; i < n; i++ {
		sum = fmt.Sprintf("(i64.add %s (i64.mul (local.get %d) (i64.const %d)))", sum, i, i+1)
	}
	bin := testfixture.WasmOf(t, fmt.Sprintf(`(module
  (type $many (func (param %[1]s) (result i64)))
  (import "env" "host" (func $host (type $many)))
  (memory 1)
  (table funcref (elem $many))
  (func $many (type $many) %[3]s)
  (func $calls (export "calls") (param i64) (result i64) (call $many %[2]s))
  (func (export "again") (param i64) (result i64) (i64.add (call $calls (local.get 0)) (i64.const 1)))
  (func (export "indirect") (param i64) (result i64) (call_indirect (type $many) %[2]s (i32.const 0)))
  (func (export "import") (param i64) (result i64) (call $host %[2]s))
  (func (export "vector") (param i64) (result i64)
    (i64x2.extract_lane 1 (i64x2.add (i64x2.splat (call $many %[2]s)) (v128.load (i32.const 0))))))`,
		params, args, sum))
	requireOfEachLayout(t, bin, `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

type env struct{}

func (env) Host(_ *base.Module, `+strings.TrimSuffix(strings.Repeat("_, ", n-1), ", ")+` int64, last int64) int64 { return last }

func main() {
	m := pkg.New(env{})
	fmt.Println(pkg.Calls(m, 1), pkg.Again(m, 1), pkg.Indirect(m, 2), pkg.Vector(m, 3), pkg.Import(m, 4))
}
`, "5050 5051 10100 15150 4")
}
