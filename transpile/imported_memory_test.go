package transpile_test

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// A module whose memory is an import translates like one that defines
// it: the constructor backs the memory, the data segment lands in it,
// and a function import declared after the memory import is bound to
// its own import. GrowMemory sizes it and ReleaseMemory gives it back.
func TestImportedMemoryIsBackedByTheModule(t *testing.T) {
	t.Parallel()
	entry := []string{"load", "pages", "sum", "word_addr", "counter", "bump"}
	for _, c := range []struct {
		name string
		opts transpile.Options
	}{
		{name: "pure", opts: transpile.Options{PureOnly: true, EntryExports: entry}},
		{name: "asm", opts: transpile.Options{EntryExports: entry}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := buildMem64Main(t, "cg_imported_memory.wasm", `package main

import (
	"fmt"

	"m64test/pkg"
)

type env struct{}

type host struct{}

func (host) Add(_ *pkg.Module, a, b int32) int32 { return a + b }

func main() {
	m := pkg.New(env{}, host{})
	fmt.Println(m.Load(), m.Pages(), m.Sum(), len(m.Memory()))
	// The embedder sizes the memory it backs: one page more, then past
	// the import's maximum of 4 pages.
	// Exported globals named as entry exports read their current value.
	m.Bump()
	fmt.Println(m.WordAddr(), m.Counter())
	fmt.Println(m.GrowMemory(1), m.Pages(), len(m.Memory()), m.GrowMemory(3), m.Pages(), m.Load())
	// The embedder gives the reserved memory back once it is done.
	m.ReleaseMemory()
	fmt.Println(len(m.Memory()))
}
`, c.opts)
			want := "42 1 43 65536\n16 8\n1 2 131072 -1 2 42\n0"
			if got := runMem64(t, dir); got != want {
				t.Fatalf("results =\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// An entry-export list limits the per-export wrappers to the listed
// exports, so two exports that mangle to one Go name translate as long
// as the list does not name both.
func TestEntryExportsLimitTheExportWrappers(t *testing.T) {
	bin := testfixture.Wasm(t, "cg_imported_memory.wasm")
	translate := func(entry []string) (string, error) {
		m, err := transpile.Parse(bytes.NewReader(bin))
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		_, err = transpile.Translate(&buf, m, transpile.Options{
			Package: "pkg", OutputImportPath: "m64test/pkg", PureOnly: true, EntryExports: entry,
		})
		return buf.String(), err
	}

	if _, err := translate(nil); err == nil {
		t.Fatal("translating every export succeeded, want the name collision of x_y and __x_y reported")
	}
	if _, err := translate([]string{"x_y", "__x_y"}); err == nil {
		t.Fatal("translating both colliding entry exports succeeded, want the collision reported")
	}
	src, err := translate([]string{"load", "x_y"})
	if err != nil {
		t.Fatalf("translate with one of the colliding exports as an entry: %v", err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), "gen.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse the generated source: %v", err)
	}
	methods := map[string]bool{}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv != nil {
			methods[fn.Name.Name] = true
		}
	}
	for _, want := range []string{"Load", "XY"} {
		if !methods[want] {
			t.Errorf("generated source lacks the wrapper %s of an entry export", want)
		}
	}
	for _, unwanted := range []string{"Pages", "Sum"} {
		if methods[unwanted] {
			t.Errorf("generated source has the wrapper %s of an export that is not an entry", unwanted)
		}
	}
}
