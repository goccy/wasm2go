package transpile_test

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// A function that the wasi runtime does not have, or has with another type, is
// an error of the translation, not of the build of its output.
func TestUnknownWASIFunctionIsAnError(t *testing.T) {
	t.Parallel()
	for wat, want := range map[string]string{
		`(import "wasi_snapshot_preview1" "sched_yield" (func (result i32))) (memory 1)`:                "",
		`(import "wasi_snapshot_preview1" "sched_yield" (func (result i32))) (memory i64 1)`:            "",
		`(import "wasi_snapshot_preview1" "sched_yield" (func (result i64))) (memory 1)`:                "sched_yield",
		`(import "wasi_snapshot_preview1" "sched_rest" (func (result i32))) (memory 1)`:                 "sched_rest",
		`(import "wasi_snapshot_preview1" "fd_close" (func (param i32) (result i32))) (memory i64 1)`:   "",
		`(import "wasi_snapshot_preview1" "fd_close" (func (param i32 i32) (result i32))) (memory 1)`:   "fd_close",
		`(import "wasi_snapshot_preview1" "random_get" (func (param i64) (result i32))) (memory i64 1)`: "random_get",
		`(import "wasi_snapshot_preview1" "random_get" (func (param i64 i64) (result i32)))
		 (import "wasi_snapshot_preview1" "fd_close" (func (param i32) (result i32))) (memory i64 1)`: "random_get",
		`(import "wasip1_posix_extension" "fd_dup" (func (param i32 i32) (result i32))) (memory 1)`: "",
		`(import "env" "sched_rest" (func (result i32))) (memory 1)`:                                "",
	} {
		m, err := transpile.Parse(bytes.NewReader(testfixture.WasmOf(t, "(module "+wat+")")))
		if err != nil {
			t.Fatal(err)
		}
		_, err = transpile.Translate(io.Discard, m, transpile.Options{Package: "pkg", OutputImportPath: "m64test/pkg", PureOnly: true})
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), "wasi_snapshot_preview1."+want+": ")) {
			t.Errorf("%s: %v", wat, err)
		}
	}
}

// layouts are the thresholds for codegen.WithMultiPackageThreshold that give
// each kind of output, and the package that has the Module then.
var layouts = []struct {
	name         string
	packageBytes int
	module       string
}{{"one package", -1, "pkg"}, {"several packages", 0, "base"}}

// Every import calls the function of the host it names: where two names are
// one in Go, where a module has the name of something in the output, and where
// a function is imported more than once.
func TestImportsWithOneGoNameReachTheirFunctions(t *testing.T) {
	const wat = `(module
  (import "env" "f" (func $f (result i64)))
  (import "env" "F" (func $F (result i64)))
  (import "env" "f" (func $again (result i64)))
  (import "env" "f" (func $other (param i64) (result i64)))
  (import "Env" "g" (func $Env (param i64) (result i64)))
  (import "日本" "語" (func $letters (param i64) (result i64)))
  (import "a.b" "f" (func $dot (result i64)))
  (import "a_x2eb" "f" (func $hex (result i64)))
  (import "" "f" (func $empty (result i64)))
  (import "memory" "f" (func $memory (result i64)))
  (import "m" "f" (func $m (result i64)))
  (memory 1)
  (global $sum (mut i64) (i64.const 0))
  (func $add (param i64)
    (global.set $sum (i64.add (i64.mul (global.get $sum) (i64.const 100)) (local.get 0))))
  (func (export "run") (result i64)
    (global.set $sum (i64.const 0))
    (call $add (call $f)) (call $add (call $F)) (call $add (call $again)) (call $add (call $other (i64.const 5)))
    (call $add (call $Env (i64.const 6))) (call $add (call $letters (i64.const 7))) (call $add (call $dot))
    (call $add (call $hex))
    (global.get $sum))
  (func (export "more") (result i64)
    (global.set $sum (i64.const 0))
    (call $add (call $empty)) (call $add (call $memory)) (call $add (call $m))
    (global.get $sum)))`
	const mainSrc = `package main

import (
	"fmt"

	"m64test/pkg"
	%s
)

type host int64

func (h host) F(*MODULE) int64              { return int64(h) }
func (h host) F_2(*MODULE) int64            { return int64(h) + 1 }
func (h host) F_3(_ *MODULE, x int64) int64 { return int64(h) + x }
func (h host) G(_ *MODULE, x int64) int64   { return int64(h) + x }
func (h host) X語(_ *MODULE, x int64) int64  { return int64(h) + x }

func main() {
	m := pkg.New(host(10), host(20), host(30), host(40), host(50), host(60), host(70), host(80))
	fmt.Println(%s)
}
`
	for _, l := range layouts {
		t.Run(l.name, func(t *testing.T) {
			imports, calls := "", "m.Run(), m.More()"
			if l.module == "base" {
				imports, calls = `"m64test/pkg/base"`, "pkg.Run(m), pkg.More(m)"
			}
			src := strings.ReplaceAll(fmt.Sprintf(mainSrc, imports, calls), "MODULE", l.module+".Module")
			t.Parallel()
			dir := buildMem64Bin(t, testfixture.WasmOf(t, wat), src, codegen.WithMultiPackageThreshold(transpile.Options{}, l.packageBytes))
			if got, want := runMem64(t, dir), "1011101526374050 607080"; got != want {
				t.Errorf("got %s, want %s", got, want)
			}
		})
	}
}

