package transpile_test

import (
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
)

// TestThreadsWait releases the memory of an instance whose threads still write to
// it when the call that starts them returns, one of them started by another one.
func TestThreadsWait(t *testing.T) {
	bin := testfixture.WasmOf(t, `(module
  (import "wasi" "thread-spawn" (func $spawn (param i32) (result i32)))
  (memory (export "memory") 1 1 shared)
  (func $start (export "start") (param $at i32) (drop (call $spawn (local.get $at))))
  ;; counts at an address, and then starts the thread of the address after 8
  (func (export "wasi_thread_start") (param $tid i32) (param $at i32) (local $n i32)
    (loop $l
      (i32.store (local.get $at) (local.tee $n (i32.add (local.get $n) (i32.const 1))))
      (br_if $l (i32.lt_u (local.get $n) (i32.const 5000000))))
    (if (i32.eq (local.get $at) (i32.const 8)) (then (call $start (i32.const 12)))))
  (func (export "count") (param $at i32) (result i32) (i32.load (local.get $at))))`)
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

func main() {
	m := pkg.New()
	base.ThreadsWait(m) // for none
	for at := range int32(3) {
		pkg.Start(m, 4*at)
	}
	base.ThreadsWait(m)
	fmt.Println(pkg.Count(m, 0), pkg.Count(m, 4), pkg.Count(m, 8), pkg.Count(m, 12))
	pkg.ReleaseMemory(m)
}
`
	forEachLayout(t, bin, src, func(t *testing.T, dir string) {
		if got, want := runMem64(t, dir), "5000000 5000000 5000000 5000000"; got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	})
}
