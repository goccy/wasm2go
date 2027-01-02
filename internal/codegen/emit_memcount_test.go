package codegen_test

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
)

// moduleOf returns the module src, in the text format.
func moduleOf(t *testing.T, src string) *wasm.Module {
	t.Helper()
	mod, err := wasm.Parse(bytes.NewReader(testfixture.WasmOf(t, src)))
	if err != nil {
		t.Fatal(err)
	}
	return mod
}

// functionsOf translates mod with opts and returns the functions of the output by
// their name.
func functionsOf(t *testing.T, mod *wasm.Module, opts codegen.Options) map[string]*ast.FuncDecl {
	t.Helper()
	opts.Package, opts.OutputImportPath = "pkg", "gentest/pkg"
	var buf bytes.Buffer
	res, err := codegen.Translate(&buf, mod, opts)
	if err != nil {
		t.Fatal(err)
	}
	functions := map[string]*ast.FuncDecl{}
	for name, src := range res.Files {
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			if f, ok := d.(*ast.FuncDecl); ok && f.Body != nil {
				functions[f.Name.Name] = f
			}
		}
	}
	return functions
}

// reservationComparisons are a function's comparisons with the reservation's
// limit: of the addresses of all iterations of a loop, and of one address.
type reservationComparisons struct{ ranges, single int }

// reservationComparisonsOf returns those of f.
func reservationComparisonsOf(f *ast.FuncDecl) reservationComparisons {
	n := reservationComparisons{}
	reservation := func(e ast.Expr) bool { id, ok := e.(*ast.Ident); return ok && id.Name == "guardedLinearMemory" }
	ast.Inspect(f.Body, func(node ast.Node) bool {
		switch x := node.(type) {
		case *ast.IfStmt:
			if !reservation(x.Cond) {
				break
			}
			for _, s := range x.Body.List {
				// On the way into a loop, the address is compared with the limit,
				// or for all iterations with a bound that gc does not know.
				switch s.(*ast.IfStmt).Cond.(*ast.BinaryExpr).Y.(type) {
				case *ast.IndexExpr, *ast.BinaryExpr:
					n.ranges++
				default:
					n.single++
				}
			}
		case *ast.BinaryExpr:
			if x.Op == token.LAND && reservation(x.X) {
				n.single++
			}
		}
		return true
	})
	return n
}

