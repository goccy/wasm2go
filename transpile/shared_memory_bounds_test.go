package transpile_test

import (
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
)

// TestSharedHeapMemoryGrows: a shared memory that the host hands in grows as far
// as it is long, wherever it starts. CI runs this test with GOARCH=386, too,
// where the memory is used as it is.
func TestSharedHeapMemoryGrows(t *testing.T) {
	t.Parallel()
	for _, address := range []string{"i32", "i64"} {
		t.Run(address, func(t *testing.T) {
			wat := strings.ReplaceAll(`(module
  (memory ADDR 1 3 shared)
  (func (export "load") (param ADDR) (result i32) (i32.load8_u (local.get 0)))
  (func (export "grow") (param ADDR) (result ADDR) (memory.grow (local.get 0))))`, "ADDR", address)
			requireOfEachLayout(t, testfixture.WasmOf(t, wat), `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	memory := make([]byte, 2*65536+16)[16:]
	memory[65535] = 7
	m := pkg.NewWithMemory(memory, 65536)
	fmt.Println(pkg.Load(m, 65535), pkg.Grow(m, 1), pkg.Load(m, 2*65536-1), pkg.Grow(m, 1))
}
`, "7 1 0 -1")
		})
	}
}

// TestSharedMemoryBounds: an access past the size of a shared memory traps as one
// of any other memory does, also where the memory may still grow to, and reads
// zeros once the memory has grown there.
func TestSharedMemoryBounds(t *testing.T) {
	t.Parallel()
	for _, address := range []string{"i32", "i64"} {
		t.Run(address, func(t *testing.T) {
			wat := strings.ReplaceAll(`(module
  (memory ADDR 1 3 shared)
  (func (export "load") (param ADDR) (result i64) (i64.load (local.get 0)))
  (func (export "store") (param ADDR i64) (i64.store (local.get 0) (local.get 1)))
  (func (export "atomicLoad") (param ADDR) (result i64) (i64.atomic.load (local.get 0)))
  (func (export "atomicAdd") (param ADDR i64) (result i64) (i64.atomic.rmw.add (local.get 0) (local.get 1)))
  (func (export "vector") (param ADDR) (result i64)
    (i64x2.extract_lane 1 (v128.not (v128.load (local.get 0)))))
  (func (export "grow") (param ADDR) (result ADDR) (memory.grow (local.get 0))))`, "ADDR", address)
			requireOfEachLayout(t, testfixture.WasmOf(t, wat), strings.ReplaceAll(`package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	m := pkg.New()
	// try reads and writes what ends at end, and at next.
	try := func(what string, end, next int) {
		fmt.Print(what)
		for _, f := range []func(i int) int64{
			func(i int) int64 { return pkg.Load(m, ADDR(i-8)) },
			func(i int) int64 { pkg.Store(m, ADDR(i-8), 0); return 0 },
			func(i int) int64 { return pkg.AtomicLoad(m, ADDR(i-8)) },
			func(i int) int64 { return pkg.AtomicAdd(m, ADDR(i-8), 0) },
			func(i int) int64 { return ^pkg.Vector(m, ADDR(i-16)) },
		} {
			fmt.Print(" ", result(f, end), " ", result(f, next))
		}
		fmt.Println()
	}
	try("one page:", 65536, 65536+8)
	try("as far as it may grow:", 65536, 3*65536)
	fmt.Println("grow", pkg.Grow(m, 1), pkg.Grow(m, 2))
	try("two pages:", 2*65536, 2*65536+8)
	fmt.Println("grow", pkg.Grow(m, 1), pkg.Grow(m, 1))
	try("three pages:", 3*65536, 3*65536+8)
}

func result(f func(int) int64, i int) (s string) {
	defer func() {
		if r := recover(); r != nil {
			s = "trap"
		}
	}()
	return fmt.Sprint(f(i))
}
`, "ADDR", strings.Replace(address, "i", "int", 1)), "one page: 0 trap 0 trap 0 trap 0 trap 0 trap\n"+
				"as far as it may grow: 0 trap 0 trap 0 trap 0 trap 0 trap\n"+
				"grow 1 -1\n"+
				"two pages: 0 trap 0 trap 0 trap 0 trap 0 trap\n"+
				"grow 2 -1\n"+
				"three pages: 0 trap 0 trap 0 trap 0 trap 0 trap")
		})
	}
}
