package transpile_test

import (
	"fmt"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
)

// Each memory.size gives the size at its place in the program, wherever its
// value is used.
func TestMemorySizeAroundAGrowth(t *testing.T) {
	t.Parallel()
	const wat = `(module
  (memory %[1]s 1 100)
  (func $grow (param i32) (if (local.get 0) (then (drop (memory.grow (%[2]s.const 1))))))
  (func $pair (param %[2]s %[2]s) (result %[2]s)
    (%[2]s.add (%[2]s.mul (local.get 0) (%[2]s.const 100)) (local.get 1)))
  (func (export "around") (result %[2]s) (local $before %[2]s)
    (local.set $before (memory.size))
    (drop (memory.grow (%[2]s.const 1)))
    (call $pair (local.get $before) (memory.size)))
  (func (export "before") (result %[2]s) (local $before %[2]s)
    (local.set $before (memory.size))
    (drop (memory.grow (%[2]s.const 1)))
    (local.get $before))
  (func (export "call") (result %[2]s)
    (memory.size)
    (call $grow (i32.const 1))
    (memory.size)
    (call $pair))
  (func (export "branch") (param i32) (result %[2]s) (local $before %[2]s)
    (local.set $before (memory.size))
    (if (local.get 0) (then (drop (memory.grow (%[2]s.const 1)))))
    (local.get $before))
  ;; the sum of the sizes before three growths
  (func (export "loop") (result %[2]s) (local $n i32) (local $sum %[2]s)
    (loop $l
      (local.set $sum (%[2]s.add (local.get $sum) (memory.size)))
      (drop (memory.grow (%[2]s.const 1)))
      (br_if $l (i32.lt_u (local.tee $n (i32.add (local.get $n) (i32.const 1))) (i32.const 3))))
    (local.get $sum))
  ;; the size before a growth, as the number of iterations of a loop
  (func (export "count") (result %[2]s) (local $n %[2]s) (local $before %[2]s)
    (local.set $before (memory.size))
    (drop (memory.grow (%[2]s.const 1)))
    (loop $l
      (local.set $n (%[2]s.add (local.get $n) (%[2]s.add (%[2]s.const 1) (%[2]s.load (%[2]s.const 0)))))
      (br_if $l (%[2]s.lt_u (local.get $n) (local.get $before))))
    (local.get $n))
  ;; whether the size before a growth is that of the parameter
  (func (export "compare") (param $size %[2]s) (result i32) (local $same i32)
    (local.set $same (%[2]s.eq (memory.size) (local.get $size)))
    (call $grow (i32.const 1))
    (if (result i32) (local.get $same) (then (i32.const 1)) (else (i32.const 0))))
  ;; the same, with two uses of the comparison
  (func (export "compareTwice") (param $size %[2]s) (result i32) (local $same i32)
    (local.set $same (%[2]s.eq (memory.size) (local.get $size)))
    (call $grow (i32.const 1))
    (if (local.get $same) (then (call $grow (i32.const 0))))
    (local.get $same))
  ;; the size before a growth on one of two ways, 0 on the other
  (func (export "way") (param i32) (result %[2]s) (local $before %[2]s) (local $out %[2]s)
    (local.set $before (memory.size))
    (if (local.get 0) (then
      (drop (memory.grow (%[2]s.const 1)))
      (local.set $out (local.get $before))))
    (local.get $out))
  (func (export "size") (result %[2]s) (memory.size)))`
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	m := pkg.New()
	fmt.Println(pkg.Around(m), pkg.Before(m), pkg.Call(m), pkg.Branch(m, 1), pkg.Branch(m, 0), pkg.Loop(m), pkg.Size(m))
	fmt.Println(pkg.Count(m), pkg.Compare(m, 9), pkg.Compare(m, 9), pkg.CompareTwice(m, 11), pkg.CompareTwice(m, 11), pkg.Way(m, 1), pkg.Way(m, 0), pkg.Size(m))
}
`
	for _, c := range []struct{ name, memory, address string }{
		{"wasm32", "", "i32"},
		{"memory64", "i64", "i64"},
	} {
		t.Run(c.name, func(t *testing.T) {
			requireOfEachLayout(t, testfixture.WasmOf(t, fmt.Sprintf(wat, c.memory, c.address)), src, "102 2 304 4 5 18 8\n8 1 0 1 0 13 0 14")
		})
	}
}
