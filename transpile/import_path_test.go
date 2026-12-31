package transpile_test

import (
	"bytes"
	"maps"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/testfixture"
	"github.com/goccy/wasm2go/transpile"
)

// Nothing in the output of one package depends on its import path, so that can
// be left out. Every other output needs it.
func TestOutputImportPath(t *testing.T) {
	// $fib keeps its Go body, for its two results, and calls itself, so that
	// the Go compiler does not inline it into f.
	bin := testfixture.WasmOf(t, `(module
	  (memory (export "memory") 1)
	  (func $fib (param i32) (result i32 i32) (local i32 i32)
	    (if (i32.eqz (local.get 0)) (then (return (i32.const 0) (i32.const 1))))
	    (call $fib (i32.sub (local.get 0) (i32.const 1)))
	    (local.set 2) (local.set 1)
	    (local.get 2) (i32.add (local.get 1) (local.get 2)))
	  (func (export "f") (param i32) (result i32) (i32.add (call $fib (local.get 0)))))`)
	translate := func(path string, opts transpile.Options) (map[string][]byte, error) {
		var code bytes.Buffer
		opts.Package, opts.OutputImportPath = "pkg", path
		res, err := transpile.Transpile(bytes.NewReader(bin), &code, opts)
		files := map[string][]byte{"": code.Bytes()}
		maps.Copy(files, res.Files)
		maps.Copy(files, res.Sidecars)
		maps.Copy(files, res.AuxFiles)
		return files, err
	}
	for _, opts := range []transpile.Options{{}, {PureOnly: true}} {
		want, err := translate("example.com/pkg", opts)
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"", "some-host.example/a-b/pkg", "example.com/pkg.v2"} {
			if got, err := translate(path, opts); err != nil || !maps.EqualFunc(got, want, bytes.Equal) {
				t.Errorf("PureOnly %v: the output for the import path %q is another one, or fails: %v", opts.PureOnly, path, err)
			}
		}
		for name, data := range want {
			if strings.HasSuffix(name, ".h") && !bytes.Contains(data, []byte("CALL ·fn0(SB)")) {
				t.Errorf("no call of the Go body in %s", name)
			}
			if bytes.Contains(data, []byte("gcasmABI0Keep")) {
				t.Errorf("%s keeps a wrapper for packages that there are not", name)
			}
		}
		dir := buildMem64Bin(t, bin, "package main\n\nimport \"m64test/pkg\"\n\nfunc main() { println(pkg.New().F(10)) }\n", opts)
		if got := runMem64(t, dir); got != "144" {
			t.Errorf("PureOnly %v: got %s, want 144", opts.PureOnly, got)
		}
	}

	requirePath := func(opts transpile.Options) {
		t.Helper()
		if _, err := translate("", opts); err == nil || !strings.Contains(err.Error(), "OutputImportPath is required") {
			t.Errorf("got %v, want an error about the import path", err)
		}
	}
	requirePath(transpile.Options{DWARFLines: true})
	defer transpile.SetMultiPackageThreshold(0)()
	requirePath(transpile.Options{})
}
