package codegen

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
)

// TestDetectRuntimeTables drives the init-loop detector over the
// fixture's two store loops: one covering a full f16-table range
// (verifies) and one covering half of it (must not).
func TestDetectRuntimeTables(t *testing.T) {
	src, err := os.ReadFile("../../testdata/f16_init_loop.wat")
	if err != nil {
		t.Fatal(err)
	}
	// An import that is not a function has no index among the functions.
	src = bytes.Replace(src, []byte("(module"), []byte(`(module (import "env" "g" (global i32))`), 1)
	mod, err := wasm.Parse(bytes.NewReader(testfixture.WasmOf(t, string(src))))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	tr := &translator{opts: Options{F16Table: true}, mod: mod}
	tr.detectRuntimeTables()
	if len(tr.runtimeTables) == 0 {
		t.Fatal("no init-loop store regions detected")
	}
	if !tr.runtimeInitCovered(4096) {
		t.Fatalf("full-range init loop not covering base 4096: %+v", tr.runtimeTables)
	}
	if tr.runtimeInitCovered(4100) {
		t.Fatal("misaligned base must not verify (range ends short)")
	}
	if tr.runtimeInitCovered(266240) {
		t.Fatalf("half-range init loop must not verify: %+v", tr.runtimeTables)
	}
	// With the F16Table option, the detection feeds f16TableOK, which notes
	// each base once.
	for range 2 {
		if !tr.f16TableOK(4096) {
			t.Fatal("f16TableOK rejected an init-covered base")
		}
	}
	if tr.f16TableOK(266240) {
		t.Fatal("f16TableOK accepted a half-covered base")
	}
	tr.noteUnverifiedF16Tables()
	if len(tr.notes) != 2 || !strings.Contains(tr.notes[0], "at 4096 ") || !strings.Contains(tr.notes[1], "[266240]") {
		t.Errorf("the notes are %q", tr.notes)
	}
}
