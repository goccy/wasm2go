package transpile_test

import (
	"testing"

	"github.com/goccy/wasm2go/transpile"
)

// TestSharedMem64AboveHostInt translates a shared memory64 whose declared
// maximum, 64 GiB, is more than an int holds on a 32-bit host. A shared
// memory is sized from its maximum when its constructor runs, so that
// constructor compares and assigns the maximum: it must compile on every
// host (CI runs this test with GOARCH=386 too), and with the instance limit
// the memory is the size asked for.
func TestSharedMem64AboveHostInt(t *testing.T) {
	t.Parallel()
	const want = `memory 131072
load8 7`
	for _, backend := range []string{"pure", "asm"} {
		t.Run(backend, func(t *testing.T) {
			src := `package main

import (
	"fmt"

	"m64test/pkg"
)

func main() {
	m := pkg.NewWithWASIReserve(pkg.NewWASI(pkg.WASIConfig{}), 2*65536)
	fmt.Println("memory", len(m.Memory()))
	m.Store8(100, 7)
	fmt.Println("load8", m.Load8(100))
}
`
			opts := transpile.Options{PureOnly: backend == "pure", Memory64InstanceLimit: true}
			dir := buildMem64Main(t, "cg_shared_mem64_large_max.wasm", src, opts)
			if got := runMem64(t, dir); got != want {
				t.Fatalf("results =\n%s\nwant\n%s", got, want)
			}
		})
	}
}
