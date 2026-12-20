package codegen

import (
	"bytes"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/internal/wasm"
)

// TestPlanLinknamePackagesSplitsLargeSCCs pins how the planner treats a
// group of mutually recursive functions (an SCC): one that fits the package
// budget stays in one package, and one that does not is packed function by
// function, so no package grows past the budget because of it.
func TestPlanLinknamePackagesSplitsLargeSCCs(t *testing.T) {
	bin := testfixture.Wasm(t, "cg_scc_split")
	mod, err := wasm.Parse(bytes.NewReader(bin))
	if err != nil {
		t.Fatalf("wasm.Parse: %v", err)
	}
	size := func(i uint32) int { return len(mod.Functions[i].Body) }
	a0, a1, b0, b1 := uint32(0), uint32(1), uint32(2), uint32(3)
	sccA := size(a0) + size(a1)
	sccB := size(b0) + size(b1)
	// A budget below group a's size, above either of its functions plus
	// group b.
	budget := max(size(a0), size(a1)) + sccB
	if budget >= sccA {
		t.Fatalf("fixture: group a (%d bytes) fits the budget %d", sccA, budget)
	}
	chunkOf := func(plan *MultiPackagePlan, local uint32) int {
		c, ok := plan.FuncToChunk[mod.NumImportedFuncs+local]
		if !ok {
			t.Fatalf("function %d is in no chunk", local)
		}
		return c
	}

	plan, err := PlanLinknamePackages(mod, budget, nil)
	if err != nil {
		t.Fatal(err)
	}
	if chunkOf(plan, a0) == chunkOf(plan, a1) {
		t.Errorf("budget %d: the functions of group a (%d bytes) share a chunk", budget, sccA)
	}
	if chunkOf(plan, b0) != chunkOf(plan, b1) {
		t.Errorf("budget %d: the functions of group b (%d bytes) are split", budget, sccB)
	}
	for i, c := range plan.Chunks {
		if c.Bytes > budget {
			t.Errorf("budget %d: chunk %d holds %d bytes", budget, i, c.Bytes)
		}
	}

	whole, err := PlanLinknamePackages(mod, sccA+sccB, nil)
	if err != nil {
		t.Fatal(err)
	}
	if chunkOf(whole, a0) != chunkOf(whole, a1) {
		t.Errorf("budget %d: the functions of group a are split", sccA+sccB)
	}
}
