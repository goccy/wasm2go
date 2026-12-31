package transpile_test

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// brokenReader panics where a defect of the parser would.
type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { panic("broken") }

// A panic of the translator reaches the caller as an error, with the place of
// the panic, and nothing is written.
func TestDefectsAreErrors(t *testing.T) {
	t.Parallel()
	translate := func(change func(*transpile.Module)) error {
		m, err := transpile.Parse(bytes.NewReader(testfixture.WasmOf(t, `(module (func (export "f") (param i32) (result i32) local.get 0))`)))
		if err != nil {
			t.Fatal(err)
		}
		change(m)
		var out bytes.Buffer
		_, err = transpile.Translate(&out, m, transpile.Options{Package: "pkg", OutputImportPath: "x/pkg", PureOnly: true})
		if out.Len() != 0 {
			t.Errorf("%d bytes of a failed translation are written", out.Len())
		}
		return err
	}
	// The scan of all functions for tables goes on without one that has a defect,
	// which the output leaves out here.
	m, err := transpile.Parse(bytes.NewReader(testfixture.Wasm(t, "simd_m64_word_gather_high.wat")))
	if err != nil {
		t.Fatal(err)
	}
	unused := m.Functions[0]
	unused.Body = []byte{0, 0x10, 100, 0x0b} // (call 100)
	m.Functions = append(m.Functions, unused)
	if _, err := transpile.Translate(io.Discard, m, transpile.Options{Package: "pkg", OutputImportPath: "x/pkg", PureOnly: true, F16Table: true}); err != nil {
		t.Errorf("a function that is left out: %v", err)
	}
	parse := func(parse func(io.Reader) (*transpile.Module, error)) error {
		_, err := parse(brokenReader{})
		return err
	}
	for _, tt := range []struct {
		name string
		err  error
		want []string
	}{
		{"Parse", parse(transpile.Parse), []string{"broken", "brokenReader.Read"}},
		{"ParseDWARF", parse(transpile.ParseDWARF), []string{"broken", "brokenReader.Read"}},
		{"Translate", translate(func(m *transpile.Module) { m.Functions[0].TypeIdx = 100 }), []string{"index out of range [100]", "translate.go"}},
		{"function", translate(func(m *transpile.Module) { m.Functions[0].Body = []byte{0, 0x10, 100, 0x0b} }), []string{"function 0 (", "index out of range [100]"}},
	} {
		if tt.err == nil {
			t.Errorf("%s: no error", tt.name)
			continue
		}
		for _, want := range append(tt.want, "defect of the translator") {
			if !strings.Contains(tt.err.Error(), want) {
				t.Errorf("%s: %q is not in the error:\n%v", tt.name, want, tt.err)
			}
		}
	}
}
