package transpile_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// In output of several packages, the assembly calls the helpers of package
// base by their own names, or through Go functions that pull them where the
// assembler cannot spell the import path. Either way it gives what the pure Go
// bodies give: for helpers that take numbers, the instance or a v128, for the
// traps of each, and where the stack grows below a helper.
func TestHelpersOfAnotherPackage(t *testing.T) {
	t.Parallel()
	bin := testfixture.WasmOf(t, `(module
  (memory (export "memory") 1 3)
  (data (i32.const 0) "\00\01\02\03\04\05\06\07\08\09\0a\0b\0c\0d\0e\0f\03\02\01\00\ff\06\05\04\0b\0a\09\08\0f\0e\0d\0c")
  (func (export "div") (param i32 i32) (result i32) (i32.div_s (local.get 0) (local.get 1)))
  (func (export "trunc") (param f64) (result i32) (i32.trunc_f64_s (local.get 0)))
  (func (export "grow") (param i32) (result i32) (memory.grow (local.get 0)))
  (func (export "fill") (param i32 i32 i32) (memory.fill (local.get 0) (local.get 1) (local.get 2)))
  (func (export "copy") (param i32 i32 i32) (memory.copy (local.get 0) (local.get 1) (local.get 2)))
  (func (export "load") (param i32) (result i64) (i64.load (local.get 0)))
  (func (export "swizzle") (param i32 i32 i32)
    (v128.store (local.get 0) (i8x16.swizzle (v128.load (local.get 1)) (v128.load (local.get 2)))))
  (func $deep (export "deep") (param i32) (result i32)
    (if (result i32) (local.get 0)
      (then (i32.add (call $deep (i32.sub (local.get 0) (i32.const 1))) (i32.const 1)))
      (else (memory.fill (i32.const 64) (i32.const 7) (i32.const 8)) (i32.load8_u (i32.const 71))))))`)
	const mainSrc = `package main

import (
	"fmt"
	"math"
	"sync"

	"IMPORT"
)

func printTrap() {
	if r := recover(); r != nil {
		fmt.Println("trap:", r)
	}
}

func run(f func() any) {
	defer printTrap()
	fmt.Println(f())
}

func main() {
	m := pkg.New()
	run(func() any { return $CALL{Div}(-7, 2) })
	run(func() any { return $CALL{Div}(1, 0) })
	run(func() any { return $CALL{Div}(math.MinInt32, -1) })
	run(func() any { return $CALL{Trunc}(-7.5) })
	run(func() any { return $CALL{Trunc}(math.NaN()) })
	run(func() any { return $CALL{Grow}(1) })
	run(func() any { return $CALL{Grow}(9) })
	run(func() any { $CALL{Fill}(100, 5, 3); return $CALL{Load}(96) })
	run(func() any { $CALL{Fill}(131070, 5, 3); return "no trap" })
	run(func() any { $CALL{Copy}(104, 1, 7); return $CALL{Load}(104) })
	run(func() any { $CALL{Swizzle}(112, 0, 16); return [2]int64{$CALL{Load}(112), $CALL{Load}(120)} })
	run(func() any { $CALL{Swizzle}(131064, 0, 16); return "no trap" })
	var wg sync.WaitGroup // on a stack of its own
	wg.Go(func() { fmt.Println($CALL{Deep}(20000)) })
	wg.Wait()
}
`
	source := func(path string) string { return strings.Replace(mainSrc, "IMPORT", path, 1) }
	want := pureOutput(t, bin, transpile.Options{}, source("prog/pkg"))
	for path, spelled := range map[string]bool{"prog/pkg": true, "prog/go-pkg": false} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			dir, asm := writeProgram(t, bin, transpile.Options{OutputImportPath: path}, true, source(path))
			helpers := []string{"I32_div_s_by_0_or_neg1", "I32_trunc_f64_s", "MemoryGrow", "MemoryFill", "MemoryCopy"}
			if runtime.GOARCH == "amd64" { // the bodies for a CPU without AVX
				helpers = append(helpers, "Simd_p_")
			}
			for _, name := range helpers {
				if got := strings.Contains(asm[runtime.GOARCH+".s"], "CALL prog∕pkg∕base·"+name); got != spelled {
					t.Errorf("the assembly calls the helper %s by its name: %v, want %v", name, got, spelled)
				}
			}
			files, err := filepath.Glob(filepath.Join(dir, path[len("prog/"):], "p*", "decls*.go"))
			if err != nil || len(files) == 0 {
				t.Fatalf("no declarations: %v", err)
			}
			pulls := 0
			for _, file := range files {
				src, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				pulls += strings.Count(string(src), "//go:linkname gcasmLN")
			}
			if (pulls == 0) != spelled {
				t.Errorf("%d helpers are pulled through a linkname", pulls)
			}
			requireOutput(t, dir, want)
		})
	}
}