// TestMem64ReservationComparisons pins the comparisons of the functions of
// cg_mem64_counted_loops. Those of all iterations need a limit that is known,
// and no step budget, which may run out before the address is out of bounds.
func TestMem64ReservationComparisons(t *testing.T) {
	type perMode [3]reservationComparisons // without options, with a step budget, with limits of the instances
	var functions [3]map[string]*ast.FuncDecl
	for i, opts := range []codegen.Options{{}, {StepBudget: true}, {Memory64InstanceLimit: true}} {
		functions[i] = functionsOf(t, readFixture(t, "cg_mem64_counted_loops.wat"), opts)
	}
	for i, tc := range []struct {
		name string
		want perMode
	}{
		{"sum", perMode{{1, 0}, {0, 1}, {0, 1}}},
		{"sum32", perMode{{1, 0}, {0, 1}, {0, 1}}},
		{"records", perMode{{1, 0}, {0, 1}, {0, 1}}},
		{"records32", perMode{{1, 0}, {0, 1}, {0, 1}}},
		{"pairs", perMode{{2, 0}, {0, 2}, {0, 2}}},
		{"dropped", perMode{{1, 0}, {0, 1}, {0, 1}}},
		{"until", perMode{{0, 1}, {0, 1}, {0, 1}}},
		{"storing", perMode{{0, 2}, {0, 2}, {0, 2}}},
		{"dividing", perMode{{0, 1}, {0, 1}, {0, 1}}},
		{"once", perMode{{0, 1}, {0, 1}, {0, 1}}},
		{"backwards", perMode{{0, 1}, {0, 1}, {0, 1}}},
		{"lowest", perMode{{0, 1}, {0, 1}, {0, 2}}},
		{"far", perMode{{0, 2}, {0, 2}, {0, 2}}},
		{"between", perMode{{0, 3}, {0, 3}, {0, 3}}},
		{"stores", perMode{{0, 2}, {0, 2}, {0, 2}}},
		{"vectors", perMode{{2, 0}, {0, 2}, {0, 2}}},
		{"vector", perMode{{0, 1}, {0, 1}, {0, 2}}},
		{"dropped8", perMode{{1, 0}, {0, 1}, {0, 1}}},
		{"past", perMode{{1, 2}, {0, 3}, {0, 3}}},
		{"droppedFirst", perMode{{0, 2}, {0, 2}, {0, 3}}},
		{"tooMany", perMode{{1, 2}, {0, 3}, {0, 3}}},
		{"tooManyFor", perMode{{1, 2}, {0, 3}, {0, 3}}},
		{"fromLargest", perMode{{1, 2}, {0, 3}, {0, 3}}},
		{"allBytes", perMode{{1, 0}, {0, 1}, {0, 1}}},
	} {
		function := fmt.Sprint("fn", i)
		var got perMode
		for mode := range got {
			got[mode] = reservationComparisonsOf(functions[mode][function])
		}
		if got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// Where the memory has no bytes and never gets any, each address is compared with
// the limit 0. No iteration of a loop has one below it, and a number below the
// limit, which an entry could compare instead, does not exist.
func TestMem64ReservationComparisonsWithoutMemory(t *testing.T) {
	functions := functionsOf(t, moduleOf(t, `(module (memory i64 0 0)
  (func (export "sum") (param $p i64) (param $n i64) (result i64)
    (local $s i64)
    (loop $l
      (local.set $s (i64.add (local.get $s) (i64.load (local.get $p))))
      (local.set $p (i64.add (local.get $p) (i64.const 8)))
      (br_if $l (i64.ne (local.tee $n (i64.sub (local.get $n) (i64.const 1))) (i64.const 0))))
    (local.get $s))
  (func (export "pair") (param $p i64) (result i64)
    (i64.add (i64.load (i64.add (local.get $p) (i64.const 8))) (i64.load (local.get $p)))))`), codegen.Options{})
	for name, want := range map[string]reservationComparisons{"fn0": {0, 1}, "fn1": {0, 2}} {
		if got := reservationComparisonsOf(functions[name]); got != want {
			t.Errorf("%s: %+v, want %+v", name, got, want)
		}
	}
}

// Another thread may grow a shared memory between two reads of its size. An
// address that is computed from it is the one that was compared with the limit
// only if memory.size is read once.
func TestSharedMemorySizeIsReadOnce(t *testing.T) {
	functions := functionsOf(t, moduleOf(t, `(module (memory i64 1 4 shared)
  (func (export "straight") (param $p i64) (result i64)
    (i64.load (i64.add (local.get $p) (i64.shl (memory.size) (i64.const 40)))))
  (func (export "loop") (param $p i64) (result i64)
    (local $s i64) (local $n i64)
    (local.set $n (i64.add (memory.size) (i64.const 3)))
    (loop $l
      (local.set $s (i64.add (local.get $s) (i64.load (local.get $p))))
      (local.set $p (i64.add (local.get $p) (i64.const 8)))
      (br_if $l (i64.ne (local.tee $n (i64.sub (local.get $n) (i64.const 1))) (i64.const 0))))
    (local.get $s)))`), codegen.Options{})
	for _, name := range []string{"fn0", "fn1"} {
		reads := 0
		ast.Inspect(functions[name].Body, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				if f, ok := call.Fun.(*ast.Ident); ok && f.Name == "memorySize64" {
					reads++
				}
			}
			return true
		})
		if reads != 1 {
			t.Errorf("%s reads the size %d times", name, reads)
		}
	}
}
