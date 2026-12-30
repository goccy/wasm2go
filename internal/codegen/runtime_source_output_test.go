package codegen_test

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
)

// TestOutputLeavesOutInternalComments reads the documentation of the functions
// in the output of modules that together take in every part of the runtime:
// that of an exported one stays, that of an internal one does not.
func TestOutputLeavesOutInternalComments(t *testing.T) {
	for _, tc := range []struct {
		fixture string
		// Exported functions of the runtime: in both layouts, and only where
		// the function bodies are in packages of their own.
		documented, inMulti string
	}{
		{"cg_wasi.wasm", "HostFS", "AccessMemory"},
		{"cg_wasi_proc_fork.wasm", "HostWASIConfig", "RestoreGlobals"},
		{"cg_simd.wasm", "NewSharedImage", "MemoryGrow"},
	} {
		mod := readFixture(t, tc.fixture)
		opts := codegen.Options{Package: "pkg", OutputImportPath: "gentest/pkg", StepBudget: true}
		var main bytes.Buffer
		single, err := codegen.Translate(&main, mod, opts)
		if err != nil {
			t.Fatal(err)
		}
		for layout, outputs := range map[string][]map[string][]byte{
			"single": {{"main.go": main.Bytes()}, single.Files, single.AuxFiles},
			"multi":  {translateMulti(t, mod, 1, opts).Files},
		} {
			want := map[string]bool{tc.documented: true, tc.inMulti: layout == "multi"}
			for _, files := range outputs {
				for name, src := range files {
					if path.Ext(name) != ".go" {
						continue
					}
					f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.ParseComments)
					if err != nil {
						t.Fatal(err)
					}
					for _, d := range f.Decls {
						fd, ok := d.(*ast.FuncDecl)
						if !ok || fd.Doc.Text() == "" { // which leaves out directives
							continue
						}
						want[fd.Name.Name] = false
						if !fd.Name.IsExported() {
							t.Errorf("%s, %s: %s documents %s:\n%s", tc.fixture, layout, name, fd.Name.Name, fd.Doc.Text())
						}
					}
				}
			}
			for name, missing := range want {
				if missing {
					t.Errorf("%s, %s: %s has lost its documentation", tc.fixture, layout, name)
				}
			}
		}
	}
}
