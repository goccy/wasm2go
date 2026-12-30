package transpile_test

// Differential testing for the SIMD fusion machinery. wasm2go serves
// many products, and the fusion passes rewrite generated Go across all
// of them — so beyond llama's byte-equality gate, this test pins four
// independently produced executions of the same module against each
// other:
//
//	translation with fusion  x  translation without fusion
//	    x
//	gcasm splices, at each CPU level  x  pure Go bodies (PureOnly)
//
// The pure bodies execute the synthetic fused helpers' ordinary Go
// bodies, making it an oracle that shares no code with the splice
// synthesizers; the fusion-off translation shares no code with the
// fusion passes at all. Any divergence between the configurations is a
// bug in one of them.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

func TestGcasmSimdDifferential(t *testing.T) {
	t.Parallel()
	bin := testfixture.Wasm(t, "cg_simd.wasm")

	build := func(t *testing.T, pure bool) string {
		t.Helper()
		m, err := transpile.Parse(bytes.NewReader(bin))
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		res, err := transpile.Translate(&buf, m, transpile.Options{Package: "pkg", OutputImportPath: "simdtest/pkg", PureOnly: pure})
		if err != nil {
			t.Fatalf("translate (pure=%v): %v", pure, err)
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
		w("go.mod", []byte("module simdtest\n\ngo 1.25.0\n"))
		if buf.Len() > 0 {
			w("pkg/gen.go", buf.Bytes())
		}
		for _, set := range []map[string][]byte{res.Files, res.Sidecars, res.AuxFiles} {
			for name, data := range set {
				if len(data) == 0 {
					continue
				}
				w("pkg/"+name, data)
			}
		}
		w("main.go", []byte(`package main

import (
	"fmt"

	"simdtest/pkg"
)

func main() {
	m := pkg.New()
	fmt.Println(m.Intarith(-123456, 789), m.Widen(-32768, 32767), m.Memv(0), m.Shuf(0x55), m.Cmpmask(-5, 3))
}
`))
		return dir
	}

	// Values verified against the wazero reference in the codegen
	// fixture test; every configuration must reproduce them.
	const want = "1646524174 2147451134 437725748 176 131342"

	// Two backends over the same fixed expectations: the gcasm asm
	// bundle (with fused splices) and the pure ABIInternal reference.
	for _, pure := range []bool{false, true} {
		name := "gcasm"
		if pure {
			name = "pure"
		}
		t.Run(name, func(t *testing.T) {
			for level, out := range goRunAtCPULevels(t, build(t, pure)) {
				if got := strings.TrimSpace(out); got != want {
					t.Errorf("%s: got %q, want %q", level, got, want)
				}
			}
		})
	}
}
