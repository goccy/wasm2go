package codegen_test

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
)

// TestMemAddrRuntime drives cg_memaddr — accesses whose address is a
// run-time value plus a large constant (positive and negative) — and
// asserts that they match wazero.
func TestMemAddrRuntime(t *testing.T) {
	i32 := wasm.ValI32
	runExportMatrix(t, "cg_memaddr.wasm", []call{
		// write_far(1000, 42) stores 42 at 1000+100000+8 = 101008.
		{export: "write_far", args: []uint64{1000, 42}, argTypes: []wasm.ValType{i32, i32}, resType: 0},
		{export: "read_far", args: []uint64{1000}, argTypes: []wasm.ValType{i32}, resType: i32},
		// read_neg(166540) loads (166540-65536)+4 = 101008 — the cell
		// write_far populated.
		{export: "read_neg", args: []uint64{166540}, argTypes: []wasm.ValType{i32}, resType: i32},
		{export: "read_known", args: []uint64{40}, argTypes: []wasm.ValType{i32}, resType: i32},
		{export: "read_known_sum", args: []uint64{27321836}, argTypes: []wasm.ValType{i32}, resType: i32},
	})
}

// TestMemAddrEmitShape requires every function of cg_memaddr to read the
// large addend of its accesses from the _consts table (see
// pass.HideMemAddends): gc could put a literal one into the instruction.
func TestMemAddrEmitShape(t *testing.T) {
	bin := testfixture.Wasm(t, "cg_memaddr")
	mod, err := wasm.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	res, err := codegen.Translate(&buf, mod, codegen.Options{Package: "memaddrmod", OutputImportPath: "gentest/memaddrmod"})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	res.Files["memaddrmod.go"] = buf.Bytes()
	var table []string          // the elements of _consts
	reads := map[string][]int{} // by function, the elements it reads
	for name, data := range res.Files {
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, data, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			fn, _ := d.(*ast.FuncDecl)
			ast.Inspect(d, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.ValueSpec:
					if n.Names[0].Name == "_consts" {
						for _, e := range n.Values[0].(*ast.CompositeLit).Elts {
							table = append(table, e.(*ast.BasicLit).Value)
						}
					}
				case *ast.IndexExpr:
					if x, ok := n.X.(*ast.Ident); ok && x.Name == "_consts" {
						i, err := strconv.Atoi(n.Index.(*ast.BasicLit).Value)
						if err != nil {
							t.Fatal(err)
						}
						reads[fn.Name.Name] = append(reads[fn.Name.Name], i)
					}
				}
				return true
			})
		}
	}
	for fn, want := range map[string]string{
		"fn0": "100000", "fn1": "100000", "fn2": "4294901760", "fn3": "27325896", "fn4": "100",
	} {
		if got := reads[fn]; len(got) != 1 || got[0] >= len(table) || table[got[0]] != want {
			t.Errorf("%s reads the elements %v of _consts %v, want %s once", fn, got, table, want)
		}
	}
}
