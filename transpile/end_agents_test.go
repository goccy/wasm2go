package transpile_test

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// endAgentsMain starts two threads of the guest's, one after the other. Each
// calls the host and then waits, and the host ends the instance. Its function
// returns to the first thread, and panics in the second one once the instance
// has ended.
const endAgentsMain = `package main

import (
	"fmt"
	"runtime"

	"m64test/pkg"
	"m64test/pkg/base"
)

type host struct {
	called, ended chan bool
	panics        any
}

func (h host) Call(*base.Module) {
	h.called <- true
	if h.panics != nil {
		<-h.ended
		panic(h.panics)
	}
}

func main() {
	for _, panics := range []any{nil, "a bug"} {
		h := host{make(chan bool), make(chan bool), panics}
		m := pkg.New(h)
		pkg.Start(m)
		<-h.called
		base.EndAgents(m, "host stop")
		close(h.ended)
		for runtime.NumGoroutine() > 1 {
			runtime.Gosched()
		}
		fmt.Println("the thread has ended")
	}
}
`

// EndAgents ends the threads that the guest started quietly, whatever value it
// is given. A trap of such a thread still ends the process.
func TestEndAgentsEndsTheThreadsOfTheGuest(t *testing.T) {
	bin := testfixture.WasmOf(t, `(module
  (import "wasi" "thread-spawn" (func $spawn (param i32) (result i32)))
  (import "env" "call" (func $call))
  (memory (export "memory") 1 1 shared)
  (func (export "wasi_thread_start") (param i32 i32)
    (call $call)
    (drop (memory.atomic.wait32 (i32.const 128) (i32.const 0) (i64.const -1))))
  (func (export "start") (drop (call $spawn (i32.const 0)))))`)
	const want = `the thread has ended
wasm2go: wasi thread 1 trapped:
   a bug
`
	for _, l := range layouts {
		t.Run(l.name, func(t *testing.T) {
			src := endAgentsMain
			if l.module == "pkg" { // the exports are methods
				src = strings.NewReplacer("\t\"m64test/pkg/base\"\n", "", "base.", "pkg.", "pkg.Start", "(*pkg.Module).Start").Replace(src)
			}
			t.Parallel()
			cmd := exec.Command("go", "run", ".")
			cmd.Dir = buildMem64Bin(t, bin, src, codegen.WithMultiPackageThreshold(transpile.Options{}, l.packageBytes))
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.HasPrefix(string(out), want) {
				t.Errorf("%v\n%s", err, out)
			}
		})
	}
}
