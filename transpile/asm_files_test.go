package transpile_test

import (
	"bytes"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/asmhost"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// TestAssemblyFilesIncludeTheirBodies: no assembly file of a translation
// holds an instruction. Each is its head (the build constraint, the
// includes) and the #include of the file that holds its body, which the
// translation has too. The tools that lint assembly read the text of the
// .s files and do not follow an #include (go vet's asmdecl and
// framepointer, and the linters built on them), so they have nothing to
// report about generated assembly. The module is one with SIMD, whose
// helper files are assembly too, as one package and as several.
func TestAssemblyFilesIncludeTheirBodies(t *testing.T) {
	wasm := testfixture.Wasm(t, "cg_simd")
	for layout, threshold := range map[string]int{"single": 1 << 30, "multi": 64} {
		restore := transpile.SetMultiPackageThreshold(threshold)
		res, err := transpile.Transpile(bytes.NewReader(wasm), io.Discard,
			transpile.Options{Package: "pkg", OutputImportPath: "example.com/pkg"})
		restore()
		if err != nil {
			t.Fatalf("%s: %v", layout, err)
		}
		files := map[string][]byte{}
		for _, set := range []map[string][]byte{res.Files, res.Sidecars, res.AuxFiles} {
			for name, data := range set {
				files[name] = data
			}
		}
		stubs := 0
		for name, data := range files {
			if filepath.Ext(name) != ".s" {
				continue
			}
			head, body := asmhost.SplitHead(string(data))
			if body != "" {
				t.Errorf("%s: %s holds more than its head:\n%s", layout, name, body)
				continue
			}
			include := "#include \"" + filepath.Base(asmhost.BodyFile(name)) + "\"\n"
			if !strings.HasSuffix(head, include) {
				// A package without a body has the head alone.
				continue
			}
			stubs++
			if len(files[asmhost.BodyFile(name)]) == 0 {
				t.Errorf("%s: %s includes %s, which the translation does not hold", layout, name, asmhost.BodyFile(name))
			}
		}
		if stubs == 0 {
			t.Errorf("%s: no assembly file includes a body; the fixture no longer exercises it", layout)
		}
	}
}
