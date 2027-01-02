package transpile_test

import (
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// The function for each export reaches what it names, where two exports have
// one name in Go and where something else in the output has it.
func TestExportsWithOneGoNameReachWhatTheyName(t *testing.T) {
	const wat = `(module
  (func (export "f") (result i32) (i32.const 1))
  (func (export "F") (result i32) (i32.const 2))
  (func (export "_f") (result i32) (i32.const 3))
  (func (export "f_2") (result i32) (i32.const 4))
  (global (export "__f") i32 (i32.const 5))
  (func (export "new") (result i32) (i32.const 6))
  (func (export "fn0") (result i32) (i32.const 7))
  (func (export "m") (result i32) (i32.const 8))
  (func (export "memory") (result i32) (i32.const 9))
  (memory 1))`
	calls := map[string]string{
		"one package":      "m.F(), m.F_2(), m.F_3(), m.F_2_2(), m.F_4(), m.New(), m.Fn0(), m.M_2(), m.Memory_2()",
		"several packages": "pkg.F(m), pkg.F_2(m), pkg.F_3(m), pkg.F_2_2(m), pkg.F_4(m), pkg.New_2(m), pkg.Fn0_2(m), pkg.M(m), pkg.Memory_2(m)",
	}
	for _, l := range layouts {
		t.Run(l.name, func(t *testing.T) {
			t.Parallel()
			opts := transpile.Options{EntryExports: []string{"f", "F", "_f", "f_2", "__f", "new", "fn0", "m", "memory"}}
			dir := buildMem64Bin(t, testfixture.WasmOf(t, wat), `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	m := pkg.New()
	fmt.Println(`+calls[l.name]+`)
}
`, codegen.WithMultiPackageThreshold(opts, l.packageBytes))
			if got, want := runMem64(t, dir), "1 2 3 4 5 6 7 8 9"; got != want {
				t.Errorf("got %s, want %s", got, want)
			}
		})
	}
}