// The parameter for an import module is called like the module where it hides
// nothing that the constructor uses: not for the constructor's own name, a
// type of its signature, or a variable of an inner scope (r and old).
func TestNamesThatHideNothingAreKept(t *testing.T) {
	const wat = `(module
  (import "env" "f" (func)) (import "r" "f" (func)) (import "byte" "f" (func)) (import "int" "f" (func))
  (import "NewWithMemory" "f" (func)) (import "old" "f" (func))
  (memory i64 1))`
	var src bytes.Buffer
	if _, err := transpile.Transpile(bytes.NewReader(testfixture.WasmOf(t, wat)), &src, transpile.Options{
		Package: "pkg", OutputImportPath: "m64test/pkg", PureOnly: true, Memory64InstanceLimit: true,
	}); err != nil {
		t.Fatal(err)
	}
	const params = "(env EnvImports, r RImports, byte ByteImports, int IntImports, NewWithMemory NewWithMemoryImports, old OldImports"
	for _, constructor := range []string{"New", "NewWithMemory", "NewFromSnapshot"} {
		if !bytes.Contains(src.Bytes(), []byte("\nfunc "+constructor+params)) {
			t.Errorf("the parameters of %s do not begin with %s", constructor, params)
		}
	}
}

// A module may have exports, and import from modules, that are named like
// anything the output has: a field or a method of the Module, a declaration of
// the package, what a constructor uses, or a keyword.
func TestImportsAndExportsNamedLikeTheOutput(t *testing.T) {
	const wat = `(module
  (import "wasi_snapshot_preview1" "proc_exit" (func $exit (param i32)))
%s  (memory i64 1)
  (table 2 funcref)
  (tag $e)
  (global (mut i32) (i32.const 1))
  (global (mut f64) (f64.const nan:0x123))
  (data (i64.const 0) "x")
  (data "y")
  (elem (i32.const 0) func $throws $exit)
  (func $throws (throw $e))
  (func $start)
  (start $start)
%s)`
	opts := transpile.Options{Package: "pkg", OutputImportPath: "m64test/pkg", PureOnly: true, StepBudget: true, Memory64InstanceLimit: true}
	for _, l := range layouts {
		t.Run(l.name, func(t *testing.T) {
			t.Parallel()
			opts := codegen.WithMultiPackageThreshold(opts, l.packageBytes)
			var imports, exports strings.Builder
			for _, name := range outputNames(t, testfixture.WasmOf(t, fmt.Sprintf(wat, "", `(func (export "run"))`)), opts) {
				fmt.Fprintf(&imports, "  (import %q \"f\" (func))\n", name)
				fmt.Fprintf(&exports, "  (func (export %q))\n", name)
			}
			dir := buildMem64Bin(t, testfixture.WasmOf(t, fmt.Sprintf(wat, &imports, &exports)), `package main

import (
	"fmt"

	_ "m64test/pkg"
)

func main() { fmt.Println("built") }
`, opts)
			if got := runMem64(t, dir); got != "built" {
				t.Errorf("got %s", got)
			}
		})
	}
}

