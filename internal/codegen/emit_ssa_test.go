package codegen

import (
	"bytes"
	"go/format"
	"go/token"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/lower"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
)

// TestEmitSSAFuncBody round-trips the arith.wasm "add" function through
// LowerFunction + emitSSAFuncBody and renders the result. The expected
// Go source is small enough to spell out as a golden literal.
func TestEmitSSAFuncBody(t *testing.T) {
	bin := testfixture.Wasm(t, "arith")
	mod, err := wasm.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	addIdx := ^uint32(0)
	for _, e := range mod.Exports {
		if e.Kind == wasm.ExportFunc && e.Name == "add" {
			addIdx = e.Index
			break
		}
	}
	if addIdx == ^uint32(0) {
		t.Fatalf("missing add export")
	}
	ssaFn, err := lower.LowerFunction(mod, addIdx, "add", nil)
	if err != nil {
		t.Fatalf("lower: %v", err)
	}
	body, err := emitSSAFuncBody(ssaFn)
	if err != nil {
		t.Fatalf("emit: %v", err)
	}

	// Render to source with go/format for stable output.
	fset := token.NewFileSet()
	var buf bytes.Buffer
	if err := format.Node(&buf, fset, body); err != nil {
		t.Fatalf("format: %v", err)
	}
	got := buf.String()

	// add: return l0 + l1 (params materialise as l0, l1).
	if !strings.Contains(got, "return l0 + l1") {
		t.Errorf("emitted body does not contain `return l0 + l1`:\n%s", got)
	}
}

// TestEmitSSAComparison checks that the lt_u export (an unsigned
// comparison) emits the uint-cast + boolean-to-int32 idiom.
func TestEmitSSAComparison(t *testing.T) {
	bin := testfixture.Wasm(t, "arith")
	mod, err := wasm.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	idx := ^uint32(0)
	for _, e := range mod.Exports {
		if e.Kind == wasm.ExportFunc && e.Name == "lt_u" {
			idx = e.Index
			break
		}
	}
	if idx == ^uint32(0) {
		t.Skip("lt_u not exported")
	}
	ssaFn, err := lower.LowerFunction(mod, idx, "lt_u", nil)
	if err != nil {
		t.Fatalf("lower: %v", err)
	}
	body, err := emitSSAFuncBody(ssaFn)
	if err != nil {
		t.Fatalf("emit: %v", err)
	}
	fset := token.NewFileSet()
	var buf bytes.Buffer
	if err := format.Node(&buf, fset, body); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	// Operands that are never constant (here parameters) convert to
	// uint32 directly; only a constant expression needs the ui32 helper.
	if !strings.Contains(got, "uint32(l0) < uint32(l1)") {
		t.Errorf("lt_u missing uint32 conversions:\n%s", got)
	}
	// The bool→i32 conversion goes through the named b2i32 helper. It must NOT
	// be an inline `func() int32 { ... }()`: the Go inliner drops a func literal
	// once the enclosing function outgrows its budget, and the resulting closure
	// symbol is a direct call the gcasm backend cannot marshal.
	if !strings.Contains(got, "b2i32(uint32(l0) < uint32(l1))") {
		t.Errorf("lt_u missing b2i32 bool→i32 wrapping:\n%s", got)
	}
	if strings.Contains(got, "func()") {
		t.Errorf("lt_u emitted a func literal; gcasm cannot marshal an outlined closure:\n%s", got)
	}
}
