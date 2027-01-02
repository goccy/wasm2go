package transpile_test

import (
	"os"
	"os/exec"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
)

// Constants that no uintptr or no int of a 32-bit host holds: the sum of a
// constant address and an offset past 4 GiB, and the place of a data segment
// past 2 GiB. The output builds for such a host.
func TestLargeConstantsBuildFor32BitHosts(t *testing.T) {
	t.Parallel()
	bin := testfixture.WasmOf(t, `(module
  (memory 32769)
  (data (i32.const 2147483648) "\2a")
  (func (export "data") (result i32) (i32.load (i32.const 2147483648)))
  (func (export "load") (result i32) (i32.load offset=16777216 (i32.const -8)))
  (func (export "store") (i64.store offset=4294967295 (i32.const -1) (i64.const 1)))
  (func (export "vector") (result i32) (i32x4.extract_lane 0 (v128.load offset=16777216 (i32.const -8)))))`)
	const src = `package main

import (
	"fmt"

	"m64test/pkg"
)

func try(f func()) {
	defer func() { fmt.Println(recover()) }()
	f()
}

func main() {
	m := pkg.New()
	fmt.Println(pkg.Data(m))
	try(func() { pkg.Load(m) })
	try(func() { pkg.Store(m) })
	try(func() { pkg.Vector(m) })
}
`
	const trap = "\nwasm: memory access out of bounds"
	forEachLayout(t, bin, src, func(t *testing.T, dir string) {
		if got, want := runMem64(t, dir), "42"+trap+trap+trap; got != want {
			t.Errorf("got:\n%s\nwant:\n%s", got, want)
		}
		cmd := exec.Command("go", "build", "-o", os.DevNull, ".")
		cmd.Dir, cmd.Env = dir, append(os.Environ(), "GOOS=linux", "GOARCH=386", "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("build for linux/386: %v\n%s", err, out)
		}
	})
}
