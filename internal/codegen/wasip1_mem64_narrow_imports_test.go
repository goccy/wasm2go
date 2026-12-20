package codegen_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
)

// TestWasip1Mem64NarrowImports translates a memory64 module whose
// wasi_snapshot_preview1 imports keep preview 1's wasm32 signatures: they
// all bind to the wasm32 methods of WasiStubs (also an import without
// parameters, whose signature is the same in both ABIs, so that the host
// interface has the wasm32 names throughout), the result builds with the
// default WASI, and fd_write reads the guest's wasm32 iovec and writes
// back a u32 count, nothing past it.
func TestWasip1Mem64NarrowImports(t *testing.T) {
	bin := testfixture.Wasm(t, "wasip1_mem64_narrow_imports.wasm")
	mod, err := wasm.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}
	if !mod.Memory64() {
		t.Fatal("the fixture's memory is not a memory64")
	}
	var buf bytes.Buffer
	res, err := codegen.Translate(&buf, mod, codegen.Options{Package: "pkg", OutputImportPath: "gentest/pkg"})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	var all strings.Builder
	all.WriteString(buf.String())
	for _, data := range res.Files {
		all.Write(data)
	}
	src := all.String()
	for call, want := range map[string]bool{
		".Fd_write(":      true,
		".Fd_write64(":    false,
		"Sched_yield(":    true,
		".Sched_yield64(": false,
	} {
		if got := strings.Contains(src, call); got != want {
			t.Errorf("the translation calls %s: %v, want %v", call, got, want)
		}
	}

	main := `package main

import (
	"fmt"
	"os"

	"gentest/pkg"
)

func main() {
	m := pkg.NewWithWASI(pkg.NewWASI(pkg.HostWASIConfig()))
	r := m.Hello()
	fmt.Fprintf(os.Stdout, "past %d count %d errno %d\n", r>>16, r>>8&0xff, r&0xff)
}
`
	got := runGoSnippetNoRace(t, buf.String(), main, res.Sidecars, filesWithAux(res))
	if want := "hello\npast 0 count 6 errno 0\n"; got != want {
		t.Errorf("output %q, want %q", got, want)
	}
}

// TestThreadsM64NarrowStartArg translates a memory64 module whose
// wasi-threads keep the wasm32 ABI (an i32 start_arg, see
// cg_threads_m64_narrow.wat) and runs its agents, with and without a step
// budget (which wraps wasi_thread_start).
func TestThreadsM64NarrowStartArg(t *testing.T) {
	bin := testfixture.Wasm(t, "cg_threads_m64_narrow.wasm")
	mod, err := wasm.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}
	if !mod.Memory64() {
		t.Fatal("the fixture's memory is not a memory64")
	}
	for _, budget := range []bool{false, true} {
		t.Run(fmt.Sprintf("step-budget=%v", budget), func(t *testing.T) {
			var buf bytes.Buffer
			res, err := codegen.Translate(&buf, mod, codegen.Options{Package: "pkg", OutputImportPath: "gentest/pkg", StepBudget: budget})
			if err != nil {
				t.Fatalf("translate: %v", err)
			}
			main := "package main\n\nimport (\n\t\"fmt\"\n\t\"gentest/pkg\"\n)\n\nfunc main() {\n\tm := pkg.New()\n\tfmt.Println(m.SpawnAndJoin(8))\n}\n"
			got := runGoSnippetRaceDetector(t, buf.String(), main, res.Sidecars, filesWithAux(res))
			if strings.TrimSpace(got) != "8" {
				t.Errorf("output %q, want 8", got)
			}
		})
	}
}
