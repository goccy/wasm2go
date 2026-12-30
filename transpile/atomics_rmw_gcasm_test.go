package transpile_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// TestGcasmAtomicRmw runs cg_atomics_rmw.wasm, every read-modify-write
// atomic family at every width and lane position, and its memory64 twin
// cg_atomics_rmw_m64.wasm through the full backend and through the pure one,
// and compares each with wazero's results for the wasm32 one. The emitter
// renders these atomics as calls of pointer helpers the Go compiler inlines,
// so the gcasm bundle carries sync/atomic's intrinsics in the captured
// functions themselves (on arm64 with the runtime's LSE feature test); the
// codegen fixture test covers only the pure output.
func TestGcasmAtomicRmw(t *testing.T) {
	t.Parallel()
	bin := testfixture.Wasm(t, "cg_atomics_rmw.wasm")
	args := []uint64{1, 0xffffffffffffffff, 0x8000000000000001, 0x123456789}
	exports := []string{"add", "sub", "and", "or", "xor", "xchg", "cmpxchg"}

	ctx := context.Background()
	r := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().WithCoreFeatures(api.CoreFeaturesV2|experimental.CoreFeaturesThreads))
	defer func() {
		if err := r.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	mod, err := r.Instantiate(ctx, bin)
	if err != nil {
		t.Fatalf("wazero instantiate: %v", err)
	}
	var want strings.Builder
	var calls strings.Builder
	for _, e := range exports {
		for _, a := range args {
			out, err := mod.ExportedFunction(e).Call(ctx, a)
			if err != nil {
				t.Fatalf("wazero %s(%#x): %v", e, a, err)
			}
			fmt.Fprintf(&want, "%s %d\n", e, int64(out[0]))
			fmt.Fprintf(&calls, "\tfmt.Println(%q, m.%s(int64(%d)))\n", e, codegen.ExportMethodName(e), int64(a))
		}
	}
	out, err := mod.ExportedFunction("const_operands").Call(ctx)
	if err != nil {
		t.Fatalf("wazero const_operands: %v", err)
	}
	fmt.Fprintf(&want, "const_operands %d\n", int64(out[0]))
	fmt.Fprintf(&calls, "\tfmt.Println(\"const_operands\", m.%s())\n", codegen.ExportMethodName("const_operands"))

	for _, fixture := range []string{"cg_atomics_rmw.wasm", "cg_atomics_rmw_m64.wasm"} {
		for _, pure := range []bool{false, true} {
			name := fixture + "/gcasm"
			if pure {
				name = fixture + "/pure"
			}
			t.Run(name, func(t *testing.T) {
				runAtomicRmw(t, testfixture.Wasm(t, fixture), pure, calls.String(), want.String())
			})
		}
	}
}

// runAtomicRmw translates bin, runs the export calls in calls and compares
// what they print with want.
func runAtomicRmw(t *testing.T, bin []byte, pure bool, calls, want string) {
	t.Helper()
	m, err := transpile.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	res, err := transpile.Translate(&buf, m, transpile.Options{Package: "pkg", OutputImportPath: "rmwtest/pkg", PureOnly: pure})
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	dir := t.TempDir()
	w := func(rel string, data []byte) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w("go.mod", []byte("module rmwtest\n\ngo 1.25.0\n"))
	if buf.Len() > 0 {
		w("pkg/gen.go", buf.Bytes())
	}
	for _, set := range []map[string][]byte{res.Files, res.Sidecars, res.AuxFiles} {
		for name, data := range set {
			if len(data) > 0 {
				w("pkg/"+name, data)
			}
		}
	}
	w("main.go", []byte("package main\n\nimport (\n\t\"fmt\"\n\n\t\"rmwtest/pkg\"\n)\n\nfunc main() {\n\tm := pkg.New()\n"+calls+"}\n"))
	cmd := exec.Command("go", "run", ".")
	cmd.Dir = dir
	got, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go run: %v\n%s", err, got)
	}
	if string(got) != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}
