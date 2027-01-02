package transpile_test

import (
	"os"
	"os/exec"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// Constants that no uintptr or no int of a 32-bit host holds: the sum of a
// constant address and an offset past 4 GiB, the place of a data segment past
// 2 GiB, and the size and the index of a table. The output builds for such a
// host.
func TestLargeConstantsBuildFor32BitHosts(t *testing.T) {
	t.Parallel()
	bin := testfixture.WasmOf(t, `(module
  (memory 32769)
  (table $t i64 1 funcref)
  (type $void (func))
  (func (export "get") (result i32) (ref.is_null (table.get $t (i64.const 2147483648))))
  (func (export "set") (table.set $t (i64.const 4294967296) (ref.null func)))
  (func (export "call") (call_indirect $t (type $void) (i64.const 2147483648)))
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
	for _, f := range []func(){func() { pkg.Get(m) }, func() { pkg.Set(m) }, func() { pkg.Call(m) }} {
		func() {
			defer func() { fmt.Println(recover() != nil) }()
			f()
		}()
	}
}
`
	const trap = "\nwasm: memory access out of bounds"
	forEachLayout(t, bin, src, func(t *testing.T, dir string) {
		if got, want := runMem64(t, dir), "42"+trap+trap+trap+"\ntrue\ntrue\ntrue"; got != want {
			t.Errorf("got:\n%s\nwant:\n%s", got, want)
		}
		buildFor386(t, dir)
	})
	// No test has the memory for such a table.
	t.Run("size of a table", func(t *testing.T) {
		buildFor386(t, buildMem64Bin(t, testfixture.WasmOf(t, `(module (table 2147483648 funcref) (func (export "f") (drop (table.get (i32.const 0)))))`),
			"package main\n\nimport \"m64test/pkg\"\n\nfunc main() { pkg.New() }\n", transpile.Options{}))
	})
}

func buildFor386(t *testing.T, dir string) {
	t.Helper()
	cmd := exec.Command("go", "build", "-o", os.DevNull, ".")
	cmd.Dir, cmd.Env = dir, append(os.Environ(), "GOOS=linux", "GOARCH=386", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("build for linux/386: %v\n%s", err, out)
	}
}
