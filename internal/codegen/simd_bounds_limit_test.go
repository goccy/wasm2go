package codegen_test

import (
	"bytes"
	"io"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
)

// Two loads share a range test only if the memory has no room for addresses
// that go a little past 2^32: only a module that starts with 65535 pages or
// more has it.
func TestSharedRangeTestOfFullMemory(t *testing.T) {
	t.Parallel()
	m, err := wasm.Parse(bytes.NewReader(testfixture.Wasm(t, "cg_vector_loop_range.wasm")))
	if err != nil {
		t.Fatal(err)
	}
	for pages, want := range map[uint64]bool{65534: true, 65535: false, 65536: false} {
		m.Memories[0].Limits.Min, m.Memories[0].Limits.Max = pages, pages
		res, err := codegen.Translate(io.Discard, m, codegen.Options{Package: "pkg", OutputImportPath: "gentest/pkg"})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.FusedSimd) == 0 {
			t.Errorf("%d pages: no region is fused", pages)
		}
		shared := false
		for _, tree := range res.FusedSimd {
			for _, n := range tree.Nodes {
				shared = shared || n.Op == "v128_load_rng"
			}
		}
		if shared != want {
			t.Errorf("%d pages: loads share a range test: %v, want %v", pages, shared, want)
		}
	}
}
