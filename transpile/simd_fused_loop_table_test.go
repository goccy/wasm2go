package transpile_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// TestSimdFusedLoopReadsTheTable runs simd_fused_loop_table.wat with and
// without loop fusion, through the assembly the translation emits: the
// loop reads the scale table's entries, whatever they are. Twenty blocks
// (enough for the fused loop's unrolled body to run, and its remainder),
// block k with u16 index k+1, table[k+1] = k+1, q = (1,2,3,4) and
// f32(s) = 2: lane j is 2*(j+1)*(1+2+...+20) = 420*(j+1).
func TestSimdFusedLoopReadsTheTable(t *testing.T) {
	bin := testfixture.Wasm(t, "simd_fused_loop_table.wasm")
	const mainSrc = `package main

import (
	"fmt"

	"fusedlooptable/pkg"
)

func main() {
	m := pkg.New()
	const p, q, s, out = 0x100, 0x1000, 0x2000, 0x3000
	for k := range int32(20) {
		m.Settable(k+1, float32(k+1))
		m.Set16(p+2*k, k+1)
		for j := range int32(4) {
			m.Setf(q+16*k+4*j, float32(j+1))
		}
	}
	m.Setf(s, 2)
	m.Dot(p, q, 20, out, s)
	for k := range 4 {
		fmt.Println(m.Getf(out + int32(4*k)))
	}
}
`
	for name, opts := range map[string]transpile.Options{
		"plain":           {},
		"unroll+loopfuse": {SIMDUnroll: 4, FuseLoops: true, FuseLoopUnroll: 4},
	} {
		t.Run(name, func(t *testing.T) {
			m, err := transpile.Parse(bytes.NewReader(bin))
			if err != nil {
				t.Fatal(err)
			}
			opts.Package = "pkg"
			opts.OutputImportPath = "fusedlooptable/pkg"
			var buf bytes.Buffer
			res, err := transpile.Translate(&buf, m, opts)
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
			w("go.mod", []byte("module fusedlooptable\n\ngo 1.25.0\n"))
			if buf.Len() > 0 {
				w("pkg/gen.go", buf.Bytes())
			}
			for _, set := range []map[string][]byte{res.Files, res.Sidecars, res.AuxFiles} {
				for rel, data := range set {
					if len(data) > 0 {
						w("pkg/"+rel, data)
					}
				}
			}
			w("main.go", []byte(mainSrc))
			cmd := exec.Command("go", "run", ".")
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("go run: %v\n%s", err, out)
			}
			if want := "420\n840\n1260\n1680\n"; string(out) != want {
				t.Errorf("lanes %q, want %q", out, want)
			}
		})
	}
}