// An export may have the name of a translated function, one that there is or
// not, and an import module the one that go_asm.h gives the Module's size.
func TestNamesOfTheAssembly(t *testing.T) {
	bin := testfixture.WasmOf(t, `(module
  (import "_size" "f" (func $f (result i32)))
  (memory 1)
  (func (export "Fn3") (param i32) (result i32) (i32.add (call $f) (local.get 0)))
  (func (export "Fn14") (param i32) (result i32)
    (i32x4.extract_lane 0 (i32x4.add (v128.load (local.get 0)) (i32x4.splat (call $square (i32.const 7))))))
  (func $square (param i32) (result i32) (i32.mul (local.get 0) (local.get 0))))`)
	const mainSrc = `package main

import (
	"fmt"

	"m64test/pkg"
	%s
)

type host struct{}

func (host) F(*%s.Module) int32 { return 10 }

func main() {
	m := pkg.New(host{})
	fmt.Println(%s)
}
`
	for _, l := range layouts {
		t.Run(l.name, func(t *testing.T) {
			src := fmt.Sprintf(mainSrc, "", "pkg", "m.Fn3(1), m.Fn14(0)")
			if l.module == "base" {
				src = fmt.Sprintf(mainSrc, `"m64test/pkg/base"`, "base", "pkg.Fn3(m, 1), pkg.Fn14(m, 0)")
			}
			t.Parallel()
			dir := buildMem64Bin(t, bin, src, codegen.WithMultiPackageThreshold(transpile.Options{}, l.packageBytes))
			if got := runMem64(t, dir); got != "11 49" {
				t.Errorf("got %s, want 11 49", got)
			}
		})
	}
}

// outputNames returns Go's keywords and the names in the translation of bin of
// the Module's fields and methods, of what its package exports and of what its
// constructors use, each also with its first letter in the other case.
func outputNames(t *testing.T, bin []byte, opts transpile.Options) []string {
	t.Helper()
	names := map[string]bool{}
	add := func(name string) {
		r := []rune(name)
		names[string(unicode.ToUpper(r[0]))+string(r[1:])] = true
		names[string(unicode.ToLower(r[0]))+string(r[1:])] = true
	}
	for tok := token.BREAK; tok <= token.VAR; tok++ {
		add(tok.String())
	}
	addIdents := func(n ast.Node) {
		ast.Inspect(n, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				add(id.Name)
			}
			return true
		})
	}
	var buf bytes.Buffer
	res, err := transpile.Transpile(bytes.NewReader(bin), &buf, opts)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	sources := map[string][]byte{"gen.go": buf.Bytes()}
	maps.Copy(sources, res.Files)
	maps.Copy(sources, res.AuxFiles)
	found := map[string]bool{}
	for name, src := range sources {
		if !strings.HasSuffix(name, ".go") || len(src) == 0 {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		addDeclared := func(ids ...*ast.Ident) {
			for _, id := range ids {
				if id.IsExported() && f.Name.Name == opts.Package {
					add(id.Name)
				}
			}
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch spec := spec.(type) {
					case *ast.ValueSpec:
						addDeclared(spec.Names...)
					case *ast.TypeSpec:
						addDeclared(spec.Name)
						if spec.Name.Name != "Module" {
							continue
						}
						found["Module"] = true
						for _, field := range spec.Type.(*ast.StructType).Fields.List {
							for _, name := range field.Names {
								add(name.Name)
							}
						}
					}
				}
			case *ast.FuncDecl:
				if d.Recv != nil {
					if star, ok := d.Recv.List[0].Type.(*ast.StarExpr); ok && star.X.(*ast.Ident).Name == "Module" {
						add(d.Name.Name)
					}
				} else if strings.HasPrefix(strings.ToLower(d.Name.Name), "new") {
					found[d.Name.Name] = true
					addIdents(d)
				} else {
					addDeclared(d.Name)
				}
			}
		}
	}
	for _, want := range []string{"Module", "New", "NewWithWASIReserve", "newFromSnapshotLimit"} {
		if !found[want] {
			t.Fatalf("the output has no %s", want)
		}
	}
	delete(names, "wasi_snapshot_preview1") // is imported already
	return slices.Sorted(maps.Keys(names))
}
