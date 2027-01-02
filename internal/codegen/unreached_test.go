package codegen

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
)

// What is exported, asked for, or named by something that stays is kept, for
// every platform; the rest goes, with the imports and the directives that only
// it has.
func TestDropUnreached(t *testing.T) {
	t.Parallel()
	const mainSrc = `package p

func fn0() { posixOnly() }

func (p *pool) wake() { p.park() }
func (p *pool) park() {}
func (p *pool) stop() { stopped() }
func (p *pool) Exported() {}
`
	runtime := map[string][]byte{
		"a_linux.go": []byte(`package p

import (
	"io"
	"log"
	_ "net"
	"os"
	"sort"
	"time"
)

type waker interface{ wake() }

func init() { inInit() }

func inInit() { _, _ = io.EOF, time.Now }

func posixOnly() { onLinux() }

func onLinux() {}

//go:noinline
func stopped() { log.Print(sort.Ints); os.Exit(1) }
`),
		"a_other.go": []byte(`package p

func posixOnly() {}

func onLinux() {}

func stopped() {}

func recursive() { recursive() }

func inOther() {}

func (waiter) wait() {}
`),
		"same.go": []byte("package p\n\n// Kept as it is.\nvar  x int\n"),
	}
	other := map[string][]byte{"simd.go": []byte("package p\n\nvar _ = inOther\n"), "simd.s": []byte("TEXT ·stopped(SB), $0\n")}
	f, err := parser.ParseFile(token.NewFileSet(), "p.go", mainSrc, 0)
	if err != nil {
		t.Fatal(err)
	}
	decls, err := dropUnreached(f.Decls, other, runtime)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, d := range decls {
		left = append(left, d.(*ast.FuncDecl).Name.Name)
	}
	if want := []string{"fn0", "wake", "park", "Exported"}; !slices.Equal(left, want) {
		t.Errorf("the main file has %v, want %v", left, want)
	}
	for name, want := range map[string]string{
		"a_linux.go": `package p

import (
	"io"
	_ "net"
	"time"
)

type waker interface{ wake() }

func init() { inInit() }

func inInit() { _, _ = io.EOF, time.Now }

func posixOnly() { onLinux() }

func onLinux() {}
`,
		"a_other.go": `package p

func posixOnly() {}

func onLinux() {}

func inOther() {}
`,
		"same.go": "package p\n\n// Kept as it is.\nvar  x int\n",
	} {
		if got := string(runtime[name]); got != want {
			t.Errorf("%s:\n%s\nwant:\n%s", name, got, want)
		}
	}

	for _, files := range [][2]map[string][]byte{{{"x.go": []byte("func")}, nil}, {nil, {"x.go": []byte("func")}}} {
		if _, err := dropUnreached(nil, files[0], files[1]); err == nil {
			t.Error("no error for a file that is not Go")
		}
	}
}

// A module gets the runtime's functions that it uses: one that has only a
// memory and loads none for threads, for memory.discard, for WASI or for the
// traps of instructions it does not have.
func TestOutputHasNoUnreachedRuntime(t *testing.T) {
	t.Parallel()
	funcs := func(fixture string) map[string]bool {
		m, err := wasm.Parse(bytes.NewReader(testfixture.Wasm(t, fixture)))
		if err != nil {
			t.Fatal(err)
		}
		var main bytes.Buffer
		res, err := Translate(&main, m, Options{Package: "p"})
		if err != nil {
			t.Fatal(err)
		}
		names := map[string]bool{}
		for _, files := range []map[string][]byte{{"p.go": main.Bytes()}, res.Files, res.AuxFiles} {
			for name, src := range files {
				f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
				if err != nil {
					t.Fatal(err)
				}
				for _, d := range f.Decls {
					if fn, ok := d.(*ast.FuncDecl); ok {
						names[fn.Name.Name] = true
					}
				}
			}
		}
		return names
	}
	used, unused := funcs("cg_host_agents.wasm"), funcs("cg_memops.wasm")
	for _, name := range []string{"wake", "stop", "endIfStopped", "agentEnded", "stopAgents", "onAgentEnd", "noteSegment", "whileRuntimeMapped"} {
		if !used[name] {
			t.Errorf("a module that starts threads and imports WASI lacks %s", name)
		}
		if unused[name] {
			t.Errorf("a module that has only a memory has %s", name)
		}
	}
	for _, name := range []string{"zeroLinearPages", "wasm_trap_div_zero", "wasm_trap_int_overflow", "wasm_trap_invalid_conv", "wasm_trap_unreachable"} {
		if unused[name] {
			t.Errorf("a module that has only a memory has %s", name)
		}
	}
	// The package's other files may use it.
	if !unused["accessMemory"] {
		t.Error("a module that has only a memory lacks accessMemory")
	}
}
