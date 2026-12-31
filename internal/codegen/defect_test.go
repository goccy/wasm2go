package codegen

import (
	"bytes"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
)

// A panic after the lowering of a function is an error, too, which
// emitOneDefinedFunction gives the name of the function.
func TestDefectOfTheEmissionIsAnError(t *testing.T) {
	mod, err := wasm.Parse(bytes.NewReader(testfixture.WasmOf(t, `(module (func (param i32 i32) (result i32) (i32.div_s (local.get 0) (local.get 1))))`)))
	if err != nil {
		t.Fatal(err)
	}
	// There is no map for the helper of the division.
	_, err = (&translator{mod: mod}).emitOneDefinedFunction(0)
	if err == nil || !strings.HasPrefix(err.Error(), "ssa: function 0 (fn0): defect of the translator: assignment to entry in nil map") {
		t.Errorf("error %v", err)
	}
}
