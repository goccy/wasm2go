package transpile_test

import (
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
)

// A loop that nothing leaves traps at the store past the end of memory, although
// nothing reads what it stores.
func TestEndlessLoopEndsAtTheTrap(t *testing.T) {
	bin := testfixture.WasmOf(t, `(module
  (memory 1)
  (func (export "fill") (param $p i32)
    (loop $l
      (i32.store8 (local.get $p) (i32.const 7))
      (local.set $p (i32.add (local.get $p) (i32.const 1)))
      (br $l))))`)
	requireOfEachLayout(t, bin, `package main

import (
	"fmt"

	"m64test/pkg"
	"m64test/pkg/base"
)

func main() {
	var _ *base.Module
	defer func() { fmt.Print(recover()) }()
	pkg.Fill(pkg.New(), 65000)
}
`, "wasm: memory access out of bounds")
}

// Go stops all goroutines for a garbage collection, also one in a loop that
// nothing leaves. Assembly has to let it, that of vectors too.
func TestGarbageCollectionDuringAnEndlessLoop(t *testing.T) {
	bin := testfixture.WasmOf(t, `(module
  (import "env" "started" (func $started))
  (memory 1)
  (func (export "spin") (param $vectors i32)
    (call $started)
    (if (local.get $vectors) (then (call $vector)))
    (loop $l (br $l)))
  ;; The sum is one value of the loop, where there were two.
  (func (export "count") (param i32 i32)
    (loop $l
      (local.set 1 (i32.add (local.get 1) (i32.const 1)))
      (i32.store (i32.const 4) (i32.add (local.get 0) (local.get 1)))
      (br $l)))
  (func $vector
    (local $v v128)
    (loop $l
      (local.set $v (i32x4.add (local.get $v) (v128.load (i32.const 0))))
      (v128.store (i32.const 16) (local.get $v))
      (br $l))))`)
	// A program that does not end is ended by the one that starts it: in the
	// program itself everything waits for the collection.
	requireOfEachLayout(t, bin, `package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"time"

	"m64test/pkg"
	"m64test/pkg/base"
)

type env chan bool

func (e env) Started(*base.Module) { e <- true }

func main() {
	if len(os.Args) > 1 {
		started := make(env)
		go pkg.Spin(pkg.New(started), int32(len(os.Args)-2))
		<-started
		runtime.GC()
		fmt.Print("done ")
		return
	}
	for _, args := range [][]string{{"scalar"}, {"with", "vectors"}} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		out, err := exec.CommandContext(ctx, os.Args[0], args...).CombinedOutput()
		cancel()
		fmt.Print(string(out), err, " ")
	}
}
`, "done <nil> done <nil>")
}
