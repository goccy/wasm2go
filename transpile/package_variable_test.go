package transpile_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// A variable of the generated package may come from an instance, in a file whose
// name sorts before the generated ones: the jump tables of the assembly are
// there when the start function and the export run.
func TestPackageVariableFromAnInstance(t *testing.T) {
	t.Parallel()
	bin := testfixture.WasmOf(t, `(module
  (global $started (mut i32) (i32.const 0))
  (func $dispatch (param $x i32) (result i32)
    (block $default
      (block $7 (block $6 (block $5 (block $4 (block $3 (block $2 (block $1 (block $0
        (br_table $0 $1 $2 $3 $4 $5 $6 $7 $default (local.get $x)))
        (return (i32.const 11)))
        (return (i32.const 23)))
        (return (i32.const 37)))
        (return (i32.const 41)))
        (return (i32.const 53)))
        (return (i32.const 67)))
        (return (i32.const 79)))
      (return (i32.const 83)))
    (i32.const 97))
  (func $start (global.set $started (call $dispatch (i32.const 5))))
  (start $start)
  (func (export "run") (param $x i32) (result i32)
    (i32.add (i32.mul (global.get $started) (i32.const 1000)) (call $dispatch (local.get $x)))))`)
	for name, opts := range map[string]transpile.Options{"asm": {}, "pure": {PureOnly: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := buildMem64Bin(t, bin, `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() { fmt.Println(pkg.Value) }
`, opts)
			src := "package pkg\n\nvar Value = New().Run(3)\n"
			if err := os.WriteFile(filepath.Join(dir, "pkg", "a.go"), []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
			if got := runMem64(t, dir); got != "67041" {
				t.Errorf("got %s, want 67041", got)
			}
		})
	}
}
