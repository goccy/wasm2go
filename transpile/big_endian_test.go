package transpile_test

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// TestBigEndianCPUsAreRefused requires a file that does not compile in the
// output of a module with a memory, for each port of Go to a big-endian CPU and
// for no other: those for which encoding/binary has that byte order.
func TestBigEndianCPUsAreRefused(t *testing.T) {
	const name = "linearmem_bigendian.go"
	const mainSrc = "package main\n\nimport _ \"prog/pkg\"\n\nfunc main() {}\n"
	memory := testfixture.Wasm(t, "cg_memops.wasm")
	single, _ := writeProgram(t, memory, transpile.Options{PureOnly: true}, false, mainSrc)
	multi, _ := writeProgram(t, memory, transpile.Options{PureOnly: true}, true, mainSrc)

	ports, err := exec.Command("go", "tool", "dist", "list").Output()
	if err != nil {
		t.Fatal(err)
	}
	refused := 0
	for _, port := range strings.Fields(string(ports)) {
		ctxt := build.Default
		ctxt.GOOS, ctxt.GOARCH, _ = strings.Cut(port, "/")
		has := func(dir, name string) bool {
			match, err := ctxt.MatchFile(dir, name)
			if err != nil {
				t.Fatal(err)
			}
			return match
		}
		want := has(filepath.Join(ctxt.GOROOT, "src", "encoding", "binary"), "native_endian_big.go")
		if want {
			refused++
		}
		for _, dir := range []string{filepath.Join(single, "pkg"), filepath.Join(multi, "pkg", "base")} {
			if got := has(dir, name); got != want {
				t.Errorf("%s, %s: refused: %v, want %v", port, dir, got, want)
			}
		}
	}
	if refused == 0 {
		t.Error("no port is big-endian")
	}

	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filepath.Join(single, "pkg", name), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = (&types.Config{}).Check("pkg", fset, []*ast.File{f}, nil)
	if err == nil || !strings.HasSuffix(err.Error(), "undefined: a_big_endian_CPU_would_read_the_wasm_memory_wrongly") {
		t.Errorf("the compiler says: %v", err)
	}

	for wat, want := range map[string]bool{
		`(module (func (export "f")))`: false,
		`(module (import "wasi_snapshot_preview1" "sched_yield" (func (result i32))))`: true, // gets an empty memory
	} {
		dir, _ := writeProgram(t, testfixture.WasmOf(t, wat), transpile.Options{PureOnly: true}, false, mainSrc)
		if _, err := os.Stat(filepath.Join(dir, "pkg", name)); (err == nil) != want {
			t.Errorf("%s without a memory: %v, want it there: %v", wat, err, want)
		}
	}
}
