package transpile_test

import (
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// TestLoadAfterVectorStore: a scalar load reads what a vector store wrote,
// also if an earlier load or store of the same address had another value.
func TestLoadAfterVectorStore(t *testing.T) {
	requireSameAsPure(t, testfixture.Wasm(t, "cg_simd_reload.wasm"), transpile.Options{}, `package main

import (
	"fmt"

	"prog/pkg"
)

func main() {
	m := pkg.New()
	got := []int32{
		$CALL{Same}(64, 5),
		$CALL{Same}(64, 6),
		$CALL{Other}(64, 52, 7),
		$CALL{Other}(64, 68, 8),
		$CALL{Over}(64, 9),
		$CALL{Lane}(64, 3),
		$CALL{Next}(52, 4),
	}
	for i, want := range []int32{5, 5006, 6007, 7007, 9, 9003, 3003} {
		if got[i] != want {
			panic(fmt.Sprintf("call %d returns %d, not %d", i, got[i], want))
		}
	}
}
`)
}
