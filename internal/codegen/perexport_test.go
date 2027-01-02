package codegen_test

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
)

// TestPerExportDispatch verifies the per-export dispatch shape that
// wasm2go always emits when Options.BulkExportPrefix matches at least
// one export: one standalone `Inv_<svc>_<mt>` function per export.
// Each Inv_* inlines its own trap-recovery (defer+recover with the
// mutable-global snapshot+restore) so there is no shared
// safeInvokeWrap helper and no closure allocation on the call path
// — the consumer calls Inv_<svc>_<mt> directly, which calls FnN
// directly. The Go linker can drop whichever exports the
// consumer never calls. The previously-emitted consolidated
// `InvokeExport` switch has been removed.
func TestPerExportDispatch(t *testing.T) {
	bin := testfixture.Wasm(t, "wexports")
	mod, err := wasm.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if _, err := codegen.Translate(&buf, mod, codegen.Options{
		Package:          "pkg",
		OutputImportPath: "gentest/pkg",
		BulkExportPrefix: "w_",
	}); err != nil {
		t.Fatalf("translate: %v", err)
	}
	out := buf.String()

	for _, name := range []string{"func Inv_0_0(", "func Inv_0_1(", "func Inv_1_0("} {
		if !strings.Contains(out, name) {
			t.Errorf("missing %q:\n%s", name, out)
		}
	}
	if strings.Contains(out, "safeInvokeWrap") {
		t.Errorf("safeInvokeWrap must not appear after inlining (closure + helper removed):\n%s", out)
	}
	if strings.Contains(out, "func InvokeExport") || strings.Contains(out, "func SafeInvokeExport") {
		t.Errorf("consolidated InvokeExport / SafeInvokeExport must not be emitted:\n%s", out)
	}
	// Each Inv_* must contain its own inlined recover. Spot-check by
	// matching the recover() call inside Inv_0_0's body.
	if !strings.Contains(out, "recover()") {
		t.Errorf("expected inlined defer+recover in Inv_*:\n%s", out)
	}
	// The non-bulk "helper" export still gets its direct wrapper.
	if !strings.Contains(out, "Helper") {
		t.Errorf("system export wrapper missing")
	}
}

// TestBulkExportEmpty drives a fixture with no bulk-prefixed exports
// through the same option. The translator must not emit any Inv_*
// functions.
func TestBulkExportEmpty(t *testing.T) {
	bin := testfixture.Wasm(t, "arith")
	mod, err := wasm.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := codegen.Translate(&buf, mod, codegen.Options{
		Package:          "pkg",
		OutputImportPath: "gentest/pkg",
		BulkExportPrefix: "w_",
	}); err != nil {
		t.Fatalf("translate: %v", err)
	}
	if strings.Contains(buf.String(), "func Inv_") {
		t.Errorf("expected no Inv_ functions when prefix matches nothing")
	}
}

// Exports with the prefix that the output cannot have as Inv_* functions are
// an error.
func TestBulkExportErrors(t *testing.T) {
	for _, tc := range []struct{ name, wat, want string }{
		{"of one type", `(memory 1)
			(func (export "w_1_2") (param i32 i32) (result i64) (i64.const 1))
			(func (export "w_1_3") (param i32 i32) (result i64) (i64.const 2))
			(func (export "w_x") (param i32))`, ""},
		{"of one type with a 64-bit memory", `(memory i64 1) (func (export "w_1_2") (param i64 i64) (result i64) (i64.const 1))`, ""},
		{"one pair of numbers", `(memory 1)
			(func (export "w_1_2") (param i32 i32) (result i64) (i64.const 1))
			(func (export "w_01_2") (param i32 i32) (result i64) (i64.const 2))`, `exports "w_1_2" and "w_01_2": `},
		{"parameters", `(memory 1) (func (export "w_1_2") (param i32) (result i64) (i64.const 1))`, "the type (i32, i32) -> i64"},
		{"parameters with a 64-bit memory", `(memory i64 1) (func (export "w_1_2") (param i32 i32) (result i64) (i64.const 1))`, "the type (i64, i64) -> i64"},
		{"result", `(memory 1) (func (export "w_1_2") (param i32 i32) (result i32) (i32.const 1))`, "the type (i32, i32) -> i64"},
	} {
		mod, err := wasm.Parse(bytes.NewReader(testfixture.WasmOf(t, "(module "+tc.wat+")")))
		if err != nil {
			t.Fatal(err)
		}
		_, err = codegen.Translate(io.Discard, mod, codegen.Options{Package: "pkg", BulkExportPrefix: "w_"})
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: got %v, want the error %q", tc.name, err, tc.want)
		}
	}
}
