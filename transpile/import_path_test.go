package transpile_test

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/wasm2go/internal/codegen"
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
	if _, err := translate("example.com/a b/pkg", transpile.Options{PureOnly: true}); err == nil || !strings.Contains(err.Error(), `"example.com/a b/pkg"`) {
		t.Errorf("got %v, want an error about the space in the import path", err)
	}
	for _, l := range layouts {
		for _, pkg := range []string{"", "_", "func", "foo-bar"} {
			_, err := transpile.Transpile(bytes.NewReader(bin), &bytes.Buffer{}, codegen.WithMultiPackageThreshold(
				transpile.Options{Package: pkg, OutputImportPath: "example.com/pkg", PureOnly: true}, l.packageBytes))
			if want := fmt.Sprintf("Options.Package is %q", pkg); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: got %v, want %q", l.name, err, want)
			}
		}
	}
}

// The main file of several packages is called like its package, but not if Go
// builds a file of that name for some platforms or for tests alone, or if
// another file is called so.
func TestNameOfTheMainFile(t *testing.T) {
	dir := t.TempDir()
	var imports, calls strings.Builder
	for pkg, want := range map[string]string{
		"pkg": "pkg.go", "test_pkg": "test_pkg.go",
		"x_test": "module.go", "x_wasm": "module.go", "x_linux_arm64": "module.go", "Alias": "module.go",
	} {
		addTranslated(t, dir, pkg, testfixture.WasmOf(t, `(module (func (export "f")))`), codegen.WithMultiPackageThreshold(transpile.Options{PureOnly: true}, 0))
		if src, err := os.ReadFile(filepath.Join(dir, pkg, want)); err != nil || !bytes.Contains(src, []byte("func New(")) {
			t.Errorf("package %s: no function New in %s: %v", pkg, want, err)
		}
		fmt.Fprintf(&imports, "import %q\n", "m64test/"+pkg)
		fmt.Fprintf(&calls, "\t%s.F(%[1]s.New())\n", pkg)
	}
	for name, src := range map[string]string{
		"go.mod":  "module m64test\n\ngo 1.25.0\n",
		"main.go": "package main\n\n" + imports.String() + "\nfunc main() {\n" + calls.String() + "}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runMem64(t, dir)
}
