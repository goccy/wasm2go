package transpile_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// unalignedAtomics is a module with atomic accesses at the address it is given,
// of the type and in the memory of its arguments.
const unalignedAtomics = `(module (memory %[2]s 1)
  (func (export "load") (param $a %[1]s)
    (drop (i32.atomic.load offset=4 (local.get $a))))
  (func (export "offset") (param $a %[1]s)
    (drop (i32.atomic.load offset=2 (local.get $a))))
  (func (export "store") (param $a %[1]s)
    (i64.atomic.store (local.get $a) (i64.const 7)))
  (func (export "add") (param $a %[1]s)
    (drop (i64.atomic.rmw.add (local.get $a) (i64.const 7))))
  (func (export "lane") (param $a %[1]s)
    (drop (i32.atomic.rmw16.add_u (local.get $a) (i32.const 7))))
  (func (export "byte") (param $a %[1]s)
    (drop (i32.atomic.rmw8.add_u (local.get $a) (i32.const 7))))
  (func (export "constant") (param $a %[1]s)
    (drop (i32.atomic.load (%[1]s.const 6))))
  (func (export "aligned") (param $a %[1]s)
    (drop (i32.atomic.load offset=2 (%[1]s.const 6))))
  (func (export "again") (param $a %[1]s)
    (drop (i32.atomic.load (local.get $a)))
    (if (i32.load (%[1]s.const 0))
      (then (i32.atomic.store offset=4 (local.get $a) (i32.const 7))))
    (drop (i32.atomic.rmw.cmpxchg (local.get $a) (i32.const 7) (i32.const 8))))
  (func (export "further") (param $a %[1]s)
    (drop (i32.atomic.load (local.get $a)))
    (drop (i32.atomic.load offset=2 (local.get $a))))
  (func (export "wider") (param $a %[1]s)
    (drop (i32.atomic.load (local.get $a)))
    (drop (i64.atomic.load (local.get $a))))
  (func (export "branch") (param $a %[1]s)
    (if (%[1]s.lt_u (local.get $a) (%[1]s.const 12))
      (then (i32.atomic.store (local.get $a) (i32.const 7))))
    (drop (i32.atomic.load (local.get $a)))))`

// TestUnalignedAtomicsTrap calls each function with the addresses 8 to 15: an
// access traps where its address is not a multiple of its width.
func TestUnalignedAtomicsTrap(t *testing.T) {
	t.Parallel()
	const src = `package main

import (
	"fmt"
	"m64test/pkg"
	"m64test/pkg/base"
)

func traps(m *base.Module, f func(*base.Module, address), a address) (s string) {
	defer func() {
		if err, _ := recover().(error); err != nil && err.Error() == "wasm: unaligned atomic access" {
			s = "T"
		} else if err != nil {
			s = err.Error()
		}
	}()
	f(m, a)
	return "."
}

func main() {
	m := pkg.New()
	for _, f := range []func(*base.Module, address){
		pkg.Load, pkg.Offset, pkg.Store, pkg.Add, pkg.Lane, pkg.Byte, pkg.Constant, pkg.Aligned, pkg.Again, pkg.Further,
		pkg.Wider, pkg.Branch,
	} {
		for a := range address(8) {
			fmt.Print(traps(m, f, 8+a))
		}
		fmt.Println()
	}
}
`
	const want = `.TTT.TTT
TT.TTT.T
.TTTTTTT
.TTTTTTT
.T.T.T.T
........
TTTTTTTT
........
.TTT.TTT
TTTTTTTT
.TTTTTTT
.TTT.TTT`
	for _, address := range []struct{ typ, memory, goType string }{{"i32", "", "int32"}, {"i64", "i64", "int64"}} {
		t.Run(address.typ, func(t *testing.T) {
			bin := testfixture.WasmOf(t, fmt.Sprintf(unalignedAtomics, address.typ, address.memory))
			requireOfEachLayout(t, bin, src+"\ntype address = "+address.goType+"\n", want)
		})
	}
}

// TestAlignmentIsTestedOnce counts the tests in the output: there is none for an
// address that is known to be aligned, or that has been tested on every path.
func TestAlignmentIsTestedOnce(t *testing.T) {
	m, err := transpile.Parse(bytes.NewReader(testfixture.WasmOf(t, fmt.Sprintf(unalignedAtomics, "i32", ""))))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	res, err := transpile.Translate(&out, m, transpile.Options{Package: "pkg", PureOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range res.Files {
		out.Write(data)
	}
	// Two in further, in wider and in branch, none in byte and in aligned, one in
	// each other.
	if got := strings.Count(out.String(), "\tpanic(unalignedAtomic{})\n"); got != 13 {
		t.Errorf("%d tests, not 13:\n%s", got, &out)
	}
}
