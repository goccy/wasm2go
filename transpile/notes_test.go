package transpile_test

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
	"github.com/goccy/wasm2go/internal/gcasm"
	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// Result.Notes says that no export has the prefix, and which architectures do
// not use an assembly override.
func TestNotes(t *testing.T) {
	defer gcasm.SetArchs("amd64", "arm64")()
	dir := t.TempDir()
	// A function with more arguments than there are registers has no assembly.
	params := slices.Repeat([]string{"i32"}, 20)
	for name, data := range map[string]string{
		"overrides.json": `{"version": 1, "memory64": false, "functions": [{
  "export": "f", "params": ["` + strings.Join(params, `", "`) + `"], "bodies": [
    {"arch": "arm64", "feature": "neon", "frame": 0, "file": "ret.s"},
    {"arch": "amd64", "feature": "sse4", "frame": 0, "file": "ret.s"}]}]}`,
		"ret.s": "\tRET\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m, err := transpile.Parse(bytes.NewReader(testfixture.WasmOf(t, `(module (memory 1) (func (export "f") (param `+strings.Join(params, " ")+`)))`)))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`BulkExportPrefix "w_" matched zero exports`,
		"assembly override f (amd64) is not used: the function has no lowered assembly body to go with it",
		"assembly override f (arm64) is not used: the function has no lowered assembly body to go with it",
	}
	for _, l := range layouts {
		res, err := transpile.Translate(io.Discard, m, codegen.WithMultiPackageThreshold(transpile.Options{
			Package: "pkg", OutputImportPath: "example.com/pkg", BulkExportPrefix: "w_", AsmOverrides: filepath.Join(dir, "overrides.json"),
		}, l.packageBytes))
		if err != nil || !slices.Equal(res.Notes, want) {
			t.Errorf("%s: %v and the notes %q, want %q", l.name, err, res.Notes, want)
		}
	}
}
